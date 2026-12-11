package classify

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// On macOS /home and /tmp are symlinks. A project under one, even one that
// doesn't exist yet, must still count as inside itself.
func TestInsideThroughSymlinkedParent(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need admin rights on Windows")
	}
	// Not under the temp dir: Outside ignores paths there.
	dir, err := os.MkdirTemp(".", "symroot")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	if dir, err = filepath.Abs(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("real", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "link", "u", "proj") // does not exist
	for _, cmd := range []string{"rm -rf build", "find . -delete", `echo x > out`} {
		if got := Outside(cmd, root, root); len(got) != 0 {
			t.Errorf("Outside(%q) = %v, want nothing", cmd, got)
		}
	}
}
