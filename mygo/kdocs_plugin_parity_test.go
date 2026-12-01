package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type kdRequest struct {
	host   string
	scheme string
	tool   string
	args   map[string]any
}

// kdHarness 复用 testdata/kdocs-skill.json；mode 非空时所有目录工具直接返回对应固定回复。
type kdHarness struct {
	service  *directoryPluginService
	app      *App
	fixture  map[string]json.RawMessage
	clock    time.Time
	mode     string
	requests []kdRequest
}

func kdNewHarness(t *testing.T, project string) *kdHarness {
	t.Helper()
	h := &kdHarness{fixture: kdocsFixture(t), clock: time.Unix(100, 0), service: newDirectoryPlugins()}
	h.app = &App{directoryPlugins: h.service}
	h.service.kdocs.file = filepath.Join(t.TempDir(), "credential.bin")
	h.service.kdocs.seal = fixtureKdocsSeal
	h.service.kdocs.unseal = fixtureKdocsSeal
	h.service.kdocs.now = func() time.Time { return h.clock }
	h.service.activate(project)
	h.service.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Tool string         `json:"tool"`
			Args map[string]any `json:"args"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		h.requests = append(h.requests, kdRequest{req.URL.Hostname(), req.URL.Scheme, body.Tool, body.Args})
		if req.URL.Hostname() == "api.wps.cn" {
			return dpResponse(200, string(h.fixture["authorized"])), nil
		}
		if reply := h.fixture[h.mode]; h.mode != "" && reply != nil {
			return dpResponse(200, string(reply)), nil
		}
		reply := h.fixture["firstPage"]
		switch body.Tool {
		case "get_file_link":
			reply = h.fixture["link"]
		case "get_file_info":
			reply = h.fixture["fileDetails"]
			if body.Args["file_id"] == "folder_A" {
				reply = h.fixture["folderDetails"]
			}
		case "list_files":
			reply = h.fixture["nestedPage"]
		default:
			if body.Args["page_token"] != nil {
				reply = h.fixture["lastPage"]
			}
		}
		return dpResponse(200, string(reply)), nil
	})
	return h
}

func (h *kdHarness) lastTool() string { return h.requests[len(h.requests)-1].tool }

func (h *kdHarness) login(t *testing.T, attempt string) {
	t.Helper()
	started, code := dpCall(h.app, "kdocsAuthStart", map[string]any{"attemptId": attempt})
	dpExpectCode(t, "kdocsAuthStart", code, "")
	if !strings.HasPrefix(started.(map[string]any)["url"].(string), "https://mcp-center.wps.cn/kdocs-auth/auth-guide?auth_code=") {
		t.Fatalf("authorization page must be the official guide: %v", started)
	}
	h.clock = h.clock.Add(time.Second)
	ready, code := dpCall(h.app, "kdocsAuthPoll", map[string]any{"authId": attempt})
	dpExpectCode(t, "kdocsAuthPoll", code, "")
	if ready.(map[string]any)["phase"] != "ready" {
		t.Fatalf("confirmation must end in ready: %v", ready)
	}
	if encoded, _ := json.Marshal(ready); strings.Contains(string(encoded), "skill-fixture-secret") {
		t.Fatal("authorization result leaked the token")
	}
}

func TestKdocsDirectoryParity(t *testing.T) {
	isolateState(t)
	h := kdNewHarness(t, "/kdocs")
	s, app := h.service, h.app
	providers, _ := dpCall(app, "providers", nil)
	var descriptor map[string]any
	for _, p := range providers.([]map[string]any) {
		if p["id"] == "kdocs-personal" {
			t.Fatal("the retired open-platform plugin must not be exposed")
		}
		if p["id"] == "kdocs-skill" {
			descriptor = p
		}
	}
	if descriptor == nil || descriptor["kdocsAuth"] != true {
		t.Fatalf("Kdocs must use its dedicated browser authorization: %v", descriptor)
	}
	h.login(t, "login")

	value, code := dpCall(app, "connect", map[string]any{"providerId": "kdocs-skill", "rootId": "", "name": "我的金山文档"})
	dpExpectCode(t, "connect", code, "")
	mount := value.(map[string]any)
	id, root := mount["id"].(string), mount["rootId"].(string)
	value, _ = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": root})
	first := value.(directoryPage)
	if h.lastTool() != "list_my_files" {
		t.Fatalf("the root must be listed with list_my_files: %s", h.lastTool())
	}
	if first.Entries[0].ModifiedAt != "1700000010" || first.NextCursor != "next-page" {
		t.Fatalf("normalization: %+v next=%q", first.Entries[0], first.NextCursor)
	}
	value, _ = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": root, "cursor": first.NextCursor})
	if got := h.requests[len(h.requests)-1].args["page_token"]; got != "next-page" {
		t.Fatalf("the native page token must be forwarded as page_token: %v", got)
	}
	if value.(directoryPage).NextCursor != "" {
		t.Fatal("pagination must end")
	}
	_, code = dpCall(app, "list", map[string]any{"mountId": id, "nodeId": root, "cursor": "forged"})
	dpExpectCode(t, "forged cursor", code, "OUTSIDE_MOUNT")
	dpCall(app, "list", map[string]any{"mountId": id, "nodeId": "folder_A"})
	if got := h.requests[len(h.requests)-1].args["drive_id"]; got != "drive_A" {
		t.Fatalf("sub-folder requests must carry drive_id: %v", got)
	}
	value, _ = dpCall(app, "details", map[string]any{"mountId": id, "nodeId": "file_A"})
	if value.(directoryNode).Name != "接口说明" || h.lastTool() != "get_file_info" {
		t.Fatalf("details: %v via %s", value, h.lastTool())
	}
	value, code = dpCall(app, "pin", map[string]any{"mountId": id, "nodeId": "folder_A"})
	dpExpectCode(t, "pin", code, "")
	pinned := value.(map[string]any)
	if pinned["rootId"] != "folder_A" {
		t.Fatalf("a sub-folder must become its own shortcut: %v", pinned)
	}
	value, _ = dpCall(app, "pin", map[string]any{"mountId": id, "nodeId": "folder_A"})
	if value.(map[string]any)["id"] != pinned["id"] {
		t.Fatal("pinning twice must reuse the existing shortcut")
	}
	_, code = dpCall(app, "pin", map[string]any{"mountId": id, "nodeId": "file_A"})
	dpExpectCode(t, "pin a file", code, "BAD_REQUEST")
	dpCall(app, "remove", map[string]any{"mountId": id})
	pinnedID := pinned["id"].(string)
	value, code = dpCall(app, "open", map[string]any{"mountId": pinnedID, "nodeId": "file_A"})
	dpExpectCode(t, "open through the shortcut", code, "")
	if value.(map[string]any)["url"] != "https://www.kdocs.cn/l/fixtureDoc" {
		t.Fatalf("%v", value)
	}

	allowed := map[string]bool{"list_my_files": true, "list_files": true, "get_file_info": true, "get_file_link": true}
	for _, r := range h.requests {
		if r.scheme != "https" {
			t.Fatalf("fixed HTTPS endpoints only: %v", r)
		}
		switch r.host {
		case "mcp-center.wps.cn":
			if !allowed[r.tool] {
				t.Fatalf("only the four read tools may be called: %s", r.tool)
			}
		case "api.wps.cn":
			if r.tool != "" {
				t.Fatalf("authorization host must not receive directory tools: %s", r.tool)
			}
		default:
			t.Fatalf("unexpected host %q", r.host)
		}
	}
	if err := s.client.CheckRedirect(nil, nil); err == nil {
		t.Fatal("redirects must be rejected")
	}
	if persisted, _ := json.Marshal(loadState()); strings.Contains(string(persisted), "skill-fixture-secret") {
		t.Fatal("token persisted in project settings")
	}
	for mode, expected := range map[string]string{"limited": "RATE_LIMITED", "forbidden": "FORBIDDEN"} {
		h.mode = mode
		method, args := "list", map[string]any{"mountId": pinnedID, "nodeId": "folder_A", "refresh": true}
		if mode == "forbidden" {
			method, args = "open", map[string]any{"mountId": pinnedID, "nodeId": "file_A"}
		}
		_, code = dpCall(app, method, args)
		dpExpectCode(t, mode, code, expected)
	}
	h.mode = "expired"
	_, code = dpCall(app, "list", map[string]any{"mountId": pinnedID, "nodeId": "folder_A", "refresh": true})
	dpExpectCode(t, "expired token", code, "AUTH_REQUIRED")
	if _, err := os.Stat(s.kdocs.file); !os.IsNotExist(err) {
		t.Fatal("an invalidated credential must be removed from secure storage")
	}
}

// 对应页面流程：切回项目复用本机授权，不再打开浏览器；退出登录清除安全存储。
func TestKdocsLogoutAndReuseAcrossProjects(t *testing.T) {
	isolateState(t)
	h := kdNewHarness(t, "/kdocs")
	h.login(t, "login")
	value, code := dpCall(h.app, "connect", map[string]any{"providerId": "kdocs-skill", "name": "我的金山文档"})
	dpExpectCode(t, "connect", code, "")
	id := value.(map[string]any)["id"].(string)

	h.service.activate("/kdocs")
	value, code = dpCall(h.app, "kdocsAuthStart", map[string]any{"attemptId": "again"})
	dpExpectCode(t, "restart", code, "")
	if view := value.(map[string]any); view["phase"] != "ready" || view["url"] != "" {
		t.Fatalf("an existing authorization must be reused without opening the browser: %v", view)
	}
	if _, code = dpCall(h.app, "connect", map[string]any{"id": id}); code != "" {
		t.Fatalf("reconnect without logging in again: %s", code)
	}
	if _, err := os.Stat(h.service.kdocs.file); err != nil {
		t.Fatal(err)
	}
	if _, code = dpCall(h.app, "kdocsLogout", nil); code != "" {
		t.Fatal(code)
	}
	if _, err := os.Stat(h.service.kdocs.file); !os.IsNotExist(err) {
		t.Fatal("logout must clear the secure credential")
	}
	_, code = dpCall(h.app, "list", map[string]any{"mountId": id, "nodeId": "@my-documents"})
	dpExpectCode(t, "connection after logout", code, "AUTH_REQUIRED")
	_, code = dpCall(h.app, "connect", map[string]any{"id": id})
	dpExpectCode(t, "reconnect after logout", code, "AUTH_REQUIRED")
}

type kdPluginHarness struct {
	plugin  *kdocsPlugin
	fixture map[string]json.RawMessage
	file    string
	clock   time.Time
	replies []string
	calls   int
}

func kdNewPlugin(t *testing.T) *kdPluginHarness {
	t.Helper()
	h := &kdPluginHarness{fixture: kdocsFixture(t), file: filepath.Join(t.TempDir(), "credential.bin"), clock: time.Unix(100, 0)}
	h.plugin = h.attach(&http.Client{Transport: directoryRoundTrip(func(*http.Request) (*http.Response, error) {
		h.calls++
		if len(h.replies) == 0 {
			t.Error("unexpected request")
			return dpResponse(500, "{}"), nil
		}
		reply := h.replies[0]
		h.replies = h.replies[1:]
		return dpResponse(200, reply), nil
	})})
	return h
}

func (h *kdPluginHarness) attach(client *http.Client) *kdocsPlugin {
	plugin := newKdocsPlugin(h.file, client)
	plugin.now = func() time.Time { return h.clock }
	plugin.seal, plugin.unseal = fixtureKdocsSeal, fixtureKdocsSeal
	return plugin
}

func (h *kdPluginHarness) queue(keys ...string) {
	h.replies = nil
	for _, key := range keys {
		h.replies = append(h.replies, string(h.fixture[key]))
	}
}

func kdPhase(t *testing.T, value any, err error) string {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	return value.(map[string]any)["phase"].(string)
}

func TestKdocsNativeAuthorizationParity(t *testing.T) {
	h := kdNewPlugin(t)
	plugin := h.plugin
	started, err := plugin.start(map[string]any{"attemptId": "native"})
	if kdPhase(t, started, err) != "authorization" {
		t.Fatal(started)
	}
	value, err := plugin.poll("native")
	if kdPhase(t, value, err) != "authorization" || h.calls != 0 {
		t.Fatalf("polling before the interval must not send a request: calls=%d", h.calls)
	}
	h.queue("pending", "authorized")
	h.clock = h.clock.Add(time.Second)
	value, err = plugin.poll(started.(map[string]any)["authId"].(string))
	if kdPhase(t, value, err) != "authorization" {
		t.Fatal("waiting for the user")
	}
	h.clock = h.clock.Add(time.Second)
	ready, err := plugin.poll("native")
	if kdPhase(t, ready, err) != "ready" || ready.(map[string]any)["persistent"] != true {
		t.Fatalf("protected storage must keep the login: %v", ready)
	}
	if raw, _ := os.ReadFile(h.file); len(raw) == 0 || strings.Contains(string(raw), "skill-fixture-secret") {
		t.Fatal("the credential file must exist and must not hold a plaintext token")
	}

	// 新实例只依赖磁盘上的密文即可恢复，退出后文件被删除。
	restored := h.attach(&http.Client{Transport: directoryRoundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("unexpected network access during restore")
		return nil, io.ErrUnexpectedEOF
	})})
	value, err = restored.start(map[string]any{"attemptId": "restored"})
	if kdPhase(t, value, err) != "ready" {
		t.Fatal("a restart must reuse the securely stored authorization")
	}
	if _, err = restored.logout(); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(h.file); !os.IsNotExist(err) {
		t.Fatal("logout must delete the secure credential")
	}

	beforeIdentity, err := plugin.identity(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = plugin.start(map[string]any{"attemptId": "other-account", "forceLogin": true}); err != nil {
		t.Fatal(err)
	}
	h.queue("authorizedOther")
	h.clock = h.clock.Add(time.Second)
	if _, err = plugin.poll("other-account"); err != nil {
		t.Fatal(err)
	}
	callsBefore := h.calls
	if _, err = plugin.invoke(context.Background(), "list", directoryNode{ID: "@my-documents"}, "", beforeIdentity); errCode(err) != "AUTH_REQUIRED" || h.calls != callsBefore {
		t.Fatalf("an old connection must not borrow the new account's credential: %v", err)
	}
	if now, err := plugin.identity(context.Background()); err != nil || now == beforeIdentity {
		t.Fatalf("the failed old connection must not delete the new authorization: %v", err)
	}

	for _, test := range []struct{ id, reply, code string }{{"denied", "cancelled", "AUTH_DENIED"}, {"enterprise", "enterprise", "KDOCS_PERSONAL_ONLY"}} {
		if _, err = plugin.start(map[string]any{"attemptId": test.id, "forceLogin": true}); err != nil {
			t.Fatal(err)
		}
		h.queue(test.reply)
		h.clock = h.clock.Add(time.Second)
		if _, err = plugin.poll(test.id); errCode(err) != test.code {
			t.Fatalf("%s: %v", test.id, err)
		}
	}
	if _, err = plugin.start(map[string]any{"attemptId": "expired", "forceLogin": true}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(301 * time.Second)
	if _, err = plugin.poll("expired"); errCode(err) != "AUTH_EXPIRED" {
		t.Fatalf("an authorization code lives five minutes: %v", err)
	}
	if _, err = plugin.start(map[string]any{"attemptId": "closed", "forceLogin": true}); err != nil {
		t.Fatal(err)
	}
	plugin.clear()
	if _, err = plugin.poll("closed"); errCode(err) != "AUTH_REQUIRED" {
		t.Fatalf("a project switch must cancel the pending authorization: %v", err)
	}
}

func TestKdocsNoPlaintextFallback(t *testing.T) {
	// 系统保护不可用或失败时，本次登录仍然可用，但绝不把明文写入磁盘。
	h := kdNewPlugin(t)
	h.plugin.seal = func([]byte) ([]byte, error) { return nil, io.ErrClosedPipe }
	if _, err := h.plugin.start(map[string]any{"attemptId": "memory"}); err != nil {
		t.Fatal(err)
	}
	h.queue("authorized")
	h.clock = h.clock.Add(time.Second)
	ready, err := h.plugin.poll("memory")
	if kdPhase(t, ready, err) != "ready" || ready.(map[string]any)["persistent"] != false {
		t.Fatalf("the session login must work in memory only: %v", ready)
	}
	if _, err = os.Stat(h.file); !os.IsNotExist(err) {
		t.Fatal("no credential file may be produced without system protection")
	}
	if _, err = h.plugin.identity(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestKdocsSystemProtectionByPlatform(t *testing.T) {
	isolateState(t)
	raw := []byte(`{"token":"skill-fixture-secret"}`)
	sealed, err := protectKdocsCredential(raw)
	switch runtime.GOOS {
	case "windows", "darwin":
		if err != nil {
			t.Skipf("system credential store unavailable: %v", err)
		}
		if strings.Contains(string(sealed), "skill-fixture-secret") {
			t.Fatal("protected credential holds plaintext")
		}
		opened, err := unprotectKdocsCredential(sealed)
		if err != nil || string(opened) != string(raw) {
			t.Fatalf("round trip: %q %v", opened, err)
		}
	default:
		if errCode(err) != "CREDENTIAL_STORAGE" {
			t.Fatalf("platforms without a system protector must refuse to store: %v", err)
		}
		h := kdNewPlugin(t)
		client := &http.Client{Transport: directoryRoundTrip(func(*http.Request) (*http.Response, error) {
			return dpResponse(200, string(h.fixture["authorized"])), nil
		})}
		plugin := newKdocsPlugin(h.file, client)
		plugin.now = func() time.Time { return h.clock }
		if _, err := plugin.start(map[string]any{"attemptId": "native"}); err != nil {
			t.Fatal(err)
		}
		h.clock = h.clock.Add(time.Second)
		ready, err := plugin.poll("native")
		if kdPhase(t, ready, err) != "ready" || ready.(map[string]any)["persistent"] != false {
			t.Fatalf("%v", ready)
		}
		if _, err = os.Stat(h.file); !os.IsNotExist(err) {
			t.Fatal("no plaintext fallback")
		}
	}
}

func TestKdocsCloseAbortsInFlightExchange(t *testing.T) {
	h := kdNewPlugin(t)
	reached := make(chan struct{}, 1)
	plugin := h.attach(&http.Client{Transport: directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		reached <- struct{}{}
		<-req.Context().Done()
		return nil, req.Context().Err()
	})})
	if _, err := plugin.start(map[string]any{"attemptId": "pending"}); err != nil {
		t.Fatal(err)
	}
	h.clock = h.clock.Add(time.Second)
	result := make(chan error, 1)
	go func() { _, err := plugin.poll("pending"); result <- err }()
	waitWorkspace(t, reached)
	plugin.clear()
	if err := waitWorkspace(t, result); errCode(err) != "SUPERSEDED" {
		t.Fatalf("closing the authorization must abort the request: %v", err)
	}
}
