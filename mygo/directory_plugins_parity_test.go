package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func dpFixtures(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile("testdata/directory-drive.json")
	if err != nil {
		t.Fatal(err)
	}
	fixtures := map[string]json.RawMessage{}
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	return fixtures
}

// dpNewService 在内置的金山目录之外挂载 testdata 中的通用 HTTP 目录样例，
// 用来覆盖通用目录协议的分页、缓存与取消语义。
func dpNewService() *directoryPluginService {
	s := newDirectoryPlugins()
	raw, err := os.ReadFile("testdata/fixture-providers.json")
	if err != nil {
		panic(err)
	}
	s.providers, s.providerOrder = map[string]directoryProvider{}, nil
	s.loadCatalog(raw)
	kdocs, err := frontendFS.ReadFile("frontend/src/shared/directory-providers.json")
	if err != nil {
		panic(err)
	}
	s.loadCatalog(kdocs)
	return s
}

func errCode(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func dpResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

// dpCall 走与页面相同的桥接分派口，返回值与稳定错误码二选一。
func dpCall(app *App, method string, args map[string]any) (any, string) {
	result := app.DirectoryCall(method, args)
	if code, ok := result["error"].(string); ok {
		return nil, code
	}
	return result["value"], ""
}

func dpExpectCode(t *testing.T, label, got, want string) {
	t.Helper()
	if got != want {
		t.Fatalf("%s: got %q want %q", label, got, want)
	}
}

type dpDriveHarness struct {
	service  *directoryPluginService
	app      *App
	mode     string
	requests []*http.Request
	bodies   []string
}

func dpNewDrive(t *testing.T, project string) *dpDriveHarness {
	t.Helper()
	fixtures := dpFixtures(t)
	h := &dpDriveHarness{mode: "normal", service: dpNewService()}
	h.app = &App{directoryPlugins: h.service}
	h.service.activate(project)
	h.service.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := ""
		if req.Body != nil {
			raw, _ := io.ReadAll(req.Body)
			body = string(raw)
		}
		h.requests = append(h.requests, req)
		h.bodies = append(h.bodies, body)
		switch h.mode {
		case "auth":
			return dpResponse(401, "{}"), nil
		case "huge":
			return dpResponse(200, strings.Repeat("x", 2*1024*1024+1)), nil
		}
		response := string(fixtures["firstPage"])
		switch {
		case strings.HasSuffix(req.URL.Path, "batch_query"):
			response = string(fixtures["details"])
			if h.mode == "unsafe" {
				response = strings.ReplaceAll(response, "tenant.example.com", "example.com.evil.example")
			}
		case req.URL.Query().Get("folder_token") == "folderA":
			response = string(fixtures["nestedPage"])
		case req.URL.Query().Get("page_token") != "":
			response = string(fixtures["lastPage"])
		}
		return dpResponse(200, response), nil
	})
	return h
}

func TestDirectoryDriveParity(t *testing.T) {
	isolateState(t)
	h := dpNewDrive(t, "/project-a")
	s, app := h.service, h.app
	providers, code := dpCall(app, "providers", nil)
	dpExpectCode(t, "providers", code, "")
	if list := providers.([]map[string]any); len(list) == 0 || list[0]["id"] != "fixture-drive" {
		t.Fatalf("fixture provider not discoverable: %v", providers)
	}
	value, code := dpCall(app, "connect", map[string]any{"providerId": "fixture-drive", "rootId": "root", "name": "资料库", "token": "fixture-secret"})
	dpExpectCode(t, "connect", code, "")
	id := value.(map[string]any)["id"].(string)
	persisted, _ := json.Marshal(loadState())
	if strings.Contains(string(persisted), "fixture-secret") {
		t.Fatal("token persisted")
	}
	value, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root"})
	dpExpectCode(t, "first page", code, "")
	first := value.(directoryPage)
	if first.Entries[0].Kind != "directory" {
		t.Fatalf("folder entry not normalized as directory: %+v", first.Entries[0])
	}
	if len(h.requests) != 1 {
		t.Fatalf("first page should be served from the connect-time cache, requests=%d", len(h.requests))
	}
	if first.NextCursor != "next-page" {
		t.Fatalf("cursor must come from the official response field: %q", first.NextCursor)
	}
	value, _ = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root", "cursor": first.NextCursor})
	if second := value.(directoryPage); second.Entries[0].Type != "sheet" {
		t.Fatalf("second page: %+v", second.Entries[0])
	}
	value, _ = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "folderA"})
	if nested := value.(directoryPage); nested.Entries[0].ID != "docB" {
		t.Fatalf("discovered child folder cannot be browsed: %+v", nested.Entries)
	}
	value, code = dpCall(app, "open", map[string]any{"mountId": id, "nodeId": "docA"})
	dpExpectCode(t, "open", code, "")
	opened := value.(map[string]any)
	if opened["url"] != "https://tenant.example.com/docx/docA" || opened["name"] != "设计说明（最新）" {
		t.Fatalf("open must refetch the live link and latest title: %v", opened)
	}
	last, body := h.requests[len(h.requests)-1], h.bodies[len(h.bodies)-1]
	if last.Method != "POST" {
		t.Fatalf("metadata method %s", last.Method)
	}
	var sent any
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	expected := map[string]any{"request_docs": []any{map[string]any{"doc_token": "docA", "doc_type": "docx"}}, "with_url": true}
	if !reflect.DeepEqual(sent, expected) {
		t.Fatalf("metadata body: %s", body)
	}
	for _, req := range h.requests {
		if req.URL.Scheme != "https" || req.URL.Host != "api.example.com" || req.Header.Get("Authorization") != "Bearer fixture-secret" {
			t.Fatalf("credential boundary: %s %v", req.URL, req.Header)
		}
	}
	if err := s.client.CheckRedirect(nil, nil); err == nil {
		t.Fatal("redirects must be rejected so credentials are never replayed")
	}
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "outside"})
	dpExpectCode(t, "undiscovered node", code, "OUTSIDE_MOUNT")
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root", "cursor": "forged"})
	dpExpectCode(t, "forged cursor", code, "OUTSIDE_MOUNT")
	h.mode = "unsafe"
	_, code = dpCall(app, "open", map[string]any{"mountId": id, "nodeId": "docA"})
	dpExpectCode(t, "spoofed document host", code, "UNSAFE_URL")
	h.mode = "huge"
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root", "refresh": true})
	dpExpectCode(t, "oversized response", code, "RESPONSE_TOO_LARGE")
	h.mode = "auth"
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root", "refresh": true})
	dpExpectCode(t, "expired token", code, "AUTH_REQUIRED")
	if s.mounts()[0]["connected"] != false {
		t.Fatal("expired token must drop the connection")
	}
	h.mode = "normal"
	_, code = dpCall(app, "connect", map[string]any{"id": id, "token": "fixture-secret"})
	dpExpectCode(t, "reconnect", code, "")
	s.activate("/project-b")
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root"})
	dpExpectCode(t, "old connection after project switch", code, "AUTH_REQUIRED")
	if len(s.mounts()) != 0 {
		t.Fatal("mount visible in another project")
	}
	s.activate("/project-a")
	if s.mounts()[0]["connected"] != false {
		t.Fatal("reopening must restore configuration only, not credentials")
	}
	dpCall(app, "connect", map[string]any{"id": id, "token": "fixture-secret"})
	_, code = dpCall(app, "remove", map[string]any{"mountId": id})
	dpExpectCode(t, "remove", code, "")
	if len(s.mounts()) != 0 {
		t.Fatal("persisted mount not cleared")
	}
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "root"})
	dpExpectCode(t, "list after remove", code, "AUTH_REQUIRED")
}

func TestDirectoryConnectCancellation(t *testing.T) {
	for _, test := range []struct {
		name   string
		cancel func(*directoryPluginService, *App)
	}{
		{"project switch", func(s *directoryPluginService, _ *App) { s.activate("/project-b") }},
		{"attempt cancel", func(_ *directoryPluginService, app *App) {
			dpCall(app, "cancel", map[string]any{"attemptId": "attempt-a"})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			isolateState(t)
			s := dpNewService()
			app := &App{directoryPlugins: s}
			s.activate("/project-a")
			started := make(chan struct{}, 1)
			s.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
				started <- struct{}{}
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
			result := make(chan string, 1)
			go func() {
				_, code := dpCall(app, "connect", map[string]any{"providerId": "fixture-drive", "rootId": "root", "name": "等待", "token": "fixture-secret", "attemptId": "attempt-a"})
				result <- code
			}()
			waitWorkspace(t, started)
			test.cancel(s, app)
			dpExpectCode(t, "in-flight connect", waitWorkspace(t, result), "SUPERSEDED")
		})
	}
}

func TestDirectoryCatalogContract(t *testing.T) {
	isolateState(t)
	if builtin := newDirectoryPlugins(); !reflect.DeepEqual(builtin.providerOrder, []string{"kdocs-skill"}) {
		t.Fatalf("built-in catalog: %v", builtin.providerOrder)
	}
	base := dpNewService()
	if !reflect.DeepEqual(base.providerOrder, []string{"fixture-drive", "fixture-wiki", "kdocs-skill"}) {
		t.Fatalf("fixture catalog: %v", base.providerOrder)
	}
	raw, err := os.ReadFile("testdata/fixture-providers.json")
	if err != nil {
		t.Fatal(err)
	}
	manifest := func() map[string]any {
		var catalog map[string]any
		if err := json.Unmarshal(raw, &catalog); err != nil {
			t.Fatal(err)
		}
		return catalog
	}
	load := func(catalog map[string]any) *directoryPluginService {
		encoded, _ := json.Marshal(catalog)
		s := dpNewService()
		s.providers, s.providerOrder = map[string]directoryProvider{}, nil
		s.loadCatalog(encoded)
		return s
	}

	unknown := manifest()
	unknown["apiVersion"] = 99
	if got := load(unknown); len(got.providers) != 0 {
		t.Fatalf("unknown plugin contract version must not load: %v", got.providerOrder)
	}

	if _, err := directoryURL("file:///etc/passwd", base.providers["fixture-drive"]); err == nil || err.Error() != "UNSAFE_URL" {
		t.Fatalf("local file protocol accepted: %v", err)
	}

	// 换一组 origin、路径和 JSON 字段，证明宿主没有写死某个服务的协议。
	custom := manifest()
	p := custom["providers"].([]any)[0].(map[string]any)
	p["id"], p["name"], p["apiOrigin"] = "fixture-provider", "示例插件", "https://api.custom.example"
	p["documentHosts"] = []any{"docs.example.com"}
	p["success"] = map[string]any{"field": "status", "value": "ok"}
	list, details := p["list"].(map[string]any), p["details"].(map[string]any)
	fields := map[string]any{"id": "id", "name": "label", "type": "kind", "url": "link"}
	list["path"], list["query"], list["entries"] = "/v1/folders/$nodeId/items", map[string]any{"cursor": "$cursor"}, "payload.nodes"
	list["cursor"], list["hasMore"], list["fields"] = "payload.cursor", "payload.more", fields
	details["path"], details["entries"], details["fields"] = "/v1/metadata", "payload.nodes", fields
	s := load(custom)
	if s.providers["fixture-provider"].ID == "" {
		t.Fatalf("custom provider rejected: %v", s.providerOrder)
	}
	s.activate("/generic")
	s.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		if !strings.HasPrefix(req.URL.String(), "https://api.custom.example/v1/folders/root/items") {
			t.Errorf("plugin API path not honored: %s", req.URL)
		}
		return dpResponse(200, `{"status":"ok","payload":{"nodes":[{"id":"example","label":"通用节点","kind":"folder"}],"more":false}}`), nil
	})
	value, err := s.connect(map[string]any{"providerId": "fixture-provider", "rootId": "root", "name": "通用来源", "token": "fixture-secret"})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := s.getNode(value.(map[string]any)["id"].(string), "root")
	if err != nil {
		t.Fatal(err)
	}
	page, err := s.page(session, "root", "", false)
	if err != nil || page.Entries[0].Name != "通用节点" {
		t.Fatalf("generic field mapping: %v %v", page, err)
	}
}

type dpRequest struct {
	url  *url.URL
	body string
}

func TestDirectoryWikiAndMountLifecycle(t *testing.T) {
	isolateState(t)
	fixtures := dpFixtures(t)
	s := dpNewService()
	app := &App{directoryPlugins: s}
	s.activate("/specific")
	var seen []dpRequest
	s.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		body := ""
		if req.Body != nil {
			raw, _ := io.ReadAll(req.Body)
			body = string(raw)
		}
		seen = append(seen, dpRequest{req.URL, body})
		switch {
		case strings.HasSuffix(req.URL.Path, "get_node"):
			return dpResponse(200, string(fixtures["wikiRoot"])), nil
		case strings.Contains(req.URL.Path, "/wiki/"):
			return dpResponse(200, string(fixtures["wikiPage"])), nil
		case strings.HasSuffix(req.URL.Path, "batch_query"):
			var parsed struct {
				Docs []struct {
					Token string `json:"doc_token"`
					Type  string `json:"doc_type"`
				} `json:"request_docs"`
			}
			if err := json.Unmarshal([]byte(body), &parsed); err != nil || len(parsed.Docs) != 1 {
				t.Errorf("metadata body: %s", body)
				return dpResponse(400, "{}"), nil
			}
			doc := parsed.Docs[0]
			if doc.Token == "docA" {
				return dpResponse(200, string(fixtures["details"])), nil
			}
			return dpResponse(200, fmt.Sprintf(`{"code":0,"data":{"metas":[{"doc_token":%q,"doc_type":%q,"title":"Wiki 实体 %s","url":"https://tenant.example.com/docx/%s"}]}}`, doc.Token, doc.Type, doc.Token, doc.Token)), nil
		case req.URL.Query().Get("folder_token") == "folderA":
			return dpResponse(200, string(fixtures["nestedPage"])), nil
		case req.URL.Query().Get("page_token") != "":
			return dpResponse(200, string(fixtures["lastPage"])), nil
		}
		return dpResponse(200, string(fixtures["firstPage"])), nil
	})

	provided, _ := dpCall(app, "providers", nil)
	for _, p := range provided.([]map[string]any) {
		if p["id"] == "fixture-document" || p["id"] == "fixture-wiki-document" {
			t.Fatalf("single-document entry still offered: %v", p["id"])
		}
	}
	for _, providerID := range []string{"fixture-document", "fixture-wiki-document"} {
		_, code := dpCall(app, "connect", map[string]any{"providerId": providerID, "rootId": "docA", "token": "fixture-secret"})
		dpExpectCode(t, "retired single-document entry "+providerID, code, "BAD_REQUEST")
	}

	value, code := dpCall(app, "connect", map[string]any{"providerId": "fixture-wiki", "rootId": "https://tenant.example.com/wiki/wikiRoot", "name": "我的 Wiki 目录", "token": "fixture-secret"})
	dpExpectCode(t, "wiki connect", code, "")
	wiki := value.(map[string]any)
	wikiID := wiki["id"].(string)
	if wiki["rootKind"] != "directory" {
		t.Fatalf("wiki node must be a directory entry: %v", wiki)
	}
	value, code = dpCall(app, "list", map[string]any{"mountId": wikiID, "nodeId": "wikiRoot"})
	dpExpectCode(t, "wiki list", code, "")
	child := value.(directoryPage).Entries[0]
	if child.ID != "wikiChild" || child.Kind != "document" || child.DocumentID != "wikiDocChild" {
		t.Fatalf("wiki child: %+v", child)
	}
	scoped := false
	for _, r := range seen {
		if r.url.Path == "/open-apis/wiki/v2/spaces/space123/nodes" && r.url.Query().Get("parent_node_token") == "wikiRoot" {
			scoped = true
		}
	}
	if !scoped {
		t.Fatal("wiki listing must bind to the resolved space")
	}
	for node, expected := range map[string]string{"wikiRoot": "https://tenant.example.com/docx/wikiDocRoot", "wikiChild": "https://tenant.example.com/docx/wikiDocChild"} {
		value, code = dpCall(app, "open", map[string]any{"mountId": wikiID, "nodeId": node})
		dpExpectCode(t, "wiki open "+node, code, "")
		if value.(map[string]any)["url"] != expected {
			t.Fatalf("wiki open %s: %v", node, value)
		}
	}
	value, _ = dpCall(app, "details", map[string]any{"mountId": wikiID, "nodeId": "wikiRoot"})
	if value.(directoryNode).Name != "知识库入口" {
		t.Fatalf("wiki details: %v", value)
	}

	value, code = dpCall(app, "connect", map[string]any{"providerId": "fixture-drive", "rootId": "https://tenant.example.com/drive/folder/root", "name": "云目录", "token": "fixture-secret"})
	dpExpectCode(t, "drive connect by link", code, "")
	driveID := value.(map[string]any)["id"].(string)
	value, _ = dpCall(app, "details", map[string]any{"mountId": driveID, "nodeId": "docA"})
	if value.(directoryNode).Name != "设计说明（最新）" {
		t.Fatalf("details must carry the latest title: %v", value)
	}
	persisted, _ := json.Marshal(loadState())
	if strings.Contains(string(persisted), "fixture-secret") {
		t.Fatal("mount configuration persisted the token")
	}
	if len(s.mounts()) != 2 {
		t.Fatalf("mounts: %v", s.mounts())
	}
	dpCall(app, "remove", map[string]any{"mountId": driveID})
	remaining := s.mounts()
	if len(remaining) != 1 || remaining[0]["id"] != wikiID || remaining[0]["connected"] != true {
		t.Fatalf("removing one source must keep the others: %v", remaining)
	}
}

func TestDirectoryCacheLifecycleParity(t *testing.T) {
	isolateState(t)
	fixtures := dpFixtures(t)
	s := dpNewService()
	s.activate("/cache")
	var calls atomic.Int32
	var cursor atomic.Value
	cursor.Store("next-page")
	var hold atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	s.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		query := req.URL.Query()
		if query.Get("folder_token") == "folderA" {
			return dpResponse(200, string(fixtures["nestedPage"])), nil
		}
		if query.Get("page_token") != "" {
			if hold.CompareAndSwap(true, false) {
				close(started)
				select {
				case <-release:
				case <-req.Context().Done():
				}
			}
			return dpResponse(200, string(fixtures["lastPage"])), nil
		}
		return dpResponse(200, strings.ReplaceAll(string(fixtures["firstPage"]), "next-page", cursor.Load().(string))), nil
	})
	value, err := s.connect(map[string]any{"providerId": "fixture-drive", "rootId": "root", "name": "cache", "token": "fixture"})
	if err != nil {
		t.Fatal(err)
	}
	session, _, err := s.getNode(value.(map[string]any)["id"].(string), "root")
	if err != nil {
		t.Fatal(err)
	}
	list := func(node, cur string, refresh bool) (directoryPage, error) {
		return s.page(session, node, cur, refresh)
	}
	if _, err = list("root", "next-page", false); err != nil {
		t.Fatal(err)
	}
	if _, err = list("folderA", "", false); err != nil {
		t.Fatal(err)
	}
	initial := calls.Load()

	// 把全部缓存条目的期限推到「还剩一小时」，等价于 47 小时后访问。
	s.mu.Lock()
	for key, cached := range session.cache {
		cached.until = time.Now().Add(time.Hour)
		session.cache[key] = cached
	}
	s.mu.Unlock()
	for _, step := range [][2]string{{"root", ""}, {"root", "next-page"}, {"folderA", ""}} {
		if _, err = list(step[0], step[1], false); err != nil {
			t.Fatal(err)
		}
	}
	if calls.Load() != initial {
		t.Fatal("pages inside the 48 hour window must reuse the cache")
	}
	s.mu.Lock()
	rootKey := directoryCacheKey("root", "")
	cached := session.cache[rootKey]
	cached.until = time.Now()
	session.cache[rootKey] = cached
	s.mu.Unlock()
	if _, err = list("root", "", false); err != nil || calls.Load() != initial+1 {
		t.Fatalf("an entry at its expiry instant must not hit: %v calls=%d", err, calls.Load())
	}
	if _, err = list("folderA", "", false); err != nil {
		t.Fatal(err)
	}
	childCalls := calls.Load()
	cursor.Store("next-v2")
	if _, err = list("root", "", true); err != nil {
		t.Fatal(err)
	}
	if _, err = list("folderA", "", false); err != nil || calls.Load() != childCalls+1 {
		t.Fatalf("refreshing the parent must not clear other folders: %v calls=%d", err, calls.Load())
	}
	if _, err = list("root", "next-page", false); err == nil || err.Error() != "OUTSIDE_MOUNT" {
		t.Fatalf("refresh must clear the folder's old cursors: %v", err)
	}
	hold.Store(true)
	stale := make(chan string, 1)
	go func() {
		_, err := list("root", "next-v2", false)
		if err == nil {
			stale <- ""
			return
		}
		stale <- err.Error()
	}()
	waitWorkspace(t, started)
	cursor.Store("next-v3")
	if _, err = list("root", "", true); err != nil {
		t.Fatal(err)
	}
	unblock()
	if got := waitWorkspace(t, stale); got != "SUPERSEDED" {
		t.Fatalf("a page requested before the refresh must not rebuild the cache: %q", got)
	}
	fresh, err := list("root", "", false)
	if err != nil || fresh.NextCursor != "next-v3" {
		t.Fatalf("latest first page cursor: %v %v", fresh.NextCursor, err)
	}
	before := calls.Load()
	if _, err = list("root", "next-v3", false); err != nil || calls.Load() != before+1 {
		t.Fatalf("new pagination must be fetched from the service: %v calls=%d", err, calls.Load())
	}
}

func TestDirectoryCloudRefreshTargetsOnlyFolder(t *testing.T) {
	isolateState(t)
	fixtures := dpFixtures(t)
	s := dpNewService()
	app := &App{directoryPlugins: s}
	s.activate("/cloud-cache-ui")
	calls := map[string]int{}
	s.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		folder := req.URL.Query().Get("folder_token")
		calls[folder]++
		var data map[string]any
		source := fixtures["nestedPage"]
		if folder == "root" {
			source = fixtures["firstPage"]
		}
		if err := json.Unmarshal(source, &data); err != nil {
			t.Error(err)
		}
		files := data["data"].(map[string]any)["files"].([]any)
		if folder == "root" {
			files = append(files, map[string]any{"token": "folderC", "type": "folder", "name": "其他文件夹"})
			data["data"].(map[string]any)["files"] = files
		} else if folder == "folderA" && calls["folderA"] > 1 {
			files[0].(map[string]any)["name"] = "刷新后的内容"
		} else {
			files[0].(map[string]any)["name"] = "原始内容"
		}
		encoded, _ := json.Marshal(data)
		return dpResponse(200, string(encoded)), nil
	})
	value, code := dpCall(app, "connect", map[string]any{"providerId": "fixture-drive", "rootId": "root", "name": "Cache", "token": "fixture"})
	dpExpectCode(t, "connect", code, "")
	id := value.(map[string]any)["id"].(string)
	list := func(node string, refresh bool) directoryPage {
		t.Helper()
		value, code := dpCall(app, "list", map[string]any{"mountId": id, "nodeId": node, "refresh": refresh})
		dpExpectCode(t, "list "+node, code, "")
		return value.(directoryPage)
	}
	list("folderA", false)
	list("folderC", false)
	list("folderA", true)
	if !reflect.DeepEqual(calls, map[string]int{"root": 1, "folderA": 2, "folderC": 1}) {
		t.Fatalf("only the targeted folder may be requested: %v", calls)
	}
	if got := list("root", false); len(got.Entries) != 3 || calls["root"] != 1 {
		t.Fatalf("parent listing must stay cached: %d entries, root calls=%d", len(got.Entries), calls["root"])
	}
	if got := list("folderA", false); got.Entries[0].Name != "刷新后的内容" || calls["folderA"] != 2 {
		t.Fatalf("opening the target must show the refreshed cache: %v calls=%d", got.Entries[0].Name, calls["folderA"])
	}
	list("root", true)
	list("folderC", false)
	if calls["root"] != 2 || calls["folderC"] != 1 {
		t.Fatalf("app-level refresh must not clear other folders: %v", calls)
	}
	list("root", true)
	if calls["root"] != 3 {
		t.Fatalf("shortcut root refresh: %v", calls)
	}
}
