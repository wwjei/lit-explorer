package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 绝对路径之外的几种写法也必须落在授权根内：.. 回退、指向根外的文件链接、经由根外链接的写入。
func TestTraversalAndLinkEscapes(t *testing.T) {
	f := newBoundaryFixture(t)
	sep := string(os.PathSeparator)

	// filepath.Join 会先清掉 ..，所以这里手工拼接，让宿主真正收到带 .. 的路径。
	t.Run("dotdot", func(t *testing.T) {
		escape := f.ws + sep + ".." + sep + "outside" + sep + "marker.txt"
		if got := readCode(escape); got != "EACCES_ROOT" {
			t.Errorf("read via .. = %q, want EACCES_ROOT", got)
		}
		stays := f.ws + sep + "sub" + sep + ".." + sep + "inside.txt"
		mustWrite(t, filepath.Join(f.ws, "sub", "keep"), nil)
		if got := readCode(stays); got != "INSIDE" {
			t.Errorf(".. that stays inside = %q, want INSIDE", got)
		}
	})

	t.Run("file link", func(t *testing.T) {
		fileLink := filepath.Join(f.ws, "link.txt")
		if err := os.Symlink(filepath.Join(f.outside, "marker.txt"), fileLink); err != nil {
			t.Skipf("cannot create file symlink: %v", err)
		}
		if got := readCode(fileLink); got != "EACCES_ROOT" {
			t.Errorf("read through file link to outside = %q, want EACCES_ROOT", got)
		}
	})

	t.Run("dir link write", func(t *testing.T) {
		dirLink := filepath.Join(f.ws, "dirlink")
		linkDirForTest(t, f.outside, dirLink)
		res := writeSvgFile(filepath.Join(dirLink, "escape.svg"), "<svg/>", 0, 0, false)
		if res["error"] != "EACCES_ROOT" {
			t.Errorf("write through link to outside = %v, want EACCES_ROOT", res)
		}
		if _, err := os.Stat(filepath.Join(f.outside, "escape.svg")); err == nil {
			t.Error("file was created outside the authorized root")
		}
	})
}
