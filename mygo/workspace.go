package main

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/egoist/mygo"
)

/* ------------------------------------------------------------------ *
 * 工作区
 * ------------------------------------------------------------------ */

func (a *App) openWorkspace(dir string) map[string]any {
	return a.openWorkspaceWith(dir, resolveWorkspaceRoot, func(real string) {
		if a.win != nil && !a.win.IsDestroyed() {
			a.win.SetTitle(baseName(real) + " · lit explorer")
			evOpenRoot.Emit(a.win, real)
		}
	})
}

func resolveWorkspaceRoot(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	st, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return "", fmt.Errorf("not a directory: %s", abs)
	}
	return realPath(abs)
}

func (a *App) openWorkspaceWith(dir string, resolve func(string) (string, error), opened func(string)) map[string]any {
	// 在任何文件系统等待之前登记次序，慢的旧请求不能成为最后一次切换。
	a.seqMu.Lock()
	a.seq++
	seq := a.seq
	a.seqMu.Unlock()
	real, err := resolve(dir)
	references := []string{}
	if err == nil {
		references = savedReferences(real)
	}

	var result map[string]any
	commit := func() {
		a.seqMu.Lock()
		defer a.seqMu.Unlock()
		if seq != a.seq {
			result = map[string]any{"error": "SUPERSEDED"}
			return
		}
		if err != nil {
			result = map[string]any{"error": "NOT_A_DIRECTORY"}
			return
		}

		// 检查、授权、持久化和事件是一次提交；被取代的请求不能留下副作用。
		resetAllowedRoots()
		allowResolvedRoot(real)
		a.directoryService().activate(real)
		a.referenceRoot = real
		a.references = references
		for _, p := range references {
			allowReferenceRoot(p)
		}
		offerRoot(real)
		state := loadState()
		recent := []any{real}
		if old, ok := state["recentRoots"].([]any); ok {
			for _, r := range old {
				if s, ok := r.(string); ok && pathKey(s) != pathKey(real) && len(recent) < 8 {
					recent = append(recent, s)
				}
			}
		}
		patchInternal(map[string]any{"lastRoot": real, "recentRoots": recent})
		opened(real)
		result = map[string]any{"root": real}
	}
	if a.win != nil {
		// 先到 UI 线程再取锁，避免菜单 / 拖放在 UI 线程等锁而提交又等 UI。
		mygo.RunOnMain(commit)
	} else {
		commit()
	}
	return result
}

func (a *App) OpenRoot(dir string) map[string]any {
	if !isOfferedRoot(dir) {
		return map[string]any{"error": "NOT_OFFERED"}
	}
	return a.openWorkspace(dir)
}

func (a *App) PickFolder() map[string]any {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.win, Title: "选择项目目录", Directory: true,
	})
	if err != nil {
		return map[string]any{"error": "EPICK", "message": err.Error()}
	}
	if len(paths) == 0 {
		return map[string]any{"canceled": true}
	}
	return a.openWorkspace(paths[0])
}

func (a *App) GetSampleRoot() string {
	dir, err := appPathUserData()
	if err != nil {
		return ""
	}
	dest := filepath.Join(dir, "sample-project")
	if _, err := os.Stat(dest); err != nil {
		if err := extractEmbedded("sample-project", dest); err != nil {
			return ""
		}
	}
	return offerRoot(dest)
}

func extractEmbedded(prefix, dest string) error {
	src, err := fs.Sub(frontendFS, "frontend/"+prefix)
	if err != nil {
		return err
	}
	return fs.WalkDir(src, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		target := filepath.Join(dest, filepath.FromSlash(p))
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		data, err := fs.ReadFile(src, p)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o644)
	})
}
