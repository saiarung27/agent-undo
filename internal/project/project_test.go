package project

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRootFindsGit(t *testing.T) {
	d := t.TempDir()
	d, _ = filepath.EvalSymlinks(d)
	os.MkdirAll(filepath.Join(d, ".git"), 0o755)
	os.MkdirAll(filepath.Join(d, "a", "b"), 0o755)
	r, err := Root(filepath.Join(d, "a", "b"))
	if err != nil || r != d {
		t.Fatalf("got %q %v", r, err)
	}
	// deleted cwd walks up
	r, err = Root(filepath.Join(d, "a", "gone", "deeper"))
	if err != nil || r != d {
		t.Fatalf("deleted: got %q %v", r, err)
	}
}

func TestInside(t *testing.T) {
	if !Inside("/a/b", "/a/b/c") || !Inside("/a/b", "/a/b") || Inside("/a/b", "/a/bc") || Inside("/a/b", "/a") {
		t.Fatal("Inside wrong")
	}
}

func TestTooBroad(t *testing.T) {
	h, _ := os.UserHomeDir()
	if !TooBroad("/") || !TooBroad(h) {
		t.Fatal("expected too broad")
	}
}

func TestCanonicalKeepsDeletedTail(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks unavailable")
	}
	want, _ := filepath.EvalSymlinks(real)
	got := Canonical(filepath.Join(link, "gone", "deeper"))
	if got != filepath.Join(want, "gone", "deeper") {
		t.Fatalf("got %s", got)
	}
}
