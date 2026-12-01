package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 云目录界面测试回放的金山录制（d3、d4、d5、d6）由真实 App 生成。
// 平时只比对已提交的文件与宿主当前输出是否一致；宿主行为变了，用 LIT_WRITE_IPC=1 重新写出。
// 调用序列对应界面实际发出的请求，改界面的请求顺序时一并更新这里。

type ipcStepSpec struct {
	method string
	args   map[string]any
	extra  map[string]any
	marker string
	before func()
}

type ipcKdocsRig struct {
	t       *testing.T
	app     *App
	service *directoryPluginService
	clock   time.Time
	ids     map[string]string
	order   []string
}

func newIPCKdocsRig(t *testing.T, project string, respond func(tool string, args map[string]any) json.RawMessage) *ipcKdocsRig {
	t.Helper()
	isolateState(t)
	fixture := kdocsFixture(t)
	rig := &ipcKdocsRig{t: t, clock: time.Unix(100, 0), ids: map[string]string{}}
	rig.service = dpNewService()
	rig.app = &App{directoryPlugins: rig.service}
	rig.service.kdocs.file = filepath.Join(t.TempDir(), "credential.bin")
	rig.service.kdocs.seal = fixtureKdocsSeal
	rig.service.kdocs.unseal = fixtureKdocsSeal
	rig.service.kdocs.now = func() time.Time { return rig.clock }
	rig.service.activate(project)
	rig.service.client.Transport = directoryRoundTrip(func(req *http.Request) (*http.Response, error) {
		var body struct {
			Tool string         `json:"tool"`
			Args map[string]any `json:"args"`
		}
		_ = json.NewDecoder(req.Body).Decode(&body)
		if req.URL.Hostname() == "api.wps.cn" {
			return dpResponse(200, string(fixture["authorized"])), nil
		}
		reply := respond(body.Tool, body.Args)
		if reply == nil {
			t.Fatalf("unexpected tool %s %v", body.Tool, body.Args)
		}
		return dpResponse(200, string(reply)), nil
	})
	return rig
}

func (r *ipcKdocsRig) login(attempt string) {
	r.t.Helper()
	if _, code := dpCall(r.app, "kdocsAuthStart", map[string]any{"attemptId": attempt}); code != "" {
		r.t.Fatal(code)
	}
	r.clock = r.clock.Add(time.Second)
	if _, code := dpCall(r.app, "kdocsAuthPoll", map[string]any{"authId": attempt}); code != "" {
		r.t.Fatal(code)
	}
}

// connectSilently 建立录制开始前就已存在的挂载，并把它记为 mount-N。
func (r *ipcKdocsRig) connectSilently(args map[string]any) {
	r.t.Helper()
	value, code := dpCall(r.app, "connect", args)
	if code != "" {
		r.t.Fatal(code)
	}
	r.register(value.(map[string]any)["id"].(string))
}

func (r *ipcKdocsRig) register(id string) {
	if _, ok := r.ids[id]; ok {
		return
	}
	r.ids[id] = fmt.Sprintf("mount-%d", len(r.ids)+1)
	r.order = append(r.order, id)
}

func (r *ipcKdocsRig) real(args map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range args {
		out[k] = v
		if s, ok := v.(string); ok && strings.HasPrefix(s, "mount-") {
			for realID, name := range r.ids {
				if name == s {
					out[k] = realID
				}
			}
		}
	}
	return out
}

func (r *ipcKdocsRig) normalize(value any) any {
	raw, err := json.Marshal(value)
	if err != nil {
		r.t.Fatal(err)
	}
	text := string(raw)
	for id, name := range r.ids {
		text = strings.ReplaceAll(text, id, name)
	}
	var out any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		r.t.Fatal(err)
	}
	return out
}

func (r *ipcKdocsRig) record(steps []ipcStepSpec) []map[string]any {
	r.t.Helper()
	out := []map[string]any{}
	for _, step := range steps {
		if step.marker != "" {
			if step.before != nil {
				step.before()
			}
			out = append(out, map[string]any{"marker": step.marker})
			continue
		}
		if step.before != nil {
			step.before()
		}
		call := r.real(step.args)
		for k, v := range step.extra {
			call[k] = v
		}
		result := r.app.DirectoryCall(step.method, call)
		if value, ok := result["value"].(map[string]any); ok && (step.method == "connect" || step.method == "pin") {
			if id, ok := value["id"].(string); ok {
				r.register(id)
			}
		}
		res := r.normalize(result).(map[string]any)
		if value, ok := res["value"].(map[string]any); ok && (step.method == "kdocsAuthStart" || step.method == "kdocsAuthPoll") {
			value["authId"] = "$attempt"
			value["interval"] = 0.001
			value["expiresAt"] = 400000
			value["persistent"] = true
			if value["url"] != "" {
				value["url"] = "https://mcp-center.wps.cn/kdocs-auth/auth-guide?auth_code=AUTHCODE"
			}
		}
		entry := map[string]any{"call": "App.DirectoryCall", "method": step.method, "res": res}
		if step.args != nil {
			entry["args"] = step.args
		}
		out = append(out, entry)
	}
	return out
}

func ipcFixtureBytes(steps []map[string]any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", " ")
	_ = enc.Encode(map[string]any{"steps": steps})
	return buf.Bytes()
}

func checkIPCFixture(t *testing.T, name string, steps []map[string]any) {
	t.Helper()
	path := filepath.Join("..", "test", "fixtures", "ipc", name)
	want := ipcFixtureBytes(steps)
	if os.Getenv("LIT_WRITE_IPC") != "" {
		if err := os.WriteFile(path, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	have, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var a, b any
	_ = json.Unmarshal(have, &a)
	_ = json.Unmarshal(want, &b)
	ha, _ := json.Marshal(a)
	hb, _ := json.Marshal(b)
	if !bytes.Equal(ha, hb) {
		t.Errorf("%s no longer matches the native host output; rerun with LIT_WRITE_IPC=1 and review the diff", name)
	}
}

func ipcTeamRespond(f map[string]json.RawMessage) func(string, map[string]any) json.RawMessage {
	return func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "read_file":
			return f["teamShortcutRead"]
		case "get_file_link":
			switch args["file_id"] {
			case "teamTarget":
				return f["teamShortcutTargetLink"]
			case "teamShortcut":
				return f["teamShortcutLink"]
			}
			return f["link"]
		case "get_file_info":
			if args["file_id"] == "teamChild" {
				return f["teamChildDetails"]
			}
			return f["teamFolderDetails"]
		case "list_files":
			switch args["parent_id"] {
			case "0":
				return f["teamRootPage"]
			case "teamChild":
				return f["teamChildPage"]
			case "teamGrand":
				return f["teamGrandPage"]
			}
			return f["teamPage"]
		}
		return nil
	}
}

func ipcList(mount, node string, cursor string, refresh bool) ipcStepSpec {
	return ipcStepSpec{method: "list", args: map[string]any{"mountId": mount, "nodeId": node, "cursor": cursor, "refresh": refresh}}
}

func ipcTeamRig(t *testing.T) *ipcKdocsRig {
	t.Helper()
	rig := newIPCKdocsRig(t, "/ipc-team", ipcTeamRespond(kdocsFixture(t)))
	rig.login("setup")
	rig.connectSilently(map[string]any{"providerId": "kdocs-skill", "rootId": "https://365.kdocs.cn/ent/10000001/9000000001/7000000001"})
	return rig
}

func TestIPCFixtureKdocsColumns(t *testing.T) {
	rig := ipcTeamRig(t)
	steps := rig.record([]ipcStepSpec{
		{method: "mounts"},
		{method: "providers"},
		ipcList("mount-1", "teamFolderX", "", false),
		{method: "open", args: map[string]any{"mountId": "mount-1", "nodeId": "teamShortcut"}},
		ipcList("mount-1", "teamChild", "", false),
		ipcList("mount-1", "teamGrand", "", false),
		{method: "open", args: map[string]any{"mountId": "mount-1", "nodeId": "teamDocChild"}},
		{method: "pin", args: map[string]any{"mountId": "mount-1", "nodeId": "teamChild"}},
		{method: "mounts"},
		{method: "remove", args: map[string]any{"mountId": "mount-2"}},
		{method: "mounts"},
	})
	checkIPCFixture(t, "d5-kdocs-columns.json", steps)
}

func TestIPCFixtureKdocsPaging(t *testing.T) {
	bulk := make([]map[string]any, 40)
	for i := range bulk {
		bulk[i] = map[string]any{"id": fmt.Sprintf("bulk%d", i), "name": fmt.Sprintf("批量文件 %02d", i), "type": "file", "drive_id": "9000000001", "parent_id": "folderPageX", "mtime": 1700000200 + i}
	}
	page := func(items any, next string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"drive_id": "9000000001", "parent_id": "folderPageX", "items": items, "next_page_token": next}})
		return raw
	}
	details, _ := json.Marshal(map[string]any{"code": 0, "data": map[string]any{"id": "folderPageX", "name": "分页目录", "type": "folder", "drive_id": "9000000001", "parent_id": "0", "mtime": 1700000100}})
	tail := []map[string]any{{"id": "tailDoc", "name": "末尾文档", "type": "file", "drive_id": "9000000001", "parent_id": "folderPageX", "mtime": 1700000300}}
	rig := newIPCKdocsRig(t, "/ipc-paging", func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_info":
			return details
		case "list_files":
			if args["page_token"] == "page-two" {
				return page(tail, "")
			}
			return page(bulk, "page-two")
		}
		return nil
	})
	rig.login("setup")
	rig.connectSilently(map[string]any{"providerId": "kdocs-skill", "rootId": "folderPageX"})
	steps := rig.record([]ipcStepSpec{
		{method: "mounts"},
		{method: "providers"},
		ipcList("mount-1", "folderPageX", "", false),
		ipcList("mount-1", "folderPageX", "page-two", false),
	})
	checkIPCFixture(t, "d6-kdocs-paging.json", steps)
}

func TestIPCFixtureKdocsRefresh(t *testing.T) {
	rig := ipcTeamRig(t)
	steps := rig.record([]ipcStepSpec{
		{method: "mounts"},
		{method: "providers"},
		ipcList("mount-1", "teamFolderX", "", false),
		ipcList("mount-1", "teamFolderX", "", true),
		ipcList("mount-1", "teamChild", "", false),
		ipcList("mount-1", "teamChild", "", true),
	})
	checkIPCFixture(t, "d4-cloud-refresh.json", steps)
}

func TestIPCFixtureKdocsAuthFlow(t *testing.T) {
	fixture := kdocsFixture(t)
	rig := newIPCKdocsRig(t, "/ipc-auth", func(tool string, args map[string]any) json.RawMessage {
		switch tool {
		case "get_file_link":
			return fixture["link"]
		case "get_file_info":
			if args["file_id"] == "folder_A" {
				return fixture["folderDetails"]
			}
			return fixture["fileDetails"]
		case "list_files":
			return fixture["nestedPage"]
		}
		if args["page_token"] != nil {
			return fixture["lastPage"]
		}
		return fixture["firstPage"]
	})
	root := "@my-documents"
	steps := rig.record([]ipcStepSpec{
		{method: "mounts"},
		{method: "providers"},
		{method: "kdocsAuthStart", args: map[string]any{}, extra: map[string]any{"attemptId": "login"}},
		{method: "kdocsAuthPoll", extra: map[string]any{"authId": "login"}, before: func() { rig.clock = rig.clock.Add(time.Second) }},
		{method: "connect", args: map[string]any{"providerId": "kdocs-skill", "rootId": "", "name": "我的金山文档"}},
		{method: "mounts"},
		ipcList("mount-1", root, "", false),
		ipcList("mount-1", "folder_A", "", false),
		{method: "open", args: map[string]any{"mountId": "mount-1", "nodeId": "file_A"}},
		{marker: "project-reopened", before: func() { rig.service.activate("/ipc-auth") }},
		{method: "mounts"},
		{method: "providers"},
		{method: "connect", args: map[string]any{"id": "mount-1", "providerId": "kdocs-skill", "name": "我的金山文档", "rootId": root}},
		{method: "mounts"},
		ipcList("mount-1", root, "", false),
		{method: "kdocsLogout"},
		{method: "mounts"},
		{method: "connect", args: map[string]any{"id": "mount-1", "providerId": "kdocs-skill", "name": "我的金山文档", "rootId": root}},
	})
	checkIPCFixture(t, "d3-kdocs.json", steps)
}
