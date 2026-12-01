package main

// 设置持久化。
// 渲染进程只能改界面偏好；window / lastRoot / recentRoots 由 Go 侧自己维护。

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	maxProjects  = 5
	maxFavItems  = 500
	maxFavKeys   = 200
	maxPathChars = 4096
	maxURLChars  = 2048
	maxNavLevels = 16
	maxPins      = 3
	maxPanesCol  = 2
)

func defaultState() map[string]any {
	return map[string]any{
		"theme":          "light",
		"previewOpen":    true,
		"previewWidth":   float64(0),
		"lastRoot":       "",
		"window":         nil,
		"recentRoots":    []any{},
		"projects":       []any{},
		"hideDot":        false,
		"favorites":      map[string]any{},
		"favTop":         false,
		"leftSplitRatio": 2.0 / 3.0,
		"previewDocx":    true,
		"previewPptx":    true,
	}
}

var stateMu sync.Mutex

func statePath() string {
	dir, err := appPathUserData()
	if err != nil {
		return "state.json"
	}
	return filepath.Join(dir, "state.json")
}

func loadState() map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	return loadStateLocked()
}

func loadStateLocked() map[string]any {
	out := defaultState()
	raw, err := os.ReadFile(statePath())
	if err != nil {
		return out
	}
	var saved map[string]any
	if json.Unmarshal(raw, &saved) != nil {
		return out
	}
	for k, v := range saved {
		out[k] = v
	}
	// 启动稍后才从这些项目登记 offered 根；磁盘加载只收敛结构，不按会话权限过滤。
	out["projects"] = sanitizeProjects(out["projects"], nil)
	out["favorites"] = sanitizeFavorites(out["favorites"])
	return out
}

func saveStateLocked(state map[string]any) {
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return
	}
	path := statePath()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, path)
}

// patchInternal 由 Go 侧维护字段（lastRoot / recentRoots / window）时使用。
func patchInternal(changes map[string]any) map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	state := loadStateLocked()
	for k, v := range changes {
		state[k] = v
	}
	saveStateLocked(state)
	return state
}

// patchFromPage 收敛渲染进程提交的补丁，对应 sanitizePatch()。
func patchFromPage(changes map[string]any) map[string]any {
	stateMu.Lock()
	defer stateMu.Unlock()
	state := loadStateLocked()
	if v, ok := changes["theme"].(string); ok && (v == "light" || v == "dark") {
		state["theme"] = v
	}
	for _, key := range []string{"previewOpen", "hideDot", "favTop", "previewDocx", "previewPptx"} {
		if v, ok := changes[key].(bool); ok {
			state[key] = v
		}
	}
	if v, ok := number(changes["previewWidth"]); ok {
		state["previewWidth"] = clamp(round(v), 0, 10000)
	}
	if v, ok := number(changes["leftSplitRatio"]); ok {
		state["leftSplitRatio"] = clamp(v, 0.08, 0.92)
	}
	if _, ok := changes["projects"]; ok {
		state["projects"] = sanitizeProjects(changes["projects"], isOfferedRoot)
	}
	if _, ok := changes["favorites"]; ok {
		state["favorites"] = sanitizeFavorites(changes["favorites"])
	}
	saveStateLocked(state)
	return state
}

// 磁盘项目只校验结构；页面提交还必须通过主进程提供的路径权限检查。
func sanitizeProjects(value any, pathAllowed func(string) bool) []any {
	list, ok := value.([]any)
	if !ok {
		return []any{}
	}
	out := []any{}
	for _, raw := range list {
		if len(out) >= maxProjects {
			break
		}
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		path, _ := p["path"].(string)
		if path == "" || len(path) > maxPathChars || (pathAllowed != nil && !pathAllowed(path)) {
			continue
		}
		name, _ := p["name"].(string)
		if name == "" {
			name = baseName(path)
		}
		item := map[string]any{"path": path, "name": truncate(name, 120)}
		if icon := sanitizeIcon(p["icon"]); icon != nil {
			item["icon"] = icon
		} else {
			item["icon"] = nil
		}
		item["nav"] = sanitizeNav(p["nav"])
		out = append(out, item)
	}
	return out
}

// 图标只认内置 glyph id、1–2 个字符的文字，或位图 data URL（不含 SVG，避免带脚本的矢量图）。
var (
	glyphIDPattern  = regexp.MustCompile(`^[A-Za-z0-9-]{1,40}$`)
	iconDataPattern = regexp.MustCompile(`^data:image/(?:png|jpeg|webp|gif|bmp|x-icon|vnd\.microsoft\.icon);base64,[A-Za-z0-9+/=]+$`)
)

func sanitizeIcon(value any) any {
	icon, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	switch icon["type"] {
	case "glyph":
		id, _ := icon["id"].(string)
		if glyphIDPattern.MatchString(id) {
			return map[string]any{"type": "glyph", "id": id}
		}
	case "image":
		data, _ := icon["data"].(string)
		if len(data) <= maxIconDataChar && iconDataPattern.MatchString(data) {
			return map[string]any{"type": "image", "data": data}
		}
	case "text":
		raw, _ := icon["text"].(string)
		raw = strings.NewReplacer("\r", " ", "\n", " ", "\t", " ").Replace(truncate(raw, 32))
		runes := []rune(strings.TrimSpace(raw))
		if len(runes) > 2 {
			runes = runes[:2]
		}
		if text := strings.TrimSpace(string(runes)); text != "" {
			return map[string]any{"type": "text", "text": text}
		}
	}
	return nil
}

func sanitizeNav(value any) any {
	nav, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	dirs := []any{}
	if raw, ok := nav["path"].([]any); ok {
		for _, d := range raw {
			if len(dirs) >= maxNavLevels {
				break
			}
			if s, ok := d.(string); ok && len(s) <= maxPathChars {
				dirs = append(dirs, s)
			}
		}
	}
	sel, _ := nav["sel"].(string)
	if len(sel) > maxPathChars {
		sel = ""
	}
	out := map[string]any{"path": dirs, "sel": sel, "mode": "preview"}
	if nav["mode"] == "source" {
		out["mode"] = "source"
	}
	if layout := sanitizeLayout(nav["layout"]); layout != nil {
		out["layout"] = layout
	}
	return out
}

// sanitizeLayout 收敛每个项目的固定列：顺序、宽度、分屏比例与每格内容。
func sanitizeLayout(value any) any {
	layout, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	pins := []any{}
	if raw, ok := layout["pins"].([]any); ok {
		for _, item := range raw {
			if len(pins) >= maxPins {
				break
			}
			col, ok := item.(map[string]any)
			if !ok {
				continue
			}
			panes := []any{}
			if saved, ok := col["panes"].([]any); ok {
				for _, p := range saved {
					if len(panes) >= maxPanesCol {
						break
					}
					if pane := sanitizePinnedPane(p); pane != nil {
						panes = append(panes, pane)
					}
				}
			}
			if len(panes) == 0 {
				continue
			}
			pins = append(pins, map[string]any{
				"w":     pinnedWidth(col["w"]),
				"split": clampNum(col["split"], 0.2, 0.8, 0.5),
				"panes": panes,
			})
		}
	}
	mainFloor := int(clampNum(layout["mainFloor"], 0, 10000, 0))
	if len(pins) == 0 && mainFloor == 0 {
		return nil
	}
	return map[string]any{"mainFloor": mainFloor, "pins": pins}
}

var pinnedKinds = map[string]bool{
	"html": true, "md": true, "docx": true, "pptx": true, "pdf": true, "js": true,
	"json": true, "css": true, "svg": true, "image": true, "txt": true,
}

// 宽度 0 表示未保存；保存过的列不窄于 240。
func pinnedWidth(v any) float64 {
	if n, ok := number(v); ok {
		return clamp(round(n), 240, 10000)
	}
	return 0
}

func sanitizePinnedPane(value any) any {
	raw, ok := value.(map[string]any)
	if !ok {
		return nil
	}
	mode := "preview"
	if raw["mode"] == "source" {
		mode = "source"
	}
	zoom := clampNum(raw["zoom"], 0, 8, 4)
	continuous := raw["continuous"] == true
	if raw["kind"] == "web" || raw["url"] != nil {
		rawURL, _ := raw["url"].(string)
		if rawURL == "" {
			rawURL, _ = raw["path"].(string)
		}
		pageURL := normalizeWebURL(rawURL)
		if pageURL == "" {
			return nil
		}
		name, _ := raw["name"].(string)
		if name == "" {
			name = webHost(pageURL)
		}
		return map[string]any{
			"path": pageURL, "name": truncate(name, 120), "kind": "web", "url": pageURL,
			"mode": mode, "zoom": zoom, "continuous": continuous,
		}
	}
	path, _ := raw["path"].(string)
	if path == "" || len(path) > maxPathChars {
		return nil
	}
	kind, _ := raw["kind"].(string)
	name, _ := raw["name"].(string)
	if name == "" {
		name = baseName(path)
	}
	if !pinnedKinds[kind] {
		kind = "txt"
	}
	return map[string]any{
		"path": path, "name": truncate(name, 255), "kind": kind,
		"mode": mode, "zoom": zoom, "continuous": continuous,
	}
}

func sanitizeFavorites(value any) map[string]any {
	favs, ok := value.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	out := map[string]any{}
	n := 0
	for key, list := range favs {
		if n >= maxFavKeys {
			break
		}
		if len(key) > maxPathChars {
			continue
		}
		items, ok := list.([]any)
		if !ok {
			continue
		}
		kept := []any{}
		seenWeb := map[string]bool{}
		for _, raw := range items {
			if len(kept) >= maxFavItems {
				break
			}
			item, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			kind, _ := item["kind"].(string)
			kind = truncate(kind, 24)
			if kind == "" {
				kind = "txt"
			}
			if kind == "web" {
				rawURL, _ := item["url"].(string)
				pageURL := normalizeWebURL(rawURL)
				if pageURL == "" || seenWeb[pageURL] {
					continue
				}
				seenWeb[pageURL] = true
				name, _ := item["name"].(string)
				if name == "" {
					name = webHost(pageURL)
				}
				kept = append(kept, map[string]any{
					"url": pageURL, "name": truncate(name, 120), "isDir": false, "kind": "web",
				})
				continue
			}
			path, _ := item["path"].(string)
			if path == "" || len(path) > maxPathChars {
				continue
			}
			name, _ := item["name"].(string)
			if name == "" {
				name = baseName(path)
			}
			kept = append(kept, map[string]any{
				"path": path, "name": truncate(name, 255), "isDir": item["isDir"] == true, "kind": kind,
			})
		}
		out[key] = kept
		n++
	}
	return out
}

func validWebURL(raw string) bool { return normalizeWebURL(raw) != "" }

// normalizeWebURL 返回规范化后的 http(s) 地址，不可用时返回空串。
// 与渲染进程的 new URL().toString() 保持幂等：已规范化的地址原样返回。
// 控制字符与反斜杠先拒绝：浏览器会忽略前者、把后者当成斜杠，解析结果会和这里不一致。
func normalizeWebURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || utf8.RuneCountInString(s) > maxURLChars {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '\\' {
			return ""
		}
	}
	// 浏览器把路径与片段里不成转义的 % 当字面量保留，net/url 会拒绝；解析前先换成占位符，输出时还原。
	if strings.Contains(s, lonePercentMark) {
		return ""
	}
	s = markLonePercents(s)
	u, err := url.Parse(s)
	if err != nil || u.Opaque != "" || u.User != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if host == "" || strings.Contains(host, lonePercentMark) || strings.Contains(u.Port(), lonePercentMark) {
		return ""
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	port := u.Port()
	if (scheme == "http" && port == "80") || (scheme == "https" && port == "443") {
		port = ""
	}
	if port != "" {
		host += ":" + port
	}
	path := u.EscapedPath()
	if path == "" {
		path = "/"
	}
	out := scheme + "://" + host + path
	if u.RawQuery != "" || u.ForceQuery {
		out += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		out += "#" + u.EscapedFragment()
	}
	out = strings.ReplaceAll(out, lonePercentMark, "%")
	if utf8.RuneCountInString(out) > maxURLChars {
		return ""
	}
	return out
}

const lonePercentMark = "~lonepct~"

func markLonePercents(s string) string {
	isHex := func(c byte) bool { return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F' }
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && !(i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2])) {
			b.WriteString(lonePercentMark)
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// webHost 是名称留空时的默认名：去掉 www. 的主机名。
func webHost(pageURL string) string {
	u, err := url.Parse(markLonePercents(pageURL))
	if err != nil || strings.Contains(u.Host, lonePercentMark) {
		return ""
	}
	return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
}

func number(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case int:
		return float64(n), true
	case int64:
		return float64(n), true
	}
	return 0, false
}

func clampNum(v any, min, max, fallback float64) float64 {
	if n, ok := number(v); ok {
		return clamp(n, min, max)
	}
	return fallback
}

func clamp(v, min, max float64) float64 {
	if v < min {
		return min
	}
	if v > max {
		return max
	}
	return v
}

func round(v float64) float64 {
	if v < 0 {
		return -round(-v)
	}
	return float64(int64(v + 0.5))
}

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

func baseName(path string) string {
	clean := strings.TrimRight(path, `\/`)
	if clean == "" {
		return path
	}
	if i := strings.LastIndexAny(clean, `\/`); i >= 0 {
		return clean[i+1:]
	}
	return clean
}
