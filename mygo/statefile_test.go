package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func asMap(t *testing.T, v any) map[string]any {
	t.Helper()
	m, ok := v.(map[string]any)
	if !ok {
		t.Fatalf("got %T (%v), want object", v, v)
	}
	return m
}

func asList(t *testing.T, v any) []any {
	t.Helper()
	l, ok := v.([]any)
	if !ok {
		t.Fatalf("got %T (%v), want array", v, v)
	}
	return l
}

func TestPatchFromPageKeepsOnlyKnownFields(t *testing.T) {
	isolateState(t)
	ok := t.TempDir()
	offerRoot(ok)
	denied := filepath.Join(t.TempDir(), "never-offered")

	state := patchFromPage(map[string]any{
		"theme":          "dark",
		"previewOpen":    false,
		"previewWidth":   float64(99999),
		"leftSplitRatio": float64(5),
		"window":         map[string]any{"width": 1200, "height": 800, "webPreferences": map[string]any{"sandbox": false}},
		"lastRoot":       denied,
		"recentRoots":    []any{denied},
		"projects": []any{
			map[string]any{"path": ok, "name": "ok", "icon": map[string]any{"type": "glyph", "id": "code"}},
			map[string]any{"path": denied, "name": "bad"},
			map[string]any{"path": ok, "icon": map[string]any{"type": "image", "data": "data:text/html,<script>"}},
			map[string]any{"path": ok, "icon": map[string]any{"type": "text", "text": " 中文A "}},
			map[string]any{"path": ok, "icon": map[string]any{"type": "image", "data": "data:image/svg+xml;base64,PHN2Zy8+"}},
			map[string]any{"path": ok, "icon": map[string]any{"type": "glyph", "id": "../x"}},
		},
	})

	if state["window"] != nil {
		t.Errorf("page set window: %v", state["window"])
	}
	if state["lastRoot"] != "" {
		t.Errorf("page set lastRoot: %v", state["lastRoot"])
	}
	if recent := asList(t, state["recentRoots"]); len(recent) != 0 {
		t.Errorf("page set recentRoots: %v", recent)
	}
	if state["theme"] != "dark" || state["previewOpen"] != false {
		t.Errorf("ordinary preferences not saved: %v %v", state["theme"], state["previewOpen"])
	}
	if state["previewWidth"] != float64(10000) {
		t.Errorf("previewWidth = %v, want 10000", state["previewWidth"])
	}
	if state["leftSplitRatio"] != 0.92 {
		t.Errorf("leftSplitRatio = %v, want 0.92", state["leftSplitRatio"])
	}
	projects := asList(t, state["projects"])
	if len(projects) != 5 {
		t.Fatalf("projects = %d, want only offered paths (5)", len(projects))
	}
	for _, p := range projects {
		if asMap(t, p)["path"] == denied {
			t.Error("unoffered project path was kept")
		}
	}
	icons := make([]any, len(projects))
	for i, p := range projects {
		icons[i] = asMap(t, p)["icon"]
	}
	assertJSONEqual(t, icons[0], map[string]any{"type": "glyph", "id": "code"})
	if icons[1] != nil {
		t.Errorf("non-image data url icon kept: %v", icons[1])
	}
	assertJSONEqual(t, icons[2], map[string]any{"type": "text", "text": "中文"})
	if icons[3] != nil {
		t.Errorf("svg data url icon kept: %v", icons[3])
	}
	if icons[4] != nil {
		t.Errorf("glyph id with path characters kept: %v", icons[4])
	}
}

func TestPatchFromPageRejectsWrongTypes(t *testing.T) {
	isolateState(t)
	state := patchFromPage(map[string]any{
		"theme": "neon", "previewOpen": "yes", "previewWidth": "wide", "projects": "x", "favorites": []any{},
	})
	if state["theme"] != "light" || state["previewOpen"] != true || state["previewWidth"] != float64(0) {
		t.Errorf("wrong-typed values changed state: %v", state)
	}
	if len(asList(t, state["projects"])) != 0 || len(asMap(t, state["favorites"])) != 0 {
		t.Errorf("wrong-typed projects/favorites kept: %v %v", state["projects"], state["favorites"])
	}
}

func TestNormalizeWebURL(t *testing.T) {
	for in, want := range map[string]string{
		" HTTP://A.EXAMPLE ":          "http://a.example/",
		"https://a.example:443/x?y=1": "https://a.example/x?y=1",
		"http://a.example:8080":       "http://a.example:8080/",
		"https://a.example/doc?x=1#h": "https://a.example/doc?x=1#h",
		"https://a.example?x=1":       "https://a.example/?x=1",
		"https://a.example/#100%":     "https://a.example/#100%",
		"https://a.example/a%b/c%2":   "https://a.example/a%b/c%2",
		"https://a.example/#100%25":   "https://a.example/#100%25",
		"https://a.example/x%20y?q=%": "https://a.example/x%20y?q=%",
	} {
		if got := normalizeWebURL(in); got != want {
			t.Errorf("normalizeWebURL(%q) = %q, want %q", in, got, want)
		}
		if again := normalizeWebURL(want); again != want {
			t.Errorf("normalizeWebURL is not idempotent for %q: %q", want, again)
		}
	}
	for _, in := range []string{
		"", "javascript:alert(1)", "file:///C:/secret", "data:text/html,x", "ms-msdt:/id",
		"https://user:pass@a.example/", "https://a.example/\tfoo", "https://a.example/\nfoo",
		"https://a.example\\@evil.example/", "http:", "http://", "//a.example/", "a.example",
		"https://a.example/" + strings.Repeat("x", maxURLChars),
		"https://a%b.example/", "https://a.example:8%0/", "https://a.example/" + lonePercentMark,
		// 输入未超限，但规范化（百分号转义）后超限：不能放行一个下次读取就会被拒绝的地址
		"https://a.example/" + strings.Repeat("中", 230),
	} {
		if got := normalizeWebURL(in); got != "" {
			t.Errorf("normalizeWebURL(%q) = %q, want rejection", in, got)
		}
	}
}

func TestWebHostAcceptsLiteralPercent(t *testing.T) {
	for in, want := range map[string]string{
		"https://www.a.example/#100%": "a.example",
		"https://a.example/x%2":       "a.example",
		"https://a%b.example/":        "",
	} {
		if got := webHost(in); got != want {
			t.Errorf("webHost(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSanitizeFavorites(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a.md")
	out := sanitizeFavorites(map[string]any{
		"ws": []any{
			map[string]any{"path": file, "name": "a", "isDir": false, "kind": "md"},
			map[string]any{"kind": "web", "url": "https://example.com/doc?x=1#h", "name": "文档"},
			map[string]any{"kind": "web", "url": "https://example.com/doc?x=1#h", "name": "重复"},
			map[string]any{"kind": "web", "url": "javascript:alert(1)", "name": "bad"},
			map[string]any{"kind": "web", "url": "https://example.com/no-name"},
			map[string]any{"kind": "web", "url": "https://www.example.org/no-name", "path": "/etc/evil"},
			"not-an-object",
		},
	})
	list := asList(t, out["ws"])
	if len(list) != 4 {
		t.Fatalf("favorites = %d, want 4: %v", len(list), list)
	}
	if got := asMap(t, list[0])["path"]; got != file {
		t.Errorf("file favorite path = %v", got)
	}
	first := asMap(t, list[1])
	if first["url"] != "https://example.com/doc?x=1#h" || first["kind"] != "web" || first["name"] != "文档" {
		t.Errorf("web favorite = %v", first)
	}
	if asMap(t, list[2])["name"] != "example.com" || asMap(t, list[3])["name"] != "example.org" {
		t.Errorf("default names = %v / %v", asMap(t, list[2])["name"], asMap(t, list[3])["name"])
	}
	for _, item := range list[1:] {
		if _, has := asMap(t, item)["path"]; has {
			t.Errorf("web favorite carries path: %v", item)
		}
	}

	many := make([]any, maxFavItems+25)
	for i := range many {
		many[i] = map[string]any{"path": filepath.Join(file, strconv.Itoa(i)), "kind": "txt"}
	}
	if got := asList(t, sanitizeFavorites(map[string]any{"ws": many})["ws"]); len(got) != maxFavItems {
		t.Errorf("favorites for one workspace = %d, want cap %d", len(got), maxFavItems)
	}
	if kind := asMap(t, asList(t, sanitizeFavorites(map[string]any{"ws": []any{map[string]any{"path": file}}})["ws"])[0])["kind"]; kind != "txt" {
		t.Errorf("missing kind = %v, want txt", kind)
	}
}

func TestSanitizeNavLayout(t *testing.T) {
	ws, a, b, c, d, third := "/ws", "/ws/a.md", "/ws/b.md", "/ws/c.md", "/ws/d.md", "/ws/third.md"
	nav := asMap(t, sanitizeNav(map[string]any{
		"path": []any{ws}, "sel": a, "mode": "source",
		"layout": map[string]any{
			"mainFloor": float64(99999),
			"pins": []any{
				map[string]any{"w": float64(100), "split": float64(2), "panes": []any{
					map[string]any{"path": a, "name": "a.md", "kind": "md", "mode": "source", "zoom": float64(99), "continuous": true},
					map[string]any{"kind": "web", "url": " HTTP://EXAMPLE.com/doc ", "name": "文档"},
					map[string]any{"path": third, "kind": "md"},
				}},
				map[string]any{"w": float64(500), "split": 0.4, "panes": []any{}},
				map[string]any{"w": float64(500), "split": 0.4, "panes": []any{map[string]any{"path": b, "kind": "evil"}}},
				map[string]any{"w": float64(500), "split": 0.4, "panes": []any{map[string]any{"path": c, "kind": "md"}}},
				map[string]any{"w": float64(500), "split": 0.4, "panes": []any{map[string]any{"path": d, "kind": "md"}}},
			},
		},
	}))
	if nav["mode"] != "source" {
		t.Errorf("nav mode = %v", nav["mode"])
	}
	layout := asMap(t, nav["layout"])
	pins := asList(t, layout["pins"])
	if len(pins) != maxPins {
		t.Fatalf("pins = %d, want %d", len(pins), maxPins)
	}
	col := asMap(t, pins[0])
	panes := asList(t, col["panes"])
	if len(panes) != maxPanesCol {
		t.Errorf("panes in a column = %d, want %d", len(panes), maxPanesCol)
	}
	if col["w"] != float64(240) || col["split"] != 0.8 || layout["mainFloor"] != 10000 {
		t.Errorf("bounds: w=%v split=%v mainFloor=%v, want 240 / 0.8 / 10000", col["w"], col["split"], layout["mainFloor"])
	}
	file := asMap(t, panes[0])
	if file["mode"] != "source" || file["zoom"] != float64(8) || file["continuous"] != true {
		t.Errorf("file pane = %v", file)
	}
	web := asMap(t, panes[1])
	if web["url"] != "http://example.com/doc" || web["path"] != "http://example.com/doc" || web["kind"] != "web" {
		t.Errorf("web pane = %v", web)
	}
	if kind := asMap(t, asList(t, asMap(t, pins[1])["panes"])[0])["kind"]; kind != "txt" {
		t.Errorf("unknown kind = %v, want txt", kind)
	}
	onlyBad := asMap(t, sanitizeNav(map[string]any{"layout": map[string]any{"pins": []any{
		map[string]any{"panes": []any{map[string]any{"kind": "web", "url": "javascript:alert(1)"}}},
	}}}))
	if _, has := onlyBad["layout"]; has {
		t.Errorf("layout with only illegal web panes was kept: %v", onlyBad["layout"])
	}
}

func TestWindowBoundsRejectsAbsurdSizes(t *testing.T) {
	w, h, _, _, placed := windowBounds(map[string]any{"width": 10, "height": 10})
	if w != 1280 || h != 900 || placed {
		t.Errorf("windowBounds(10x10) = %dx%d placed=%v, want defaults", w, h, placed)
	}
	w, h, x, y, placed := windowBounds(map[string]any{
		"width": 1200, "height": 800, "x": 10, "y": -20,
		"webPreferences": map[string]any{"sandbox": false},
	})
	if w != 1200 || h != 800 || x != 10 || y != -20 || !placed {
		t.Errorf("windowBounds = %d %d %d %d %v", w, h, x, y, placed)
	}
}

// 渲染层与原生侧必须一致的上限：不一致会让界面允许保存、原生静默截断。
func TestLimitsMatchSharedContracts(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "src", "shared", "contracts.js"))
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	num := func(name string) int {
		m := regexp.MustCompile(name + `:\s*(\d+)`).FindStringSubmatch(src)
		if m == nil {
			t.Fatalf("%s not found in contracts.js", name)
		}
		n, _ := strconv.Atoi(m[1])
		return n
	}
	for name, got := range map[string]int{
		"MAX_PINS":          maxPins,
		"MAX_PANES_PER_COL": maxPanesCol,
		"MAX_PROJECTS":      maxProjects,
		"MAX_FAV_ITEMS":     maxFavItems,
		"MAX_URL_CHARS":     maxURLChars,
		"MAX_MD_IMAGES":     maxMdImages,
	} {
		if want := num(name); got != want {
			t.Errorf("%s: contracts.js = %d, Go = %d", name, want, got)
		}
	}
	block := regexp.MustCompile(`(?s)PINNED_KINDS:.*?\]`).FindString(src)
	kinds := regexp.MustCompile(`'([a-z]+)'`).FindAllStringSubmatch(block, -1)
	if len(kinds) != len(pinnedKinds) {
		t.Errorf("PINNED_KINDS: contracts.js has %d kinds, Go has %d", len(kinds), len(pinnedKinds))
	}
	for _, k := range kinds {
		if !pinnedKinds[k[1]] {
			t.Errorf("PINNED_KINDS: %q missing from Go", k[1])
		}
	}
}
