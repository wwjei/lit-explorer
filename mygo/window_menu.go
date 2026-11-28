package main

import (
	"io/fs"
	"log"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
)

/* ------------------------------------------------------------------ *
 * 设置与窗口
 * ------------------------------------------------------------------ */

func (a *App) GetState() map[string]any {
	return loadState()
}

func (a *App) SetState(changes map[string]any) map[string]any {
	return patchFromPage(changes)
}

func (a *App) Minimize() map[string]any {
	a.win.Minimize()
	return map[string]any{"ok": true}
}

func (a *App) ToggleMaximize() bool {
	if a.win.IsMaximized() {
		a.win.Unmaximize()
	} else {
		a.win.Maximize()
	}
	return a.win.IsMaximized()
}

func (a *App) CloseWindow() map[string]any {
	a.win.Close()
	return map[string]any{"ok": true}
}

func (a *App) IsMaximized() bool {
	return a.win.IsMaximized()
}

/* ------------------------------------------------------------------ *
 * 菜单
 * ------------------------------------------------------------------ */

func (a *App) OpenContextMenu(payload map[string]any) map[string]any {
	kind, _ := payload["kind"].(string)
	target, _ := payload["path"].(string)

	if kind == "web" {
		raw, _ := payload["url"].(string)
		if !validWebURL(raw) {
			return map[string]any{"ok": false}
		}
		name, _ := payload["name"].(string)
		if name == "" {
			name = raw
		}
		items := []*mygo.MenuItem{
			{Label: "在浏览器中打开", Click: func(*mygo.MenuItem, *mygo.Window) { openExternal(raw) }},
			{Label: "复制链接", Click: func(*mygo.MenuItem, *mygo.Window) { copyText(raw) }},
			{Label: "编辑链接…", Click: func(*mygo.MenuItem, *mygo.Window) {
				evEditWeb.Emit(a.win, map[string]any{"url": raw, "name": name})
			}},
			mygo.Separator(),
			{Label: "从快速访问中移除", Click: func(*mygo.MenuItem, *mygo.Window) {
				evToggleFavorite.Emit(a.win, map[string]any{"url": raw, "name": name, "kind": "web"})
			}},
			mygo.Separator(),
			{Label: "刷新已变化内容", Accelerator: "F5", Click: func(*mygo.MenuItem, *mygo.Window) {
				evRescan.Emit(a.win, struct{}{})
			}},
		}
		mygo.NewMenu(items).Popup(a.win)
		return map[string]any{"ok": true}
	}

	var items []*mygo.MenuItem
	if target != "" && kind == "file" {
		items = append(items,
			&mygo.MenuItem{Label: "用默认程序打开", Click: func(*mygo.MenuItem, *mygo.Window) { openPath(target) }},
			mygo.Separator())
	} else if target != "" && kind == "folder" {
		items = append(items,
			&mygo.MenuItem{Label: "在资源管理器中打开", Click: func(*mygo.MenuItem, *mygo.Window) { openPath(target) }},
			mygo.Separator())
	}
	if target != "" {
		favorited, _ := payload["favorited"].(bool)
		label := "添加到快速访问"
		if favorited {
			label = "从快速访问中移除"
		}
		items = append(items,
			&mygo.MenuItem{Label: label, Click: func(*mygo.MenuItem, *mygo.Window) {
				evToggleFavorite.Emit(a.win, map[string]any{
					"path": target, "name": baseName(target), "isDir": kind == "folder",
				})
			}},
			mygo.Separator(),
			&mygo.MenuItem{Label: "复制路径", Click: func(*mygo.MenuItem, *mygo.Window) { copyText(target) }},
			&mygo.MenuItem{Label: "复制名称", Click: func(*mygo.MenuItem, *mygo.Window) { copyText(baseName(target)) }},
			&mygo.MenuItem{Label: fileManagerLabel(), Click: func(*mygo.MenuItem, *mygo.Window) { reveal(target) }},
			mygo.Separator())
	}
	items = append(items, &mygo.MenuItem{Label: "刷新已变化内容", Accelerator: "F5", Click: func(*mygo.MenuItem, *mygo.Window) {
		evRescan.Emit(a.win, struct{}{})
	}})
	items = platformMenu(items)
	mygo.NewMenu(items).Popup(a.win)
	return map[string]any{"ok": true}
}

func (a *App) OpenAppMenu() map[string]any {
	state := loadState()
	docx := state["previewDocx"] != false
	pptx := state["previewPptx"] != false
	items := []*mygo.MenuItem{
		{Label: "打开文件夹…", Accelerator: "Ctrl+O", Click: func(*mygo.MenuItem, *mygo.Window) { a.PickFolder() }},
		{Label: "打开示例项目", Click: func(*mygo.MenuItem, *mygo.Window) { a.openWorkspace(a.GetSampleRoot()) }},
		{Label: "注册文件夹右键菜单", Click: func(*mygo.MenuItem, *mygo.Window) { a.configureFolderMenu(true) }},
		{Label: "取消文件夹右键菜单", Click: func(*mygo.MenuItem, *mygo.Window) { a.configureFolderMenu(false) }},
		mygo.Separator(),
		{Label: "刷新已变化内容", Accelerator: "F5", Click: func(*mygo.MenuItem, *mygo.Window) { evRescan.Emit(a.win, struct{}{}) }},
		{Label: "在当前文件中查找", Accelerator: "Ctrl+F", Click: func(*mygo.MenuItem, *mygo.Window) { evFocusSearch.Emit(a.win, struct{}{}) }},
		{Label: "快捷键", Submenu: []*mygo.MenuItem{
			{Label: "↑ / ↓　选择", Disabled: true},
			{Label: "→　进入目录", Disabled: true},
			{Label: "←　返回上级", Disabled: true},
			{Label: "⏎　打开文件", Disabled: true},
			{Label: "Ctrl+F　预览内查找", Disabled: true},
			{Label: "双击　用默认程序打开", Disabled: true},
		}},
		mygo.Separator(),
		{Label: "显示 / 隐藏预览面板", Accelerator: "Ctrl+B", Click: func(*mygo.MenuItem, *mygo.Window) { evTogglePreview.Emit(a.win, struct{}{}) }},
		{Label: "切换明暗主题", Accelerator: "Ctrl+Shift+L", Click: func(*mygo.MenuItem, *mygo.Window) { a.toggleTheme() }},
		mygo.Separator(),
		{Label: "启用 Word (.docx) 内嵌预览", Type: mygo.MenuItemCheckbox, Checked: docx, Click: func(*mygo.MenuItem, *mygo.Window) {
			a.togglePreviewPref("previewDocx")
		}},
		{Label: "启用 PPT (.pptx) 内嵌预览", Type: mygo.MenuItemCheckbox, Checked: pptx, Click: func(*mygo.MenuItem, *mygo.Window) {
			a.togglePreviewPref("previewPptx")
		}},
		mygo.Separator(),
		{Label: "开发者工具", Accelerator: "F12", Click: func(*mygo.MenuItem, *mygo.Window) { a.win.Page().OpenDevTools() }},
		mygo.Separator(),
		{Label: "功能特性说明", Click: func(*mygo.MenuItem, *mygo.Window) { a.openBundled("FEATURES.md") }},
		{Label: "第三方许可", Click: func(*mygo.MenuItem, *mygo.Window) {
			a.openBundled("notices/THIRD-PARTY-NOTICES.md")
		}},
		{Label: "示例项目目录", Click: func(*mygo.MenuItem, *mygo.Window) { a.openWorkspace(a.GetSampleRoot()) }},
	}
	items = platformMenu(items)
	mygo.NewMenu(items).Popup(a.win)
	return map[string]any{"ok": true}
}

// openBundled 把随二进制分发的文档（FEATURES.md、第三方许可）落到 userData 再交给
// 系统默认程序。每次都重写：升级后 exe 里的是新版本，别让旧副本留在磁盘上。
// 它们不在工作区内，所以不走 assertAllowed。
func (a *App) openBundled(name string) {
	dir, err := appPathUserData()
	if err != nil {
		return
	}
	data, err := fs.ReadFile(frontendFS, "frontend/"+name)
	if err != nil {
		return
	}
	dest := filepath.Join(dir, "bundled", filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return
	}
	if err := os.WriteFile(dest, data, 0o644); err != nil {
		return
	}
	openPath(dest)
}

func (a *App) toggleTheme() {
	state := loadState()
	theme := "dark"
	if state["theme"] == "dark" {
		theme = "light"
	}
	patchInternal(map[string]any{"theme": theme})
	evTheme.Emit(a.win, theme)
}

func (a *App) togglePreviewPref(key string) {
	state := loadState()
	next := state[key] == false
	patchInternal(map[string]any{key: next})
	state = loadState()
	evPreviewPrefs.Emit(a.win, map[string]any{
		"previewDocx": state["previewDocx"] != false,
		"previewPptx": state["previewPptx"] != false,
	})
}

func openPath(path string) {
	_ = mygo.Shell.OpenPath(path)
}

func reveal(path string) {
	mygo.Shell.ShowItemInFolder(path)
}

func copyText(text string) {
	_ = mygo.Clipboard.Write(transfer.TextData(text))
}

func openExternal(raw string) {
	if u, err := url.Parse(raw); err == nil && (u.Scheme == "http" || u.Scheme == "https") {
		_ = mygo.Shell.OpenExternal(u.String())
	}
}

// 注册项只使用当前用户的注册表，不提升权限。
func (a *App) configureFolderMenu(enable bool) {
	if runtime.GOOS != "windows" {
		return
	}
	key := `HKCU\Software\Classes\Directory\shell\LitExplorer`
	exe, err := os.Executable()
	if err != nil {
		log.Print(err)
		return
	}
	// 清理由旧产品名称创建的登记；不存在时无需提示。
	_ = exec.Command("reg.exe", "delete", `HKCU\Software\Classes\Directory\shell\LitExplorerMyGo`, "/f").Run()
	commands := [][]string{{"delete", key, "/f"}}
	if enable {
		commands = [][]string{
			{"add", key, "/ve", "/d", "用 Lit Explorer 打开", "/f"},
			{"add", key, "/v", "Icon", "/d", exe, "/f"},
			{"add", key + `\command`, "/ve", "/d", `"` + exe + `" "--open=%1"`, "/f"},
		}
	}
	for _, args := range commands {
		if out, err := exec.Command("reg.exe", args...).CombinedOutput(); err != nil {
			log.Printf("文件夹菜单设置失败: %v %s", err, out)
			mygo.Dialog.Message(mygo.MessageOptions{Parent: a.win, Message: "文件夹菜单设置失败", Detail: string(out), Buttons: []string{"确定"}})
			return
		}
	}
}

// 原生菜单沿用同一业务操作，仅调整平台相关文案与快捷键。
func fileManagerLabel() string {
	if runtime.GOOS == "darwin" {
		return "在 Finder 中显示"
	}
	return "在资源管理器中显示"
}
func platformMenu(items []*mygo.MenuItem) []*mygo.MenuItem {
	if runtime.GOOS != "darwin" {
		return items
	}
	out := make([]*mygo.MenuItem, 0, len(items))
	for _, item := range items {
		if item.Label == "注册文件夹右键菜单" || item.Label == "取消文件夹右键菜单" {
			continue
		}
		item.Accelerator = strings.ReplaceAll(item.Accelerator, "Ctrl+", "Cmd+")
		item.Label = strings.ReplaceAll(item.Label, "Ctrl+", "⌘")
		if item.Submenu != nil {
			item.Submenu = platformMenu(item.Submenu)
		}
		out = append(out, item)
	}
	return out
}
