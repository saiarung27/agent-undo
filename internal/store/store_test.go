package store

import (
	"errors"
	"github.com/saiarung27/agent-undo/internal/project"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

func write(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, root, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("read %s: %v", rel, err)
	}
	return string(b)
}

func exists(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, filepath.FromSlash(rel)))
	return err == nil
}

// tree lists every file under root with its contents, skipping ignored dirs.
func tree(t *testing.T, root string) string {
	var lines []string
	filepath.Walk(root, func(p string, fi os.FileInfo, err error) error {
		if err != nil || p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		switch {
		case fi.Mode()&os.ModeSymlink != 0:
			l, _ := os.Readlink(p)
			lines = append(lines, rel+" -> "+l)
		case fi.IsDir():
			lines = append(lines, rel+"/")
		default:
			b, _ := os.ReadFile(p)
			lines = append(lines, rel+"="+string(b)+" "+fi.Mode().String())
		}
		return nil
	})
	sort.Strings(lines)
	return strings.Join(lines, "\n")
}

func setup(t *testing.T) (*Store, string) {
	t.Helper()
	base := t.TempDir()
	root := filepath.Join(base, "proj")
	home := filepath.Join(base, "oops-home")
	os.MkdirAll(root, 0o755)
	write(t, root, "README.md", "hello")
	write(t, root, "src/main.go", "package main")
	write(t, root, "src/deep/a.txt", "a")
	write(t, root, ".env", "SECRET=1")
	write(t, root, ".git/HEAD", "ref: refs/heads/main")
	os.MkdirAll(filepath.Join(root, "empty"), 0o755)
	os.Chmod(filepath.Join(root, "src/main.go"), 0o755)
	os.Symlink("src/main.go", filepath.Join(root, "link"))
	write(t, root, "node_modules/big/index.js", "ignored")
	s, err := Open(home, root)
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func take(t *testing.T, s *Store, cmd string) *SnapResult {
	t.Helper()
	r, err := s.Take(SnapOptions{Kind: KindAuto, Command: cmd, Agent: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestRmRfEverythingThenUndo(t *testing.T) {
	s, root := setup(t)
	want := tree(t, root)
	take(t, s, "rm -rf ./*")
	// Agent wipes the whole project folder, including .git, and the folder itself.
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) > 0 {
		t.Fatalf("problems: %v", res.Problems)
	}
	// node_modules is ignored, so it can't come back; everything else must.
	os.RemoveAll(filepath.Join(root, "node_modules"))
	wantNoNM := strings.Join(filterLines(want, "node_modules"), "\n")
	if got := tree(t, root); got != wantNoNM {
		t.Fatalf("tree mismatch\nwant:\n%s\ngot:\n%s", wantNoNM, got)
	}
}

func filterLines(s, skip string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if !strings.HasPrefix(l, skip) {
			out = append(out, l)
		}
	}
	return out
}

func TestUndoRemovesNewFilesAndRevertsEdits(t *testing.T) {
	s, root := setup(t)
	before := tree(t, root)
	take(t, s, "some command")
	write(t, root, "src/main.go", "corrupted")
	write(t, root, "new.txt", "new")
	os.Remove(filepath.Join(root, ".env"))
	os.RemoveAll(filepath.Join(root, "empty"))
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if got := tree(t, root); got != before {
		t.Fatalf("want\n%s\ngot\n%s", before, got)
	}
	ops := map[string]string{}
	for _, c := range res.Changes {
		ops[c.Path] = c.Op
	}
	if ops["new.txt"] != "deleted" || ops["src/main.go"] != "modified" || ops[".env"] != "added" {
		t.Fatalf("changes: %v", res.Changes)
	}
	// The removed new.txt is kept in the pre-restore backup: redo brings it back.
	if _, err := s.Redo(); err != nil {
		t.Fatal(err)
	}
	if read(t, root, "new.txt") != "new" || read(t, root, "src/main.go") != "corrupted" || exists(root, ".env") {
		t.Fatal("redo did not bring back the later state")
	}
}

func TestInPlaceEditDoesNotCorruptSnapshot(t *testing.T) {
	s, root := setup(t)
	take(t, s, "x")
	// Append in place (same inode), as `>>` would.
	f, _ := os.OpenFile(filepath.Join(root, "README.md"), os.O_WRONLY|os.O_APPEND, 0)
	f.WriteString(" EXTRA")
	f.Close()
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if got := read(t, root, "README.md"); got != "hello" {
		t.Fatalf("got %q", got)
	}
}

func TestDedupeAndIncremental(t *testing.T) {
	s, root := setup(t)
	r1 := take(t, s, "first")
	if r1.Deduped || r1.Snapshot.NewObjects == 0 {
		t.Fatalf("first snapshot should store objects: %+v", r1.Snapshot.Meta)
	}
	r2 := take(t, s, "ls")
	if !r2.Deduped || r2.Snapshot.Seq != r1.Snapshot.Seq {
		t.Fatalf("unchanged tree should reuse snapshot")
	}
	write(t, root, "README.md", "changed")
	r3 := take(t, s, "third")
	if r3.Deduped || r3.Snapshot.NewObjects != 1 {
		t.Fatalf("one changed file should add one object, got %d", r3.Snapshot.NewObjects)
	}
	ms, _ := s.List()
	if len(ms) != 2 || ms[0].Commands[0] != "ls" {
		t.Fatalf("metas: %+v", ms)
	}
}

func TestUndoSkipsSnapshotsTakenAfterTheDamage(t *testing.T) {
	s, root := setup(t)
	take(t, s, "rm -rf src")
	os.RemoveAll(filepath.Join(root, "src"))
	write(t, root, "out.log", "test output") // agent keeps going
	take(t, s, "npm test")                   // snapshot of the damaged state
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	// The newest snapshot (npm test) differs from now only by nothing... it
	// matches the damaged state, so Undo must go back to the one before rm.
	if read(t, root, "src/main.go") != "package main" || exists(root, "out.log") {
		t.Fatalf("restored wrong snapshot:\n%s", tree(t, root))
	}
}

func TestUndoTwiceStepsFurtherBack(t *testing.T) {
	s, root := setup(t)
	write(t, root, "v.txt", "1")
	take(t, s, "c1")
	write(t, root, "v.txt", "2")
	take(t, s, "c2")
	write(t, root, "v.txt", "3")
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if read(t, root, "v.txt") != "2" {
		t.Fatal("first undo should give 2")
	}
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if read(t, root, "v.txt") != "1" {
		t.Fatalf("second undo should give 1, got %s", read(t, root, "v.txt"))
	}
	if _, err := s.Undo(); !errors.Is(err, ErrNothing) {
		t.Fatalf("third undo: want ErrNothing, got %v", err)
	}
	if read(t, root, "v.txt") != "1" {
		t.Fatal("failed undo must not change files")
	}
}

func TestRestoreOnlySomePaths(t *testing.T) {
	s, root := setup(t)
	r := take(t, s, "x")
	write(t, root, "README.md", "edited")
	os.RemoveAll(filepath.Join(root, "src"))
	res, err := s.Restore(r.Snapshot, []string{"src"})
	if err != nil {
		t.Fatal(err)
	}
	if read(t, root, "src/deep/a.txt") != "a" || read(t, root, "README.md") != "edited" {
		t.Fatal("partial restore touched the wrong files")
	}
	if len(res.Changes) != 2 {
		t.Fatalf("changes %v", res.Changes)
	}
}

func TestIgnoreFile(t *testing.T) {
	s, root := setup(t)
	write(t, root, ".oopsignore", "*.log\nbigdir/\n!node_modules/\n")
	write(t, root, "x.log", "log")
	write(t, root, "bigdir/blob", "blob")
	r := take(t, s, "x")
	paths := map[string]bool{}
	for _, e := range r.Snapshot.Entries {
		paths[e.Path] = true
	}
	if paths["x.log"] || paths["bigdir/blob"] || !paths["node_modules/big/index.js"] || !paths[".git/HEAD"] {
		t.Fatalf("ignore rules wrong: %v", paths)
	}
}

func TestPruneAndGC(t *testing.T) {
	s, root := setup(t)
	for i := 0; i < 5; i++ {
		write(t, root, "v.txt", strings.Repeat("x", i+1))
		take(t, s, "c")
	}
	n, err := s.Prune(2, 0)
	if err != nil || n != 3 {
		t.Fatalf("prune removed %d, %v", n, err)
	}
	ms, _ := s.List()
	if len(ms) != 2 {
		t.Fatalf("left %d", len(ms))
	}
	// Remaining snapshots must still restore fine.
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
}

func TestStoreInsideProjectRefused(t *testing.T) {
	d := t.TempDir()
	if _, err := Open(filepath.Join(d, ".oops"), d); err == nil {
		t.Fatal("expected refusal")
	}
}

func TestKnownRoots(t *testing.T) {
	s, root := setup(t)
	if rs := KnownRoots(s.Home); len(rs) != 1 || rs[0] != project.Canonical(root) {
		t.Fatalf("roots %v", rs)
	}
}
