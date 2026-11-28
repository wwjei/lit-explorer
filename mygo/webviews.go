package main

import (
	"math"
	"net/url"
	"strings"

	"github.com/egoist/mygo"
)

const maxWebViews = 6

// WebSync 实现 web:sync：按地址保活子 webview，并更新矩形 / 可见性。
// 地址不在列表里的视图销毁；同一地址只留一份。
func (a *App) WebSync(list []webSyncItem) map[string]any {
	var result map[string]any
	mygo.RunOnMain(func() { result = a.syncWebViews(list) })
	return result
}

// desiredWebViews 只留合法的 http(s) 地址，同一地址优先保留可见的那条，最多 maxWebViews 个。
func desiredWebViews(list []webSyncItem) map[string]webSyncItem {
	desired := map[string]webSyncItem{}
	for _, raw := range list {
		if len(desired) >= maxWebViews {
			break
		}
		if !validWebURL(raw.URL) {
			continue
		}
		want := webSyncItem{URL: raw.URL, Visible: raw.Visible && raw.Rect != nil, Rect: raw.Rect}
		if prev, ok := desired[raw.URL]; ok && (prev.Visible || !want.Visible) {
			continue
		}
		desired[raw.URL] = want
	}
	return desired
}

// 与 OnState / WebReload 同在 UI 线程，状态改变与 SetVisible 不会交错。
func (a *App) syncWebViews(list []webSyncItem) map[string]any {
	desired := desiredWebViews(list)

	a.webMu.Lock()
	existing := make(map[string]*webViewRec, len(a.webViews))
	for u, rec := range a.webViews {
		existing[u] = rec
	}
	a.webMu.Unlock()

	for url, rec := range existing {
		if _, keep := desired[url]; !keep {
			rec.view.Destroy()
			a.webMu.Lock()
			delete(a.webViews, url)
			a.webMu.Unlock()
		}
	}

	for url, want := range desired {
		rec := existing[url]
		if rec == nil {
			// 先以空矩形创建，加载成功前不让原生窗口盖住宿主卡片。
			view, err := a.win.NewChildWebView(mygo.ChildWebViewOptions{URL: url})
			if err != nil {
				evWebState.Emit(a.win, map[string]any{
					"url": url, "status": "error", "code": "VIEW_FAILED", "desc": err.Error(),
				})
				continue
			}
			rec = &webViewRec{view: view, status: "loading"}
			view.OnState(func(st mygo.ChildWebViewState) { a.emitWebState(rec, st) })
			a.webMu.Lock()
			if a.webViews == nil {
				a.webViews = map[string]*webViewRec{}
			}
			a.webViews[url] = rec
			a.webMu.Unlock()
		}
		rec.visible = want.Visible
		if want.Visible && want.Rect != nil {
			rec.view.SetRect(rectOf(*want.Rect))
		}
		rec.syncVisibility()
	}
	return map[string]any{"ok": true}
}

func rectOf(r webSyncRect) mygo.Rectangle {
	return mygo.Rectangle{
		X: int(math.Round(r.X)), Y: int(math.Round(r.Y)),
		Width: int(math.Round(r.Width)), Height: int(math.Round(r.Height)),
	}
}

func (a *App) emitWebState(rec *webViewRec, st mygo.ChildWebViewState) {
	if st.Status == "popup" {
		// 页面要开新窗口：交给系统浏览器
		openExternal(st.CurrentURL)
		return
	}
	evWebState.Emit(a.win, rec.applyState(st))
}

func (rec *webViewRec) applyState(st mygo.ChildWebViewState) map[string]any {
	switch st.Status {
	case "loading", "loaded", "error", "gone":
		rec.status = st.Status
		rec.syncVisibility()
	}
	payload := map[string]any{"url": st.URL, "status": st.Status}
	switch st.Status {
	case "loaded":
		if rec.loaded.Swap(true) {
			payload["status"] = "navigated"
		}
		payload["currentUrl"] = st.CurrentURL
	case "error":
		payload["code"] = st.Code
		payload["desc"] = st.Desc
	case "gone":
		payload["reason"] = st.Desc
	}
	return payload
}

func (a *App) WebReload(raw string) map[string]any {
	result := map[string]any{"ok": false}
	mygo.RunOnMain(func() {
		a.webMu.Lock()
		rec := a.webViews[raw]
		a.webMu.Unlock()
		if rec == nil {
			return
		}
		// 主动清掉失败卡片，仍等 loaded 后再显示；loaded 不重置，保留 navigated 语义。
		a.emitWebState(rec, mygo.ChildWebViewState{URL: raw, Status: "loading"})
		rec.view.Reload()
		result["ok"] = true
	})
	return result
}

func (a *App) OpenExternalURL(raw string) map[string]any {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
		return map[string]any{"error": "BAD_URL"}
	}
	if err := mygo.Shell.OpenExternal(u.String()); err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"ok": true}
}
