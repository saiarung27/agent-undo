package clone

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFileCopiesAndHashes(t *testing.T) {
	d := t.TempDir()
	src := filepath.Join(d, "a")
	os.WriteFile(src, []byte("hello"), 0o644)
	dst := filepath.Join(d, "b")
	sum, _, err := File(src, dst, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if sum != "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" {
		t.Fatalf("bad sum %s", sum)
	}
	// Changing the source in place must not change the copy.
	f, _ := os.OpenFile(src, os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString(" world")
	f.Close()
	b, _ := os.ReadFile(dst)
	if string(b) != "hello" {
		t.Fatalf("copy changed: %q", b)
	}
}
