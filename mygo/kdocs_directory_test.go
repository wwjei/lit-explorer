package main

import (
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// kdocsAuthorized 跳过浏览器授权，直接注入一份仍然有效的本机凭据。
func kdocsAuthorized(service *directoryPluginService) {
	service.kdocs.credential = &kdocsCredential{Token: "skill-fixture-secret", ExpiresAt: time.Now().Add(time.Hour).UnixMilli()}
	service.kdocs.loaded = true
}

func kdocsServers(t *testing.T, service *directoryPluginService, fixture map[string]json.RawMessage, respond func(tool string, args map[string]any) json.RawMessage) *atomic.Int32 {
	t.Helper()
	calls := &atomic.Int32{}
	service.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Tool string         `json:"tool"`
			Args map[string]any `json:"args"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		if req.URL.Host != "mcp-center.wps.cn" || req.Header.Get("Authorization") != "Bearer skill-fixture-secret" {
			t.Fatalf("unexpected request or credential boundary: %s", req.URL)
		}
		calls.Add(1)
		response := respond(body.Tool, body.Args)
		if response == nil {
			t.Fatalf("unexpected tool %s", body.Tool)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(kdocsSSE(response))))}, nil
	})
	return calls
}

func TestKdocsRootParsing(t *testing.T) {
	service := newDirectoryPlugins()
	p, ok := service.providers["kdocs-skill"]
	if !ok {
		t.Fatal("kdocs provider missing")
	}
	cases := []struct {
		name, input       string
		fileID, linkID    string
		scopeID, errorKey string
	}{
		{name: "空值回到我的文档", input: "", fileID: p.Root.DefaultID},
		{name: "直接文件夹 ID", input: "folder_A", fileID: "folder_A"},
		{name: "团队文档库文件夹", input: "https://365.kdocs.cn/ent/10000001/9000000001/7000000001", fileID: "7000000001", scopeID: "9000000001"},
		{name: "团队文档库根", input: "https://365.kdocs.cn/ent/10000001/9000000001/", fileID: "0", scopeID: "9000000001"},
		{name: "分享链接", input: "https://www.kdocs.cn/l/teamShareX", fileID: "teamShareX", linkID: "teamShareX"},
		{name: "wps 分享域名", input: "https://plus.wps.cn/l/teamShareX", fileID: "teamShareX", linkID: "teamShareX"},
		{name: "团队链接多余路径段不支持", input: "https://365.kdocs.cn/ent/10000001/9000000001/7000000001/extra", errorKey: "KDOCS_LINK_UNSUPPORTED"},
		{name: "分享链接多余路径段不支持", input: "https://www.kdocs.cn/l/teamShareX/extra", errorKey: "KDOCS_LINK_UNSUPPORTED"},
		{name: "其他链接不支持", input: "https://www.kdocs.cn/p/123456", errorKey: "KDOCS_LINK_UNSUPPORTED"},
		{name: "仿真域名拒绝", input: "https://kdocs.cn.evil.example/ent/1/2", errorKey: "UNSAFE_URL"},
		{name: "裸路径拒绝", input: "a/b", errorKey: "BAD_REQUEST"},
	}
	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			ref, err := parseKdocsRoot(p, test.input)
			if test.errorKey != "" {
				if err == nil || err.Error() != test.errorKey {
					t.Fatalf("got %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if ref.FileID != test.fileID || ref.LinkID != test.linkID || ref.ScopeID != test.scopeID {
				t.Fatalf("got %+v", ref)
			}
		})
	}
}

func TestKdocsTeamFolderMount(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("team")
	kdocsAuthorized(service)
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_info":
			if args["file_id"] == "teamChild" {
				return fixture["teamChildDetails"]
			}
			return fixture["teamFolderDetails"]
		case "get_doclib_meta":
			if args["drive_id"] != "9000000001" {
				t.Fatal("library lost drive identity")
			}
			return fixture["teamDriveMeta"]
		case "list_files":
			if args["drive_id"] != "9000000001" {
				t.Fatal("lost team drive identity")
			}
			if args["parent_id"] == "0" {
				return fixture["teamRootPage"]
			}
			return fixture["teamPage"]
		case "read_file":
			if args["link_id"] != "teamLinkX" {
				t.Fatalf("shortcut resolved without link_id: %v", args)
			}
			return fixture["teamShortcutRead"]
		case "get_file_link":
			if args["file_id"] == "teamTarget" {
				return fixture["teamShortcutTargetLink"]
			}
			if args["file_id"] != "teamShortcut" {
				t.Fatalf("unexpected link target %v", args["file_id"])
			}
			return fixture["teamShortcutLink"]
		}
		return nil
	})
	mounted, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001/7000000001"})
	if err != nil {
		t.Fatal(err)
	}
	mount := mounted.(map[string]any)
	id, root := mount["id"].(string), mount["rootId"].(string)
	// URL 中的数字文件夹 ID 由 get_file_info 解析成接口真实 ID。
	if root != "teamFolderX" || mount["scopeId"] != "9000000001" || mount["name"] != "AI应用" {
		t.Fatalf("team mount: %v", mount)
	}
	session, _, err := service.getNode(id, root)
	if err != nil {
		t.Fatal(err)
	}
	page, err := service.page(session, root, "", false)
	if err != nil || len(page.Entries) != 3 || page.Entries[0].Kind != "directory" || page.Entries[1].Kind != "document" {
		t.Fatalf("team page: %v %v", page, err)
	}
	if page.Entries[2].Type != "shortcut" || page.Entries[2].LinkID != "teamLinkX" {
		t.Fatalf("shortcut identity: %+v", page.Entries[2])
	}
	link, err := service.open(id, "teamShortcut")
	if err != nil {
		t.Fatal(err)
	}
	linkValue := link.(map[string]any)
	if linkValue["url"] != "https://www.kdocs.cn/l/teamTargetLink" || linkValue["wikiUrl"] != "https://www.kdocs.cn/wiki/l/0lteamTargetLink" || linkValue["name"] != "Wiki 索引.otl" {
		t.Fatalf("shortcut links: %v", linkValue)
	}
	if page.Entries[0].ScopeID == "" {
		t.Fatal("team child lost drive identity")
	}
	if _, err := service.page(session, "teamChild", "", false); err != nil {
		t.Fatal(err)
	}
	// 子目录可以独立加入快速访问，并保留团队盘身份。
	pinned, err := service.pin(id, "teamChild")
	if err != nil {
		t.Fatal(err)
	}
	pinnedMount := pinned.(map[string]any)
	if pinnedMount["scopeId"] != "9000000001" || pinnedMount["rootId"] != "teamChild" {
		t.Fatalf("pinned team folder: %v", pinnedMount)
	}
	service.remove(pinnedMount["id"].(string))

	// 团队文档库根：没有文件夹实体，用盘 ID 列根目录并以盘名命名。
	library, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001"})
	if err != nil {
		t.Fatal(err)
	}
	libraryMount := library.(map[string]any)
	if libraryMount["rootId"] != "0" || libraryMount["scopeId"] != "9000000001" || libraryMount["name"] != "示例团队" {
		t.Fatalf("library mount: %v", libraryMount)
	}
	librarySession, _, err := service.getNode(libraryMount["id"].(string), "0")
	if err != nil {
		t.Fatal(err)
	}
	rootPage, err := service.page(librarySession, "0", "", false)
	if err != nil || len(rootPage.Entries) != 1 || rootPage.Entries[0].Kind != "directory" {
		t.Fatalf("library root: %v %v", rootPage, err)
	}
	service.remove(libraryMount["id"].(string))

	// 分享链接走 link_id 解析，只接受文件夹。
	shared, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://www.kdocs.cn/l/teamShareX"})
	if err != nil || shared.(map[string]any)["rootId"] != "teamFolderX" {
		t.Fatalf("share link: %v %v", shared, err)
	}
	service.remove(shared.(map[string]any)["id"].(string))
	if len(service.mounts()) != 1 {
		t.Fatalf("only the first mount should remain: %v", service.mounts())
	}
	service.activate("other")
	if len(service.mounts()) != 0 {
		t.Fatal("mount crossed projects")
	}
	if _, _, err := service.getNode(id, root); err == nil {
		t.Fatal("session crossed projects")
	}
}

func TestKdocsMountRejectsDocuments(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("documents")
	kdocsAuthorized(service)
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		if tool != "get_file_info" {
			t.Fatalf("unexpected tool %s", tool)
		}
		return fixture["fileDetails"]
	})
	if _, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://www.kdocs.cn/l/fileLink"}); err == nil || err.Error() != "KDOCS_FOLDER_ONLY" {
		t.Fatalf("document mounted as folder: %v", err)
	}
	if len(service.mounts()) != 0 {
		t.Fatal("rejected mount persisted")
	}
}

func TestKdocsFolderCacheRefresh(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("cache")
	kdocsAuthorized(service)
	var revision atomic.Int32
	revision.Store(1)
	var block atomic.Bool
	started, release := make(chan struct{}), make(chan struct{})
	calls := kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		if tool == "list_files" && args["parent_id"] == "folder_A" {
			return fixture["nestedPage"]
		}
		if tool != "list_files" && tool != "list_my_files" {
			t.Fatalf("unexpected tool %s", tool)
		}
		token, _ := args["page_token"].(string)
		switch token {
		case "":
			return json.RawMessage(strings.ReplaceAll(string(fixture["firstPage"]), "next-page", "next-"+strconv.Itoa(int(revision.Load()))))
		case "next-1":
			return json.RawMessage(`{"code":0,"data":{"items":[],"next_page_token":"next-2"}}`)
		case "next-2":
			if block.CompareAndSwap(true, false) {
				close(started)
				<-release
			}
			return json.RawMessage(strings.ReplaceAll(string(fixture["lastPage"]), "next-page", ""))
		}
		t.Fatalf("unexpected page token %q", token)
		return nil
	})
	mounted, err := service.connect(map[string]any{"providerId": "kdocs-skill", "name": "cache"})
	if err != nil {
		t.Fatal(err)
	}
	id := mounted.(map[string]any)["id"].(string)
	session, _, err := service.getNode(id, mounted.(map[string]any)["rootId"].(string))
	if err != nil {
		t.Fatal(err)
	}
	root := session.mount.RootID
	if _, err = service.page(session, root, "next-1", false); err != nil {
		t.Fatal(err)
	}
	if _, err = service.page(session, "folder_A", "", false); err != nil {
		t.Fatal(err)
	}
	service.mu.Lock()
	cached := session.cache[directoryCacheKey(root, "")]
	ttl := time.Until(cached.until)
	// 用记录的期限验证 48 小时，然后手动推进过期边界，不等待真实时钟。
	if ttl < 48*time.Hour-time.Minute || ttl > 48*time.Hour {
		t.Fatalf("TTL=%v", ttl)
	}
	cached.until = time.Now().Add(-time.Second)
	session.cache[directoryCacheKey(root, "")] = cached
	service.mu.Unlock()
	before := calls.Load()
	if _, err = service.page(session, root, "", false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before+1 {
		t.Fatal("expired cache did not refetch")
	}
	revision.Store(2)
	if _, err = service.page(session, root, "", true); err != nil {
		t.Fatal(err)
	}
	before = calls.Load()
	if _, err = service.page(session, "folder_A", "", false); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != before {
		t.Fatal("unrelated folder cache evicted")
	}
	if _, err = service.page(session, root, "next-1", false); err == nil || err.Error() != "OUTSIDE_MOUNT" {
		t.Fatalf("old cursor: %v", err)
	}
	// 刷新后重新登记分页游标，再验证刷新会让在途的旧页作废且不写回缓存。
	if _, err = service.page(session, root, "", false); err != nil {
		t.Fatal(err)
	}
	block.Store(true)
	stale := make(chan error, 1)
	go func() { _, err := service.page(session, root, "next-2", false); stale <- err }()
	<-started
	if _, err = service.page(session, root, "", true); err != nil {
		t.Fatal(err)
	}
	close(release)
	if err := <-stale; err == nil || err.Error() != "SUPERSEDED" {
		t.Fatalf("old page committed: %v", err)
	}
	service.mu.Lock()
	_, hit := session.cache[directoryCacheKey(root, "next-2")]
	service.mu.Unlock()
	if hit {
		t.Fatal("old in-flight page repopulated cache")
	}
}

func TestKdocsReconnectKeepsSavedRoot(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("reconnect")
	kdocsAuthorized(service)
	details := "teamFolderDetails"
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_info":
			return fixture[details]
		case "list_files":
			return fixture["teamPage"]
		}
		return nil
	})
	mounted, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001/7000000001"})
	if err != nil {
		t.Fatal(err)
	}
	mount := mounted.(map[string]any)
	id := mount["id"].(string)
	if _, err := service.connect(map[string]any{"id": id}); err != nil {
		t.Fatalf("same root should reconnect: %v", err)
	}
	// 服务端换成另一个文件夹：已保存挂载不能悄悄改指向。
	details = "teamChildDetails"
	if _, err := service.connect(map[string]any{"id": id}); err == nil || err.Error() != "BAD_RESPONSE" {
		t.Fatalf("reconnect adopted another folder: %v", err)
	}
	saved := service.mounts()
	if len(saved) != 1 || saved[0]["rootId"] != "teamFolderX" || saved[0]["scopeId"] != "9000000001" {
		t.Fatalf("saved mount changed: %v", saved)
	}
}

func TestKdocsLegacyMountAdoptsScope(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("legacy")
	kdocsAuthorized(service)
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_info":
			if args["file_id"] == "teamChild" {
				return fixture["teamChildDetails"]
			}
			return fixture["teamFolderDetails"]
		case "list_files":
			return fixture["teamPage"]
		}
		return nil
	})
	// 旧版本保存的文件夹挂载没有盘号。
	service.mu.Lock()
	service.persistLocked([]directoryMount{
		{ID: "legacy-root", ProviderID: "kdocs-skill", RootID: "teamFolderX", RootType: "folder", Name: "AI应用"},
		{ID: "legacy-child", ProviderID: "kdocs-skill", RootID: "teamChild", RootType: "folder", Name: "子目录"},
	})
	service.mu.Unlock()
	// 重连会把解析出的盘号写回已保存的挂载，而不是只留在会话里。
	if _, err := service.connect(map[string]any{"id": "legacy-root"}); err != nil {
		t.Fatal(err)
	}
	saved := service.mounts()
	if len(saved) != 2 || saved[0]["scopeId"] != "9000000001" {
		t.Fatalf("reconnect did not persist drive scope: %v", saved)
	}
	// 从同盘的目录固定子目录时，应复用旧的那条挂载而不是新增一条。
	session, _, err := service.getNode("legacy-root", "teamFolderX")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.page(session, "teamChild", "", false); err != nil {
		t.Fatal(err)
	}
	pinned, err := service.pin("legacy-root", "teamChild")
	if err != nil {
		t.Fatal(err)
	}
	if got := pinned.(map[string]any); got["id"] != "legacy-child" || got["scopeId"] != "9000000001" {
		t.Fatalf("pin added a duplicate instead of adopting the legacy mount: %v", got)
	}
	if len(service.mounts()) != 2 {
		t.Fatalf("duplicate mount: %v", service.mounts())
	}
}

func TestKdocsPinMatchesDriveScope(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("pin-scope")
	kdocsAuthorized(service)
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_doclib_meta":
			return fixture["teamDriveMeta"]
		case "list_files":
			return fixture["teamRootPage"]
		}
		return nil
	})
	first, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001"})
	if err != nil {
		t.Fatal(err)
	}
	second, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000002"})
	if err != nil {
		t.Fatal(err)
	}
	firstID, secondID := first.(map[string]any)["id"].(string), second.(map[string]any)["id"].(string)
	// 两个库的根 ID 都是 0；固定其中一个只能复用同盘的条目。
	pinned, err := service.pin(firstID, "0")
	if err != nil {
		t.Fatal(err)
	}
	if got := pinned.(map[string]any)["id"]; got != firstID {
		t.Fatalf("pin reused another drive's mount: %v (second %s)", got, secondID)
	}
	if len(service.mounts()) != 2 {
		t.Fatalf("mounts: %v", service.mounts())
	}
}

func TestKdocsShortcutWikiNeedsResolvedTarget(t *testing.T) {
	isolateState(t)
	fixture := kdocsFixture(t)
	service := newDirectoryPlugins()
	service.activate("wiki")
	kdocsAuthorized(service)
	targetLink := json.RawMessage(`{"code":0,"data":{"link_url":"https://www.kdocs.cn/p/777","name":"目标.otl"}}`)
	kdocsServers(t, service, fixture, func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_info":
			return fixture["teamFolderDetails"]
		case "list_files":
			return fixture["teamPage"]
		case "read_file":
			return fixture["teamShortcutRead"]
		case "get_file_link":
			return targetLink
		}
		return nil
	})
	mounted, err := service.connect(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001/7000000001"})
	if err != nil {
		t.Fatal(err)
	}
	mount := mounted.(map[string]any)
	session, _, err := service.getNode(mount["id"].(string), mount["rootId"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.page(session, mount["rootId"].(string), "", false); err != nil {
		t.Fatal(err)
	}
	link, err := service.open(mount["id"].(string), "teamShortcut")
	if err != nil {
		t.Fatal(err)
	}
	value := link.(map[string]any)
	// 目标已解析但链接里没有可用的 link_id：不能退回快捷方式自己的 link_id 生成 Wiki。
	if value["url"] != "https://www.kdocs.cn/p/777" {
		t.Fatalf("target link: %v", value)
	}
	if _, has := value["wikiUrl"]; has {
		t.Fatalf("wiki pointed at the shortcut: %v", value)
	}
}
