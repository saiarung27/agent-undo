package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestRealRepoTimings measures snapshot and restore speed on a real
// project. Run with OOPS_BENCH_DIR=/path/to/a/copy/of/a/repo (it will be
// modified: a folder is deleted and restored).
func TestRealRepoTimings(t *testing.T) {
	dir := os.Getenv("OOPS_BENCH_DIR")
	if dir == "" {
		t.Skip("set OOPS_BENCH_DIR to run")
	}
	home := t.TempDir()
	s, err := Open(home, dir)
	if err != nil {
		t.Fatal(err)
	}
	step := func(name string, f func()) {
		start := time.Now()
		f()
		t.Logf("%-34s %8.0f ms", name, float64(time.Since(start).Microseconds())/1000)
	}
	var r *SnapResult
	step("first snapshot (full copy)", func() { r, err = s.Take(SnapOptions{Command: "first"}) })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("files=%d bytes=%dMB cow=%v", r.Snapshot.Files, r.Snapshot.Bytes>>20, r.Snapshot.CoW)
	time.Sleep(2100 * time.Millisecond) // let the racy-file window pass
	step("snapshot, nothing changed", func() { r, err = s.Take(SnapOptions{Command: "noop"}) })
	step("snapshot, nothing changed (2)", func() { r, err = s.Take(SnapOptions{Command: "noop2"}) })
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("changed"), 0o644)
	step("snapshot, one file changed", func() { r, err = s.Take(SnapOptions{Command: "edit"}) })
	victim := filepath.Join(dir, "src")
	os.RemoveAll(victim)
	var res *RestoreResult
	step("oops after rm -rf src", func() { res, err = s.Undo() })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("restored %d changes, problems=%d", len(res.Changes), len(res.Problems))
}
