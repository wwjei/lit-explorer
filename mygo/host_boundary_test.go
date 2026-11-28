package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// linkDirForTest 建目录链接：Windows 用 junction（不需要管理员），其他平台用符号链接。
func linkDirForTest(t *testing.T, target, link string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
			t.Skipf("cannot create junction: %v %s", err, out)
		}
		return
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("cannot create symlink: %v", err)
	}
}

func mustWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

type boundaryFixture struct {
	ws, outside, sibling string
}

// newBoundaryFixture 授权 ws；outside 是无关目录，sibling 与 ws 只差一个后缀（裸前缀比较会误放行）。
func newBoundaryFixture(t *testing.T) boundaryFixture {
	t.Helper()
	isolateRoots(t)
	base, err := realPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := boundaryFixture{
		ws:      filepath.Join(base, "ws"),
		outside: filepath.Join(base, "outside"),
		sibling: filepath.Join(base, "ws-evil"),
	}
	mustWrite(t, filepath.Join(f.ws, "inside.txt"), []byte("INSIDE"))
	mustWrite(t, filepath.Join(f.outside, "marker.txt"), []byte("OUTSIDE"))
	mustWrite(t, filepath.Join(f.sibling, "marker.txt"), []byte("SIBLING"))
	allowResolvedRoot(f.ws)
	return f
}

func readCode(path string) string {
	res, _ := readFileForPreview(path)
	if res.Error != "" {
		return res.Error
	}
	return res.Text
}

func TestAuthorizedRootBoundary(t *testing.T) {
	f := newBoundaryFixture(t)
	link := filepath.Join(f.ws, "linked")
	linkDirForTest(t, f.outside, link)

	if got := readCode(filepath.Join(f.ws, "inside.txt")); got != "INSIDE" {
		t.Errorf("inside read = %q", got)
	}
	if got := readCode(filepath.Join(link, "marker.txt")); got != "EACCES_ROOT" {
		t.Errorf("read through link to outside = %q, want EACCES_ROOT", got)
	}
	if got := readCode(filepath.Join(f.outside, "marker.txt")); got != "EACCES_ROOT" {
		t.Errorf("unauthorized read = %q, want EACCES_ROOT", got)
	}
	if got := readCode(filepath.Join(f.sibling, "marker.txt")); got != "EACCES_ROOT" {
		t.Errorf("sibling with common prefix = %q, want EACCES_ROOT", got)
	}
	if res := readFileBytes(filepath.Join(link, "marker.txt")); res.Error != "EACCES_ROOT" {
		t.Errorf("readFileBytes through link = %+v", res)
	}
	if res := statPath(filepath.Join(f.outside, "marker.txt")); res.Error != "EACCES_ROOT" {
		t.Errorf("statPath outside = %+v", res)
	}

	_, entries, err := listDir(f.ws)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		switch e.Name {
		case "linked":
			if !e.Blocked || !e.Link {
				t.Errorf("link entry = %+v, want blocked link", e)
			}
		case "inside.txt":
			if e.Blocked {
				t.Errorf("plain entry marked blocked: %+v", e)
			}
		}
	}
	if _, _, err := listDir(f.outside); codeOf(err) != "EACCES_ROOT" {
		t.Errorf("listDir outside = %v", err)
	}

	inside := filepath.Join(f.ws, "inside.txt")
	want, _ := filepath.EvalSymlinks(inside)
	if got, err := assertAllowed(inside); err != nil || pathKey(got) != pathKey(want) {
		t.Errorf("assertAllowed = %q, %v; want real path %q", got, err, want)
	}
	if runtime.GOOS == "windows" {
		if _, err := assertAllowed(strings.ToUpper(inside)); err != nil {
			t.Errorf("case-different path rejected on windows: %v", err)
		}
	}
}

func TestOfferedRootsGateOpenRoot(t *testing.T) {
	isolateRoots(t)
	sample, other := t.TempDir(), t.TempDir()
	if isOfferedRoot(sample) {
		t.Error("never-offered directory is openable")
	}
	if offerRoot(sample) != sample {
		t.Error("offerRoot must return its argument")
	}
	if !isOfferedRoot(sample) {
		t.Error("offered directory is not openable")
	}
	if isOfferedRoot(other) {
		t.Error("another directory became openable")
	}
	if isOfferedRoot("") {
		t.Error("empty path is openable")
	}
	if !isOfferedRoot(filepath.Join(sample, "sub", "..")) {
		t.Error("equivalent spelling of an offered path is rejected")
	}
	if runtime.GOOS == "windows" && !isOfferedRoot(strings.ToUpper(sample)) {
		t.Error("case-different spelling rejected on windows")
	}
	a := &App{}
	if res := a.OpenRoot(other); res["error"] != "NOT_OFFERED" {
		t.Errorf("OpenRoot(never offered) = %v", res)
	}
}

func TestSwitchingWorkspaceRevokesOldRoot(t *testing.T) {
	isolateRoots(t)
	first, err := realPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	second, err := realPath(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mustWrite(t, filepath.Join(first, "a.txt"), []byte("FIRST"))
	mustWrite(t, filepath.Join(second, "b.txt"), []byte("SECOND"))

	allowResolvedRoot(first)
	if readCode(filepath.Join(first, "a.txt")) != "FIRST" {
		t.Error("first workspace unreadable")
	}
	if readCode(filepath.Join(second, "b.txt")) != "EACCES_ROOT" {
		t.Error("second workspace readable before it was opened")
	}
	resetAllowedRoots()
	allowResolvedRoot(second)
	if readCode(filepath.Join(second, "b.txt")) != "SECOND" {
		t.Error("new workspace unreadable")
	}
	if readCode(filepath.Join(first, "a.txt")) != "EACCES_ROOT" {
		t.Error("old workspace still readable after switching")
	}
}

func TestReadFileForPreviewEncodingAndKinds(t *testing.T) {
	f := newBoundaryFixture(t)
	gbk := filepath.Join(f.ws, "gbk.svg")
	mustWrite(t, gbk, []byte{0xD6, 0xD0, 0xCE, 0xC4})
	res, _ := readFileForPreview(gbk)
	if res.Encoding != "gbk" || res.Text != "中文" {
		t.Errorf("gbk file = %+v, want encoding gbk and text 中文", res)
	}
	mustWrite(t, filepath.Join(f.ws, "nul.dat2"), []byte{'a', 0, 'b'})
	if res, _ := readFileForPreview(filepath.Join(f.ws, "nul.dat2")); !res.Binary {
		t.Errorf("NUL bytes not detected as binary: %+v", res)
	}
	mustWrite(t, filepath.Join(f.ws, "a.zip"), []byte("hello"))
	if res, _ := readFileForPreview(filepath.Join(f.ws, "a.zip")); !res.Binary {
		t.Errorf("binary extension not short-circuited: %+v", res)
	}
	if res, _ := readFileForPreview(f.ws); res.Error != "IS_DIR" {
		t.Errorf("directory read = %+v", res)
	}
	big := bytes.Repeat([]byte("x"), maxTextBytes+10)
	mustWrite(t, filepath.Join(f.ws, "big.txt"), big)
	if res, _ := readFileForPreview(filepath.Join(f.ws, "big.txt")); !res.Truncated || len(res.Text) != maxTextBytes {
		t.Errorf("large text not truncated: truncated=%v len=%d", res.Truncated, len(res.Text))
	}
}

var previewOnce sync.Once

func startPreviewForTest(t *testing.T) {
	t.Helper()
	previewOnce.Do(func() {
		if err := startPreviewServer(); err != nil {
			t.Fatal(err)
		}
	})
}

func fetchStatus(t *testing.T, url string) (int, string) {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return res.StatusCode, string(body)
}

func TestPreviewServerWorkspaceBoundary(t *testing.T) {
	f := newBoundaryFixture(t)
	startPreviewForTest(t)
	link := filepath.Join(f.ws, "linked")
	linkDirForTest(t, f.outside, link)

	if code, body := fetchStatus(t, toPreviewURL(filepath.Join(f.ws, "inside.txt"))); code != 200 || body != "INSIDE" {
		t.Errorf("inside file = %d %q", code, body)
	}
	if code, _ := fetchStatus(t, toPreviewURL(filepath.Join(f.outside, "marker.txt"))); code != 403 {
		t.Errorf("outside file = %d, want 403", code)
	}
	if code, _ := fetchStatus(t, toPreviewURL(filepath.Join(link, "marker.txt"))); code != 403 {
		t.Errorf("file reached through link to outside = %d, want 403", code)
	}
	if code, _ := fetchStatus(t, toPreviewURL(filepath.Join(f.ws, "missing.txt"))); code != 404 {
		t.Errorf("missing file = %d, want 404", code)
	}
	if code, _ := fetchStatus(t, previewBase+"../"+strings.TrimLeft(filepath.ToSlash(filepath.Join(f.outside, "marker.txt")), "/")); code == 200 {
		t.Error("dot-dot escape was served")
	}

	// 自定义 scheme 入口与端口入口走同一道授权。
	for _, c := range []struct {
		path string
		want int
	}{
		{filepath.Join(f.ws, "inside.txt"), 200},
		{filepath.Join(f.outside, "marker.txt"), 403},
		{filepath.Join(link, "marker.txt"), 403},
	} {
		req := httptest.NewRequest("GET", "/"+filepath.ToSlash(c.path), nil)
		rec := httptest.NewRecorder()
		servePreview(rec, req)
		if rec.Code != c.want {
			t.Errorf("servePreview(%s) = %d, want %d", c.path, rec.Code, c.want)
		}
	}
}

func TestPreviewURLCarriesFileVersion(t *testing.T) {
	f := newBoundaryFixture(t)
	startPreviewForTest(t)
	a := &App{}
	file := filepath.Join(f.ws, "versioned.svg")
	mustWrite(t, file, []byte(`<svg xmlns="http://www.w3.org/2000/svg"/>`))
	first := a.PreviewURL(file)
	url1, _ := first["url"].(string)
	if !regexp.MustCompile(`[?&]v=\d+-\d+$`).MatchString(url1) {
		t.Fatalf("preview url has no version: %v", first)
	}
	if code, _ := fetchStatus(t, url1); code != 200 {
		t.Errorf("versioned url status = %d", code)
	}
	mustWrite(t, file, []byte(`<svg xmlns="http://www.w3.org/2000/svg" width="9" height="9"/>`))
	second := a.PreviewURL(file)
	if url2, _ := second["url"].(string); url2 == url1 {
		t.Errorf("url did not change after the file changed: %s", url2)
	}
	if res := a.PreviewURL(filepath.Join(f.outside, "marker.txt")); res["error"] != "EACCES_ROOT" {
		t.Errorf("outside preview url = %v", res)
	}
}

func TestResolveImages(t *testing.T) {
	f := newBoundaryFixture(t)
	startPreviewForTest(t)
	png := []byte("\x89PNG\r\n\x1a\n")
	mustWrite(t, filepath.Join(f.ws, "figures", "ok.png"), png)
	mustWrite(t, filepath.Join(f.ws, "figures", "note.txt"), []byte("x"))
	mustWrite(t, filepath.Join(f.outside, "secret.png"), png)
	huge := filepath.Join(f.ws, "figures", "huge.png")
	mustWrite(t, huge, nil)
	if err := os.Truncate(huge, imgMaxBytes+1); err != nil {
		t.Fatal(err)
	}
	doc := filepath.Join(f.ws, "doc.md")
	mustWrite(t, doc, []byte("x"))

	srcs := []string{
		"figures/ok.png", "../outside/secret.png", "figures/nope.png", "/figures/ok.png",
		"javascript:alert(1)", "figures/note.txt", "figures", "figures/huge.png", "figures/ok.png?x=1#h",
	}
	res := (&App{}).ResolveImages(doc, srcs)
	items, _ := res["items"].([]imageItem)
	if len(items) != len(srcs) {
		t.Fatalf("items = %d, want %d: %v", len(items), len(srcs), res)
	}
	versioned := regexp.MustCompile(`figures/ok\.png\?v=\d+-\d+$`)
	for i, want := range []string{"", "EACCES_ROOT", "ENOENT", "", "EBAD_SRC", "ENOT_IMAGE", "ENOT_FILE", "ETOO_LARGE", ""} {
		it := items[i]
		if it.Error != want {
			t.Errorf("%q: error = %q, want %q", srcs[i], it.Error, want)
		}
		if want == "" && !versioned.MatchString(it.URL) {
			t.Errorf("%q: url = %q, want versioned figures/ok.png", srcs[i], it.URL)
		}
		if want != "" && it.URL != "" {
			t.Errorf("%q: failed item carries url %q", srcs[i], it.URL)
		}
	}
	if code, _ := fetchStatus(t, items[0].URL); code != 200 {
		t.Errorf("resolved image status = %d", code)
	}

	many := make([]string, maxMdImages+20)
	for i := range many {
		many[i] = "figures/ok.png"
	}
	if got := (&App{}).ResolveImages(doc, many)["items"].([]imageItem); len(got) != maxMdImages {
		t.Errorf("items for %d srcs = %d, want cap %d", len(many), len(got), maxMdImages)
	}
	if res := (&App{}).ResolveImages(filepath.Join(f.outside, "x.md"), []string{"a.png"}); res["error"] != "EACCES_ROOT" {
		t.Errorf("markdown outside workspace = %v", res)
	}
}

func TestDesiredWebViews(t *testing.T) {
	rect := &webSyncRect{X: 0, Y: 0, Width: 400, Height: 300}
	one := desiredWebViews([]webSyncItem{{URL: "http://127.0.0.1:9/doc", Visible: true, Rect: rect}})
	if len(one) != 1 || !one["http://127.0.0.1:9/doc"].Visible {
		t.Fatalf("http url = %v", one)
	}
	hidden := desiredWebViews([]webSyncItem{{URL: "http://127.0.0.1:9/two", Visible: false}})
	if got, ok := hidden["http://127.0.0.1:9/two"]; !ok || got.Visible {
		t.Errorf("hidden item must keep its view but stay hidden: %v", hidden)
	}
	noRect := desiredWebViews([]webSyncItem{{URL: "http://127.0.0.1:9/two", Visible: true}})
	if got, ok := noRect["http://127.0.0.1:9/two"]; !ok || got.Visible {
		t.Errorf("visible item without a rect must stay hidden: %v", noRect)
	}
	var bad []webSyncItem
	for _, u := range []string{"javascript:alert(1)", "file:///C:/secret", "data:text/html,x", "https://user:pass@a.example/", "ms-msdt:/id"} {
		bad = append(bad, webSyncItem{URL: u, Visible: true, Rect: rect})
	}
	if got := desiredWebViews(bad); len(got) != 0 {
		t.Errorf("illegal urls kept views: %v", got)
	}
	dup := desiredWebViews([]webSyncItem{
		{URL: "http://a.example/", Visible: false},
		{URL: "http://a.example/", Visible: true, Rect: rect},
		{URL: "http://a.example/", Visible: false},
	})
	if len(dup) != 1 || !dup["http://a.example/"].Visible {
		t.Errorf("duplicate urls = %v, want one visible entry", dup)
	}
	var many []webSyncItem
	for i := 0; i < maxWebViews+4; i++ {
		many = append(many, webSyncItem{URL: "http://a.example/" + strconv.Itoa(i), Visible: true, Rect: rect})
	}
	if got := desiredWebViews(many); len(got) != maxWebViews {
		t.Errorf("views = %d, want cap %d", len(got), maxWebViews)
	}
}
