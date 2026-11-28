package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

/* ------------------------------------------------------------------ *
 * 文件系统
 * ------------------------------------------------------------------ */

func (a *App) List(dir string, requestID int) map[string]any {
	abs, entries, err := listDir(dir)
	if err != nil {
		return map[string]any{"error": codeOf(err), "message": err.Error()}
	}
	statEntries(abs, entries, func(dir string, metas map[string]any) {
		if a.win != nil && !a.win.IsDestroyed() {
			evMeta.Emit(a.win, map[string]any{"dir": dir, "metas": metas, "requestId": requestID})
		}
	})
	return map[string]any{"dir": abs, "entries": entries}
}

func (a *App) Read(path string) readResult {
	res, _ := readFileForPreview(path)
	return res
}

func (a *App) ReadBytes(path string) bytesResult {
	return readFileBytes(path)
}

func (a *App) Stat(target string) statResult {
	return statPath(target)
}

func (a *App) WriteSvg(path, content string, expected map[string]any) map[string]any {
	size, okSize := number(expected["size"])
	mtime, okMtime := number(expected["mtime"])
	return writeSvgFile(path, content, int64(size), mtime, okSize && okMtime)
}

func (a *App) PreviewURL(path string) map[string]any {
	abs, err := assertAllowed(path)
	if err != nil {
		return map[string]any{"error": codeOf(err)}
	}
	version := ""
	if st, err := os.Stat(abs); err == nil {
		version = previewVersion(st)
	}
	return map[string]any{"url": toPreviewURL(abs) + version}
}

type imageItem struct {
	Src   string `json:"src"`
	URL   string `json:"url,omitempty"`
	Error string `json:"error,omitempty"`
}

func (a *App) ResolveImages(mdPath string, srcs []string) map[string]any {
	items := []imageItem{}
	base, err := assertAllowed(mdPath)
	if err != nil {
		return map[string]any{"error": codeOf(err), "items": items}
	}
	dir := filepath.Dir(base)
	rootList := allowedRootList()
	root := ""
	if len(rootList) > 0 {
		root = rootList[0]
	}
	if len(srcs) > maxMdImages {
		srcs = srcs[:maxMdImages]
	}
	for _, raw := range srcs {
		clean := cleanImageSrc(raw)
		if clean == "" {
			items = append(items, imageItem{Src: raw, Error: "EBAD_SRC"})
			continue
		}
		var abs string
		if (strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, `\`)) && root != "" {
			abs = filepath.Join(root, strings.TrimLeft(clean, `/\`))
		} else {
			abs = filepath.Join(dir, clean)
		}
		real, err := assertAllowed(abs)
		if err != nil {
			items = append(items, imageItem{Src: raw, Error: codeOf(err)})
			continue
		}
		st, err := os.Stat(real)
		if err != nil {
			code := "EIMG"
			if errors.Is(err, fs.ErrNotExist) {
				code = "ENOENT"
			}
			items = append(items, imageItem{Src: raw, Error: code})
			continue
		}
		if st.IsDir() {
			items = append(items, imageItem{Src: raw, Error: "ENOT_FILE"})
			continue
		}
		if st.Size() > imgMaxBytes {
			items = append(items, imageItem{Src: raw, Error: "ETOO_LARGE"})
			continue
		}
		if k := kindFor(real); k != "image" && k != "svg" {
			items = append(items, imageItem{Src: raw, Error: "ENOT_IMAGE"})
			continue
		}
		items = append(items, imageItem{Src: raw, URL: toPreviewURL(real) + previewVersion(st)})
	}
	return map[string]any{"items": items}
}

func cleanImageSrc(raw string) string {
	s := strings.TrimSpace(raw)
	if len(s) > imgSrcMax {
		return ""
	}
	if strings.HasPrefix(s, "<") && strings.HasSuffix(s, ">") {
		s = strings.TrimSpace(s[1 : len(s)-1])
	}
	if i := strings.IndexAny(s, "?#"); i >= 0 {
		s = s[:i]
	}
	if decoded, err := url.PathUnescape(s); err == nil {
		s = decoded
	}
	if s == "" {
		return ""
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return ""
		}
	}
	if i := strings.Index(s, ":"); i > 1 {
		return ""
	}
	if i := strings.Index(s, ":"); i >= 0 && i <= 1 && len(s) > i+1 {
		// 单字母盘符之外，冒号后不是路径分隔符的一律当协议头
		if s[i+1] != '/' && s[i+1] != '\\' {
			return ""
		}
	}
	if strings.HasPrefix(s, "//") || strings.HasPrefix(s, `\\`) {
		return ""
	}
	return s
}

func previewVersion(st fs.FileInfo) string {
	return "?v=" + strconv.FormatInt(st.ModTime().UnixMilli(), 10) + "-" + strconv.FormatInt(st.Size(), 10)
}

// WebView2 只把主框架发起的请求交给自定义 scheme，iframe 里的相对资源
// （HTML 预览的 css/js）根本到不了 Go 处理器。这里改用只绑 127.0.0.1 的
// 一次性预览服务：地址带随机令牌，仍按工作区白名单校验真实路径。
var previewBase string

func startPreviewServer() error {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return err
	}
	token := hex.EncodeToString(buf)
	prefix := "/" + token + "/"
	mux := http.NewServeMux()
	mux.HandleFunc(prefix, func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, prefix)
		if runtime.GOOS != "windows" {
			// 类 Unix 的绝对路径以 / 开头，toPreviewURL 为避免双斜杠重定向把它去掉了。
			p = "/" + strings.TrimPrefix(p, "/")
		} else {
			p = strings.TrimPrefix(p, "/")
		}
		if os.Getenv("MYGO_DEBUG") != "" {
			log.Printf("pv %s path=%q", r.Method, p)
		}
		abs, err := assertAllowed(p)
		if err != nil {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		data, err := os.ReadFile(abs)
		if err != nil {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", mimeFor(abs))
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Access-Control-Allow-Origin", "*")
		_, _ = w.Write(data)
	})
	go func() { _ = http.Serve(ln, mux) }()
	previewBase = "http://127.0.0.1:" + strconv.Itoa(ln.Addr().(*net.TCPAddr).Port) + prefix
	return nil
}

func toPreviewURL(abs string) string {
	normalized := filepath.ToSlash(abs)
	segs := strings.Split(normalized, "/")
	for i := range segs {
		segs[i] = url.PathEscape(segs[i])
	}
	joined := strings.Join(segs, "/")
	if runtime.GOOS != "windows" {
		// previewBase 已以 / 结尾；再带一个会让 ServeMux 把请求重定向到清理后的地址。
		joined = strings.TrimPrefix(joined, "/")
	}
	return previewBase + joined
}

func servePreview(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if os.Getenv("MYGO_DEBUG") != "" {
		log.Printf("pv %s host=%s path=%q", r.Method, r.Host, p)
	}
	if strings.HasPrefix(p, "/") && len(p) >= 3 && p[2] == ':' {
		p = p[1:]
	}
	abs, err := assertAllowed(p)
	if err != nil {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	data, err := os.ReadFile(abs)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", mimeFor(abs))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	_, _ = w.Write(data)
}
