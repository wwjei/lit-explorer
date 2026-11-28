//go:build windows

package main

import (
	"path/filepath"
	"testing"
)

func TestTrimExtendedPrefix(t *testing.T) {
	for in, want := range map[string]string{
		`\\?\C:\Users\a`:      `C:\Users\a`,
		`\\?\UNC\srv\share\x`: `\\srv\share\x`,
		`C:\plain`:            `C:\plain`,
	} {
		if got := trimExtendedPrefix(in); got != want {
			t.Errorf("trimExtendedPrefix(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestResolveMountPointsFailsClosed(t *testing.T) {
	if got, err := resolveMountPoints(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatalf("an unresolvable path must return an error, got %q", got)
	}
	dir := t.TempDir()
	if got, err := resolveMountPoints(dir); err != nil || got == "" {
		t.Fatalf("existing directory: %q %v", got, err)
	}
}
