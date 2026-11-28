package main

// Lit Explorer 原生宿主：用系统 WebView2 / WKWebView 承载渲染层，
// Go 侧实现 bridge.js 暴露的全部能力（文件系统、状态、菜单、协议、窗口）。
// 内嵌网页由 fork 的 ChildWebView 承载，状态与可见性在 UI 线程上同步。

import (
	"crypto/sha256"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/egoist/mygo"
	_ "golang.org/x/image/webp"
)

//go:embed all:frontend
var frontendFS embed.FS

//go:embed bridge.js
var bridgeJS string

var (
	evMeta           = mygo.NewEvent[map[string]any]("pv:meta")
	evOpenRoot       = mygo.NewEvent[string]("pv:open-root")
	evNoWorkspace    = mygo.NewEvent[struct{}]("pv:no-workspace")
	evTheme          = mygo.NewEvent[string]("pv:theme")
	evTogglePreview  = mygo.NewEvent[struct{}]("pv:toggle-preview")
	evRescan         = mygo.NewEvent[struct{}]("pv:rescan")
	evFocusSearch    = mygo.NewEvent[struct{}]("pv:focus-search")
	evToggleFavorite = mygo.NewEvent[map[string]any]("pv:toggle-favorite")
	evEditWeb        = mygo.NewEvent[map[string]any]("pv:edit-web")
	evPreviewPrefs   = mygo.NewEvent[map[string]any]("pv:preview-prefs")
	evMaximized      = mygo.NewEvent[bool]("pv:maximized")
	evWebState       = mygo.NewEvent[map[string]any]("pv:web-state")
)

type App struct {
	directoryMu      sync.Mutex
	directoryPlugins *directoryPluginService
	referenceRoot    string
	references       []string
	win              *mygo.Window
	seq              int
	seqMu            sync.Mutex
	saveTim          *time.Timer

	// 网页窗格：按地址保活一个子 webview
	webMu    sync.Mutex
	webViews map[string]*webViewRec
}

type webSyncRect struct {
	X      float64 `json:"x"`
	Y      float64 `json:"y"`
	Width  float64 `json:"width"`
	Height float64 `json:"height"`
}

type webSyncItem struct {
	URL     string       `json:"url"`
	Visible bool         `json:"visible"`
	Rect    *webSyncRect `json:"rect"`
}

type webView interface {
	SetRect(mygo.Rectangle)
	SetVisible(bool)
	Reload()
	Destroy()
}

type webViewRec struct {
	view    webView
	loaded  atomic.Bool // 只记录是否曾加载成功，用于区分 loaded / navigated
	status  string
	visible bool // 宿主希望显示；实际显示还取决于加载状态
}

func (rec *webViewRec) syncVisibility() {
	rec.view.SetVisible(rec.visible && rec.status == "loaded")
}

const frontendEntryURL = "/src/renderer/"

var app = &App{}

func main() {
	openArg := argValue("--open=")
	evalArg := argValue("--eval=")
	delay := 1500
	if v := argValue("--delay="); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			delay = n
		}
	}
	// --hold 让窗口在 eval 之后多留一会儿，供外部截图；0 表示立即退出
	hold := 0
	if v := argValue("--hold="); v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			hold = n
		}
	}

	web, err := fs.Sub(frontendFS, "frontend")
	if err != nil {
		log.Fatal(err)
	}
	mygo.App.SetName(productName)
	if profile := argValue("--user-data-dir="); profile != "" {
		absolute, err := filepath.Abs(profile)
		if err != nil {
			log.Fatal(err)
		}
		key := sha256.Sum256([]byte(absolute))
		mygo.App.SetName(fmt.Sprintf("%s.test.%x", productName, key[:8]))
	}
	// 独立 profile 使用独立实例锁，探针不会把命令交给用户正在使用的应用。
	if !mygo.App.RequestSingleInstanceLock() {
		return
	}
	mygo.App.SetName(productName)
	if override := argValue("--user-data-dir="); override != "" {
		abs, err := filepath.Abs(override)
		if err != nil {
			log.Fatal(err)
		}
		mygo.App.SetPath(mygo.PathUserData, abs)
		mygo.App.SetPath(mygo.PathCache, filepath.Join(abs, "cache"))
	} else {
		base, err := os.UserConfigDir()
		if err != nil {
			log.Fatal(err)
		}
		if err := migrateProductData(base); err != nil {
			log.Fatalf("迁移应用设置失败: %v", err)
		}
	}
	mygo.App.OnSecondInstance(func(args []string, wd string) {
		for _, arg := range args {
			if strings.HasPrefix(arg, "--open=") {
				app.openWorkspace(strings.TrimPrefix(arg, "--open="))
			}
		}
		if app.win != nil && !app.win.IsDestroyed() {
			app.win.Show()
			app.win.Focus()
		}
	})
	mygo.SetFrontend(web)

	if err := mygo.Protocol.HandleFunc("pv", servePreview); err != nil {
		log.Fatal(err)
	}
	mygo.BindAs("App", app)

	mygo.App.WhenReady(func() {
		if err := startPreviewServer(); err != nil {
			log.Fatal(err)
		}
		state := loadState()
		offerRoot(openArg)
		if root, _ := state["lastRoot"].(string); root != "" {
			offerRoot(root)
		}
		if recent, ok := state["recentRoots"].([]any); ok {
			for _, r := range recent {
				if s, ok := r.(string); ok {
					offerRoot(s)
				}
			}
		}
		if projects, ok := state["projects"].([]any); ok {
			for _, p := range projects {
				if m, ok := p.(map[string]any); ok {
					if s, ok := m["path"].(string); ok {
						offerRoot(s)
					}
				}
			}
		}
		createWindow(state)

		root := openArg
		if root == "" {
			root, _ = state["lastRoot"].(string)
		}
		app.win.Page().OnDidFinishLoad(func() {
			if root != "" {
				if res := app.openWorkspace(root); res["error"] != nil && res["error"] != "SUPERSEDED" {
					evNoWorkspace.Emit(app.win, struct{}{})
				}
			}
			if evalArg != "" {
				go runEval(evalArg, delay, hold)
			}
		})
	})

	if err := mygo.App.Run(); err != nil {
		log.Fatal(err)
	}
}

func createWindow(state map[string]any) {
	w, h, x, y, hasPos := windowBounds(state["window"])
	opts := mygo.WindowOptions{
		Title:     productName,
		URL:       frontendEntryURL,
		Width:     w,
		Height:    h,
		MinWidth:  900,
		MinHeight: 560,
		Hidden:    true,
		Frameless: true,
		Page:      mygo.PageOptions{PreloadScript: strings.ReplaceAll(bridgeJS, "__LIT_PLATFORM__", runtime.GOOS)},
	}
	if runtime.GOOS == "darwin" {
		opts.Frameless = false
		opts.TitleBarStyle = mygo.TitleBarHiddenInset
		opts.TitleBarHeight = 52
	}
	if hasPos {
		opts.X, opts.Y = x, y
	}
	app.win = mygo.NewWindow(opts)
	app.win.OnReadyToShow(func() { app.win.Show() })
	app.win.OnResize(func() { app.scheduleSaveBounds() })
	app.win.OnMove(func() { app.scheduleSaveBounds() })
	app.win.OnMaximize(func() { evMaximized.Emit(app.win, true) })
	app.win.OnUnmaximize(func() { evMaximized.Emit(app.win, false) })
	app.win.OnFileDrop(func(e *mygo.FileDropEvent) {
		for _, p := range e.Paths {
			if st, err := os.Stat(p); err == nil && st.IsDir() {
				offerRoot(p)
				app.openWorkspace(p)
				return
			}
		}
	})
}

func runEval(file string, delay, hold int) {
	time.Sleep(time.Duration(delay) * time.Millisecond)
	code, err := os.ReadFile(file)
	if err != nil {
		fmt.Println("[eval] " + err.Error())
		mygo.App.Quit()
		return
	}
	val, err := app.win.Page().Eval(string(code))
	if err != nil {
		fmt.Println("[eval] error: " + err.Error())
	} else {
		raw, _ := json.Marshal(val)
		fmt.Println("[eval] " + string(raw))
	}
	if hold > 0 {
		time.Sleep(time.Duration(hold) * time.Millisecond)
	} else {
		time.Sleep(300 * time.Millisecond)
	}
	mygo.App.Quit()
}

func windowBounds(value any) (int, int, int, int, bool) {
	w, h := 1280, 900
	m, ok := value.(map[string]any)
	if !ok {
		return w, h, 0, 0, false
	}
	if n, ok := number(m["width"]); ok && n >= 200 {
		w = int(clamp(n, 200, 10000))
	}
	if n, ok := number(m["height"]); ok && n >= 200 {
		h = int(clamp(n, 200, 10000))
	}
	x, okX := number(m["x"])
	y, okY := number(m["y"])
	if !okX || !okY {
		return w, h, 0, 0, false
	}
	return w, h, int(clamp(x, -100000, 100000)), int(clamp(y, -100000, 100000)), true
}

func (a *App) scheduleSaveBounds() {
	if a.saveTim != nil {
		a.saveTim.Stop()
	}
	a.saveTim = time.AfterFunc(300*time.Millisecond, func() {
		mygo.RunOnMain(func() {
			if a.win != nil {
				saveWindowBounds(a.win)
			}
		})
	})
}

type windowGeometry interface {
	IsDestroyed() bool
	IsMinimized() bool
	IsMaximized() bool
	Bounds() mygo.Rectangle
}

// 在 UI 线程上一起检查状态和读取几何，避免最大化切入两者之间。
func saveWindowBounds(win windowGeometry) {
	if win.IsDestroyed() || win.IsMinimized() || win.IsMaximized() {
		return
	}
	b := win.Bounds()
	patchInternal(map[string]any{"window": map[string]any{
		"width": b.Width, "height": b.Height, "x": b.X, "y": b.Y,
	}})
}

func argValue(prefix string) string {
	for _, a := range os.Args[1:] {
		if strings.HasPrefix(a, prefix) {
			return strings.TrimPrefix(a, prefix)
		}
	}
	return ""
}

func appPathUserData() (string, error) {
	return mygo.App.Path(mygo.PathUserData)
}
