package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// Electron 界面测试用 test/stub 回放 test/fixtures/ipc 里的响应。
// 这里让真实的 App 走同样的调用，逐层比较字段与类型，使桩数据不会悄悄偏离原生宿主。

type ipcStep struct {
	Marker string          `json:"marker"`
	Call   string          `json:"call"`
	Method string          `json:"method"`
	Args   json.RawMessage `json:"args"`
	Res    json.RawMessage `json:"res"`
}

func loadIPCFixture(t *testing.T, name string) []ipcStep {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "test", "fixtures", "ipc", name))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Steps []ipcStep `json:"steps"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Steps) == 0 {
		t.Fatalf("%s has no steps", name)
	}
	return doc.Steps
}

// 这些字段在宿主里是 omitempty：空值时不出现，界面按缺省处理，所以不参与形状比较。
var ipcOptionalKeys = map[string]bool{
	"rootType": true, "url": true, "modifiedAt": true, "scopeId": true,
	"documentId": true, "documentType": true, "hasChildren": true,
}

// ipcShape 只保留字段名与 JSON 类型；数组以第一个元素为代表。
func ipcShape(v any) string {
	switch x := v.(type) {
	case nil:
		return "null"
	case bool:
		return "bool"
	case float64:
		return "number"
	case string:
		return "string"
	case []any:
		if len(x) == 0 {
			return "[]"
		}
		return "[" + ipcShape(x[0]) + "]"
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			if !ipcOptionalKeys[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+":"+ipcShape(x[k]))
		}
		return "{" + strings.Join(parts, ",") + "}"
	}
	return "?"
}

func ipcNormalize(t *testing.T, v any) any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func expectIPCShape(t *testing.T, label string, got any, want json.RawMessage) {
	t.Helper()
	var wantValue any
	if err := json.Unmarshal(want, &wantValue); err != nil {
		t.Fatal(err)
	}
	gs, ws := ipcShape(ipcNormalize(t, got)), ipcShape(wantValue)
	if gs != ws && gs != "[]" {
		t.Errorf("%s: fixture shape differs from the native host\n  host:    %s\n  fixture: %s", label, gs, ws)
	}
}

func TestIPCFixturesCallRealHostMethods(t *testing.T) {
	exported := map[string]bool{}
	typ := reflect.TypeOf(&App{})
	for i := 0; i < typ.NumMethod(); i++ {
		exported[typ.Method(i).Name] = true
	}
	src, err := os.ReadFile("directory_plugins.go")
	if err != nil {
		t.Fatal(err)
	}
	start := strings.Index(string(src), "func (a *App) DirectoryCall(")
	if start < 0 {
		t.Fatal("DirectoryCall not found")
	}
	handled := map[string]bool{}
	for _, m := range regexp.MustCompile(`case "(\w+)":`).FindAllStringSubmatch(string(src)[start:], -1) {
		handled[m[1]] = true
	}
	files, _ := filepath.Glob(filepath.Join("..", "test", "fixtures", "ipc", "*.json"))
	if len(files) == 0 {
		t.Fatal("no IPC fixtures")
	}
	for _, file := range files {
		for i, step := range loadIPCFixture(t, filepath.Base(file)) {
			if step.Marker != "" {
				continue
			}
			name := strings.TrimPrefix(step.Call, "App.")
			if !strings.HasPrefix(step.Call, "App.") || !exported[name] {
				t.Errorf("%s step %d: %s is not an exported App method", filepath.Base(file), i, step.Call)
			}
			if name == "DirectoryCall" && !handled[step.Method] {
				t.Errorf("%s step %d: DirectoryCall %q is not handled by the host", filepath.Base(file), i, step.Method)
			}
		}
	}
}

func TestIPCFixtureProvidersMatchHost(t *testing.T) {
	isolateState(t)
	app := &App{directoryPlugins: newDirectoryPlugins()}
	want := map[string]json.RawMessage{}
	for _, name := range []string{"d1-feishu-folders.json", "d2-feishu-browser-auth.json", "d3-kdocs.json", "d4-cloud-refresh.json"} {
		for _, step := range loadIPCFixture(t, name) {
			if step.Method != "providers" {
				continue
			}
			var res struct {
				Value json.RawMessage `json:"value"`
			}
			if err := json.Unmarshal(step.Res, &res); err != nil {
				t.Fatal(err)
			}
			want[name] = res.Value
		}
	}
	got, code := dpCall(app, "providers", nil)
	if code != "" {
		t.Fatal(code)
	}
	gotJSON, _ := json.Marshal(got)
	for name, value := range want {
		var a, b any
		_ = json.Unmarshal(gotJSON, &a)
		_ = json.Unmarshal(value, &b)
		if !reflect.DeepEqual(a, b) {
			t.Errorf("%s: providers differ\n  host:    %s\n  fixture: %s", name, gotJSON, value)
		}
	}
}

// 回放 D1 里不需要 Wiki 上游的部分：连接、列目录、翻页、详情、打开、移除。
func TestIPCFixtureFeishuDriveShapes(t *testing.T) {
	isolateState(t)
	h := dpNewDrive(t, "/project-ipc")
	steps := loadIPCFixture(t, "d1-feishu-folders.json")
	ids := map[string]string{}
	for i, step := range steps {
		if step.Call != "App.DirectoryCall" || strings.Contains(string(step.Args), "feishu-wiki") || strings.Contains(string(step.Args), "mount-2") {
			continue
		}
		var args map[string]any
		if len(step.Args) > 0 {
			_ = json.Unmarshal(step.Args, &args)
		}
		if args == nil {
			args = map[string]any{}
		}
		if id, ok := args["mountId"].(string); ok && ids[id] != "" {
			args["mountId"] = ids[id]
		}
		if step.Method == "connect" {
			args["token"] = "fixture-secret"
		}
		result := h.app.DirectoryCall(step.Method, args)
		var wantRes map[string]json.RawMessage
		if err := json.Unmarshal(step.Res, &wantRes); err != nil {
			t.Fatal(err)
		}
		label := step.Method
		if _, hasError := wantRes["error"]; hasError != (result["error"] != nil) {
			t.Fatalf("step %d %s: host returned %v, fixture %s", i, label, result, step.Res)
		}
		if step.Method == "connect" {
			if mount, ok := result["value"].(map[string]any); ok {
				var fixtureMount struct {
					ID string `json:"id"`
				}
				var v json.RawMessage = wantRes["value"]
				_ = json.Unmarshal(v, &fixtureMount)
				ids[fixtureMount.ID], _ = mount["id"].(string)
			}
		}
		expectIPCShape(t, label, result["value"], wantRes["value"])
	}
	if len(ids) == 0 {
		t.Fatal("fixture replay never connected a mount")
	}
}

func TestIPCFixtureReferenceDirsShapes(t *testing.T) {
	isolateState(t)
	steps := loadIPCFixture(t, "r2-reference-dirs.json")
	app := &App{}
	expectIPCShape(t, "ReferenceDirs", app.ReferenceDirs(), steps[0].Res)
	if got := app.RemoveReferenceDir("x"); got["error"] != "NO_WORKSPACE" {
		t.Fatalf("remove without a workspace = %v", got)
	}
	root := t.TempDir()
	ext := t.TempDir()
	app.referenceRoot = root
	app.references = []string{ext}
	expectIPCShape(t, "ReferenceDirs", app.ReferenceDirs(), steps[2].Res)
	expectIPCShape(t, "RemoveReferenceDir", app.RemoveReferenceDir(ext), steps[3].Res)
}

func TestIPCFixtureResolveImages(t *testing.T) {
	f := newBoundaryFixture(t)
	startPreviewForTest(t)
	mustWrite(t, filepath.Join(f.ws, "figures", "ok.png"), []byte("\x89PNG\r\n\x1a\n"))
	mustWrite(t, filepath.Join(f.outside, "secret.png"), []byte("x"))
	doc := filepath.Join(f.ws, "doc.md")
	mustWrite(t, doc, []byte("x"))
	step := loadIPCFixture(t, "m1-resolve-images.json")[0]
	var srcs []string
	var args []json.RawMessage
	if err := json.Unmarshal(step.Args, &args); err != nil || len(args) != 2 {
		t.Fatalf("fixture args: %v %s", err, step.Args)
	}
	if err := json.Unmarshal(args[1], &srcs); err != nil {
		t.Fatal(err)
	}
	got := (&App{}).ResolveImages(doc, srcs)
	var want struct {
		Items []imageItem `json:"items"`
	}
	if err := json.Unmarshal(step.Res, &want); err != nil {
		t.Fatal(err)
	}
	items, _ := got["items"].([]imageItem)
	if len(items) != len(want.Items) {
		t.Fatalf("items = %v, fixture %v", items, want.Items)
	}
	for i, w := range want.Items {
		g := items[i]
		if g.Src != w.Src || g.Error != w.Error || (w.URL == "") != (g.URL == "") {
			t.Errorf("item %d: host %+v, fixture %+v", i, g, w)
		}
	}
}
