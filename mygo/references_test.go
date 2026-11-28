package main

import (
	"os"
	"path/filepath"
	"testing"
)

// 外部参考目录：添加、去重、链接越界、移除与项目切换。
func TestAddReferenceDirRules(t *testing.T) {
	isolateState(t)
	project, _ := realPath(t.TempDir())
	external, _ := realPath(t.TempDir())
	other, _ := realPath(t.TempDir())
	file := filepath.Join(external, "ref.svg")
	mustWrite(t, file, []byte("<svg/>"))
	allowResolvedRoot(project)
	a := &App{referenceRoot: project}

	added := a.addReference(project, a.seq, external)
	if dirs, _ := added["dirs"].([]string); len(dirs) != 1 {
		t.Fatalf("add real directory: %v", added)
	}
	if data, _ := readFileForPreview(file); data.Text != "<svg/>" {
		t.Fatalf("reference file not readable: %v", data)
	}
	if again := a.addReference(project, a.seq, external); len(again["dirs"].([]string)) != 1 || len(savedReferences(project)) != 1 {
		t.Fatalf("duplicate reference saved twice: %v %v", again, savedReferences(project))
	}
	if self := a.addReference(project, a.seq, project); len(self["dirs"].([]string)) != 1 {
		t.Fatalf("workspace root added as reference: %v", self)
	}
	if bad := a.addReference(project, a.seq, filepath.Join(external, "ref.svg")); bad["error"] != "NOT_A_DIRECTORY" {
		t.Fatalf("file accepted as reference directory: %v", bad)
	}

	link := filepath.Join(external, "escape")
	if err := os.Symlink(other, link); err == nil {
		mustWrite(t, filepath.Join(other, "secret"), []byte("x"))
		if _, err := assertAllowed(filepath.Join(link, "secret")); err == nil {
			t.Error("a link inside a reference directory escaped to another directory")
		}
	}

	if got := a.RemoveReferenceDir(external); len(got["dirs"].([]string)) != 0 {
		t.Fatalf("remove: %v", got)
	}
	if _, err := assertAllowed(file); err == nil {
		t.Error("removed reference is still readable")
	}
}

func TestAddReferenceDirDiscardsResultAfterProjectSwitch(t *testing.T) {
	isolateState(t)
	project, _ := realPath(t.TempDir())
	next, _ := realPath(t.TempDir())
	external, _ := realPath(t.TempDir())
	allowResolvedRoot(project)
	a := &App{referenceRoot: project}
	pickedAt := a.seq
	a.referenceRoot, a.seq = next, a.seq+1
	a.references = nil
	if got := a.addReference(project, pickedAt, external); got["error"] != "SUPERSEDED" {
		t.Fatalf("stale picker result = %v, want SUPERSEDED", got)
	}
	if len(a.ReferenceDirs()) != 0 || len(savedReferences(next)) != 0 || len(savedReferences(project)) != 0 {
		t.Fatal("stale picker result leaked into a project")
	}
}

func TestAddReferenceDirLimit(t *testing.T) {
	isolateState(t)
	project, _ := realPath(t.TempDir())
	allowResolvedRoot(project)
	a := &App{referenceRoot: project}
	for i := 0; i < 32; i++ {
		dir, _ := realPath(t.TempDir())
		if got := a.addReference(project, a.seq, dir); got["error"] != nil {
			t.Fatalf("add %d: %v", i, got)
		}
	}
	extra, _ := realPath(t.TempDir())
	if got := a.addReference(project, a.seq, extra); got["error"] != "LIMIT" {
		t.Fatalf("33rd reference = %v, want LIMIT", got)
	}
}
