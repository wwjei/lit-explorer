package main

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"

	"github.com/egoist/mygo"
	"github.com/egoist/mygo/transfer"
	"golang.org/x/image/draw"
)

/* ------------------------------------------------------------------ *
 * 系统集成
 * ------------------------------------------------------------------ */

func (a *App) OpenPath(path string) map[string]any {
	abs, err := assertAllowed(path)
	if err != nil {
		return map[string]any{"error": codeOf(err), "message": err.Error()}
	}
	if err := mygo.Shell.OpenPath(abs); err != nil {
		return map[string]any{"error": "OPEN_FAILED", "message": err.Error()}
	}
	return map[string]any{"ok": true}
}

func (a *App) Reveal(path string) map[string]any {
	abs, err := assertAllowed(path)
	if err != nil {
		return map[string]any{"error": codeOf(err), "message": err.Error()}
	}
	mygo.Shell.ShowItemInFolder(abs)
	return map[string]any{"ok": true}
}

func (a *App) CopyText(text string) map[string]any {
	if err := mygo.Clipboard.Write(transfer.TextData(text)); err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"ok": true}
}

func (a *App) PickProjectIcon() map[string]any {
	paths, err := mygo.Dialog.Open(mygo.OpenDialogOptions{
		Parent: a.win, Title: "选择项目图标",
		Filters: []mygo.FileFilter{{Name: "图片", Extensions: []string{"png", "jpg", "jpeg", "gif", "webp"}}},
	})
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	if len(paths) == 0 {
		return map[string]any{"canceled": true}
	}
	f, err := os.Open(paths[0])
	if err != nil {
		return map[string]any{"error": "BAD_IMAGE"}
	}
	defer f.Close()
	var img image.Image
	switch strings.ToLower(filepath.Ext(paths[0])) {
	case ".jpg", ".jpeg":
		img, err = jpeg.Decode(f)
	case ".gif":
		img, err = gif.Decode(f)
	default:
		img, err = png.Decode(f)
		if err != nil {
			if _, seekErr := f.Seek(0, 0); seekErr == nil {
				img, err = jpeg.Decode(f)
			}
		}
	}
	if err != nil || img == nil {
		return map[string]any{"error": "BAD_IMAGE"}
	}
	dataURL, err := iconDataURL(img)
	if err != nil {
		return map[string]any{"error": err.Error()}
	}
	return map[string]any{"dataUrl": dataURL}
}

// iconDataURL 把图片等比缩到最长边 64px 并编码成 PNG data URL。
func iconDataURL(img image.Image) (string, error) {
	b := img.Bounds()
	scale := 64.0 / float64(max(b.Dx(), b.Dy()))
	dst := image.NewRGBA(image.Rect(0, 0, max(1, int(float64(b.Dx())*scale)), max(1, int(float64(b.Dy())*scale))))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return "", err
	}
	return "data:image/png;base64," + base64.StdEncoding.EncodeToString(buf.Bytes()), nil
}
