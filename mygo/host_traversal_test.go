package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 绝对路径之外的几种写法也必须落在授权根内：.. 回退、指向根外的文件链接、经由根外链接的写入。
func TestTraversalAndLinkEscapes(t *testing.T) {
	f := newBoundaryFixture(t)

	dotdot := filepath.Join(f.ws, "..", "outside", "marker.txt")
	if got := readCode(dotdot); got != "EACCES_ROOT" {
		t.Errorf("read via .. = %q, want EACCES_ROOT", got)
	}
	if got := readCode(filepath.Join(f.ws, "sub", "..", "inside.txt")); got != "INSIDE" {
		t.Errorf(".. that stays inside = %q, want INSIDE", got)
	}

	fileLink := filepath.Join(f.ws, "link.txt")
	if err := os.Symlink(filepath.Join(f.outside, "marker.txt"), fileLink); err != nil {
		t.Skipf("cannot create file symlink: %v", err)
	}
	if got := readCode(fileLink); got != "EACCES_ROOT" {
		t.Errorf("read through file link to outside = %q, want EACCES_ROOT", got)
	}

	dirLink := filepath.Join(f.ws, "dirlink")
	linkDirForTest(t, f.outside, dirLink)
	target := filepath.Join(dirLink, "escape.svg")
	res := writeSvgFile(target, "<svg/>", 0, 0, false)
	if res["error"] != "EACCES_ROOT" {
		t.Errorf("write through link to outside = %v, want EACCES_ROOT", res)
	}
	if _, err := os.Stat(filepath.Join(f.outside, "escape.svg")); err == nil {
		t.Error("file was created outside the authorized root")
	}
}
