package store

import (
	"crypto/sha256"
	"fmt"
	"io/fs"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// state is everything a restore must bring back: type, mode, contents
// and link targets of every path.
func treeState(t *testing.T, root string) string {
	t.Helper()
	var lines []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		fi, err := os.Lstat(p)
		if err != nil {
			t.Fatal(err)
		}
		mode := fi.Mode().Perm()
		if runtime.GOOS == "windows" {
			mode &= 0o200 // Windows only has a read-only bit
		}
		switch {
		case fi.Mode()&fs.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			lines = append(lines, "l "+rel+" -> "+l)
		case fi.IsDir():
			lines = append(lines, fmt.Sprintf("d %s %o", rel, mode))
		default:
			b, _ := os.ReadFile(p)
			lines = append(lines, fmt.Sprintf("f %s %o %x", rel, mode, sha256.Sum256(b)))
		}
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

// Random changes, random snapshots, then restoring random earlier
// snapshots must always give back exactly what was there. Names come
// from a tiny alphabet so files, folders and links keep replacing each
// other at the same paths, and many changes happen within the same
// second, so the stat cache's racy-timestamp handling is exercised too.
func TestRandomChangesRestoreExactly(t *testing.T) {
	seeds := 40
	if testing.Short() {
		seeds = 5
	}
	if v, err := strconv.Atoi(os.Getenv("OOPS_RANDOM_SEEDS")); err == nil {
		seeds = v
	}
	for seed := 1; seed <= seeds; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { randomRun(t, int64(seed)) })
	}
}

func randomRun(t *testing.T, seed int64) {
	r := rand.New(rand.NewSource(seed))
	base := t.TempDir()
	root := filepath.Join(base, "p")
	os.MkdirAll(root, 0o755)
	s, err := Open(filepath.Join(base, "home"), root)
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"a", "b", "c", "A", "d.txt", "é", "sp ace"}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		names = []string{"a", "b", "c", "d.txt", "é", "sp ace"} // case-insensitive filesystems
	}
	rpath := func() string {
		depth := 1 + r.Intn(3)
		parts := make([]string, depth)
		for i := range parts {
			parts[i] = names[r.Intn(len(names))]
		}
		return filepath.Join(root, filepath.Join(parts...))
	}
	content := func() []byte {
		switch r.Intn(4) {
		case 0:
			return nil
		case 1:
			return []byte(fmt.Sprint(r.Intn(3))) // same size, different bytes
		default:
			b := make([]byte, r.Intn(70000))
			r.Read(b)
			return b
		}
	}
	mutate := func() {
		p := rpath()
		switch r.Intn(9) {
		case 0, 1, 2: // write a file, making parents
			os.MkdirAll(filepath.Dir(p), 0o755)
			if fi, err := os.Stat(p); err == nil && fi.IsDir() { // Stat: Chmod follows symlinks
				os.RemoveAll(p)
			}
			os.WriteFile(p, content(), 0o644)
		case 3: // edit in place, keeping size where possible
			if b, err := os.ReadFile(p); err == nil && len(b) > 0 {
				b[r.Intn(len(b))]++
				os.WriteFile(p, b, 0o644)
			}
		case 4:
			os.RemoveAll(p)
		case 5:
			os.MkdirAll(p, 0o755)
		case 6:
			if runtime.GOOS != "windows" {
				os.MkdirAll(filepath.Dir(p), 0o755)
				os.RemoveAll(p)
				os.Symlink(names[r.Intn(len(names))], p)
			}
		case 7:
			if runtime.GOOS != "windows" {
				modes := []fs.FileMode{0o644, 0o755, 0o600, 0o444}
				if fi, err := os.Stat(p); err == nil && fi.IsDir() { // Stat: Chmod follows symlinks
					// A folder its owner can't enter can't be snapshotted or checked by anyone but root.
					modes = []fs.FileMode{0o755, 0o700, 0o750, 0o711}
				}
				os.Chmod(p, modes[r.Intn(len(modes))])
			}
		case 8: // rename over something else
			q := rpath()
			os.MkdirAll(filepath.Dir(q), 0o755)
			os.Rename(p, q)
		}
	}
	type saved struct {
		seq   int
		state string
	}
	var snaps []saved
	for step := 0; step < 60; step++ {
		for n := r.Intn(6); n >= 0; n-- {
			mutate()
		}
		res, err := s.Take(SnapOptions{Kind: KindAuto, Command: fmt.Sprintf("step %d", step)})
		if err != nil {
			t.Fatal(err)
		}
		snaps = append(snaps, saved{res.Snapshot.Seq, treeState(t, root)})
		if r.Intn(5) == 0 {
			// Restore a random earlier snapshot and check it exactly.
			want := snaps[r.Intn(len(snaps))]
			snap, err := s.BySeq(want.seq)
			if err != nil {
				t.Fatal(err)
			}
			res, err := s.Restore(snap, nil)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Problems) > 0 {
				t.Fatalf("seed %d step %d: problems %v", seed, step, res.Problems)
			}
			if got := treeState(t, root); got != want.state {
				t.Fatalf("seed %d step %d: restore of #%d differs\n--- want\n%s\n--- got\n%s", seed, step, want.seq, want.state, got)
			}
			// And redo must give back what was there before the restore.
			before := snaps[len(snaps)-1].state
			if _, err := s.Redo(); err != nil {
				t.Fatal(err)
			}
			if got := treeState(t, root); got != before {
				t.Fatalf("seed %d step %d: redo differs\n--- want\n%s\n--- got\n%s", seed, step, before, got)
			}
		}
	}
}
