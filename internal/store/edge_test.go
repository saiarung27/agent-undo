package store

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// A file oops couldn't read is recorded as present-but-unsaved. Restoring
// must leave it alone rather than delete it.
func TestUnreadableFileIsNeverDeleted(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a non-root Unix user to make a file unreadable")
	}
	s, root := setup(t)
	write(t, root, "secret.key", "k")
	os.Chmod(filepath.Join(root, "secret.key"), 0)
	defer os.Chmod(filepath.Join(root, "secret.key"), 0o600)
	r := take(t, s, "x")
	if len(r.Snapshot.Skipped) != 1 {
		t.Fatalf("skipped = %v", r.Snapshot.Skipped)
	}
	os.RemoveAll(filepath.Join(root, "src"))
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if !exists(root, "secret.key") || !exists(root, "src/main.go") {
		t.Fatal("restore lost files")
	}
}

func TestTooBigFileIsLeftAlone(t *testing.T) {
	s, root := setup(t)
	t.Setenv("OOPS_MAX_FILE_MB", "1")
	write(t, root, "big.bin", strings.Repeat("x", 2<<20))
	r := take(t, s, "x")
	found := false
	for _, e := range r.Snapshot.Entries {
		if e.Path == "big.bin" && e.Type == "x" {
			found = true
		}
	}
	if !found {
		t.Fatal("big file should be recorded as unsaved")
	}
	write(t, root, "big.bin", "changed by agent")
	os.Remove(filepath.Join(root, "README.md"))
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if read(t, root, "big.bin") != "changed by agent" || read(t, root, "README.md") != "hello" {
		t.Fatal("unexpected restore result")
	}
}

// If an agent swaps a folder for a symlink pointing outside the project,
// restoring must not write through it into the other location.
func TestRestoreDoesNotFollowSymlinkOutOfProject(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need Developer Mode on Windows")
	}
	s, root := setup(t)
	take(t, s, "x")
	outside := t.TempDir()
	os.RemoveAll(filepath.Join(root, "src"))
	if err := os.Symlink(outside, filepath.Join(root, "src")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	if fis, _ := os.ReadDir(outside); len(fis) != 0 {
		t.Fatalf("restore wrote outside the project: %v", fis)
	}
	if fi, err := os.Lstat(filepath.Join(root, "src")); err != nil || !fi.IsDir() {
		t.Fatal("src should be a real folder again")
	}
	if read(t, root, "src/deep/a.txt") != "a" {
		t.Fatal("src not restored")
	}
}

func TestPartialRestoreThroughOutsideSymlinkIsRefused(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need Developer Mode on Windows")
	}
	s, root := setup(t)
	snap := take(t, s, "x").Snapshot
	outside := t.TempDir()
	os.RemoveAll(filepath.Join(root, "src"))
	os.Symlink(outside, filepath.Join(root, "src"))
	// Restoring only a file below the symlink must not write outside.
	res, err := s.Restore(snap, []string{"src/deep/a.txt"})
	if err != nil {
		t.Fatal(err)
	}
	if fis, _ := os.ReadDir(outside); len(fis) != 0 {
		t.Fatalf("wrote outside the project: %v", fis)
	}
	if len(res.Problems) == 0 {
		t.Fatal("expected a reported problem")
	}
}

func TestReadOnlyFilesAndFolders(t *testing.T) {
	s, root := setup(t)
	write(t, root, "ro/file.txt", "ro")
	os.Chmod(filepath.Join(root, "ro/file.txt"), 0o444)
	os.Chmod(filepath.Join(root, "ro"), 0o555)
	take(t, s, "x")
	os.Chmod(filepath.Join(root, "ro"), 0o755)
	os.Chmod(filepath.Join(root, "ro/file.txt"), 0o644)
	write(t, root, "ro/file.txt", "changed")
	write(t, root, "ro/new.txt", "new")
	os.Chmod(filepath.Join(root, "ro/file.txt"), 0o444)
	os.Chmod(filepath.Join(root, "ro"), 0o555)
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) > 0 && os.Geteuid() != 0 {
		t.Fatalf("problems: %v", res.Problems)
	}
	if read(t, root, "ro/file.txt") != "ro" || exists(root, "ro/new.txt") {
		t.Fatal("read-only folder not restored")
	}
	if runtime.GOOS != "windows" {
		fi, _ := os.Stat(filepath.Join(root, "ro"))
		if fi.Mode().Perm() != 0o555 {
			t.Fatalf("folder mode = %v", fi.Mode().Perm())
		}
	}
	os.Chmod(filepath.Join(root, "ro"), 0o755)
}

// A restore killed halfway leaves temp files and a half-restored tree.
// Running oops again must finish the job and clean up.
func TestInterruptedRestoreCanBeRerun(t *testing.T) {
	s, root := setup(t)
	want := tree(t, root)
	take(t, s, "rm -rf src")
	os.RemoveAll(filepath.Join(root, "src"))
	os.Remove(filepath.Join(root, "README.md"))
	// Simulate a crash: one file restored, a temp file left behind.
	write(t, root, "src/main.go", "package main")
	write(t, root, "src/"+tempPrefix+"123-456", "half written")
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	got := tree(t, root)
	if strings.Contains(got, tempPrefix) {
		t.Fatalf("temp file left behind:\n%s", got)
	}
	if strings.Join(filterLines(got, "node_modules"), "\n") != strings.Join(filterLines(want, "node_modules"), "\n") {
		t.Fatalf("want:\n%s\ngot:\n%s", want, got)
	}
}

func TestCorruptObjectIsNotRestored(t *testing.T) {
	s, root := setup(t)
	snap := take(t, s, "x").Snapshot
	var h string
	for _, e := range snap.Entries {
		if e.Path == "README.md" {
			h = e.Hash
		}
	}
	op := s.objectPath(h)
	os.Chmod(op, 0o644)
	os.WriteFile(op, []byte("bit rot"), 0o644)
	write(t, root, "README.md", "edited")
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if read(t, root, "README.md") != "edited" {
		t.Fatal("wrote corrupt data over the current file")
	}
	if len(res.Problems) != 1 || !strings.Contains(res.Problems[0], "corrupt") {
		t.Fatalf("problems = %v", res.Problems)
	}
}

func TestCorruptManifestIsReportedNotUsed(t *testing.T) {
	s, root := setup(t)
	take(t, s, "a")
	write(t, root, "x.txt", "x")
	m2 := take(t, s, "b").Snapshot.Meta
	os.WriteFile(filepath.Join(s.Dir, "snaps", m2.ID+".m"), []byte("garbage"), 0o644)
	os.RemoveAll(filepath.Join(s.Dir, "index"))
	if _, err := s.Load(m2); err == nil {
		t.Fatal("corrupt manifest loaded")
	}
	// GC must refuse to delete objects while a manifest is unreadable.
	if _, err := GC(s.Home); err == nil {
		t.Fatal("GC should refuse when a manifest is unreadable")
	}
}

func TestConcurrentSnapshotsAreSerialized(t *testing.T) {
	s, root := setup(t)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		go func(i int) {
			s2, err := Open(s.Home, root)
			if err != nil {
				errs <- err
				return
			}
			unlock, err := s2.Lock()
			if err != nil {
				errs <- err
				return
			}
			defer unlock()
			write(t, root, fmt.Sprintf("f%d.txt", i), "x")
			_, err = s2.Take(SnapOptions{Kind: KindAuto, Command: fmt.Sprint(i)})
			errs <- err
		}(i)
	}
	for i := 0; i < 8; i++ {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	ms, _ := s.List()
	seen := map[int]bool{}
	for _, m := range ms {
		if seen[m.Seq] {
			t.Fatalf("duplicate seq %d", m.Seq)
		}
		seen[m.Seq] = true
	}
}

func TestCaseOnlyRename(t *testing.T) {
	s, root := setup(t)
	take(t, s, "x")
	// On case-insensitive disks (macOS, Windows) this is a rename of the
	// same file; on Linux it's a new file plus a deletion.
	os.Rename(filepath.Join(root, "README.md"), filepath.Join(root, "readme.md"))
	if _, err := s.Undo(); err != nil {
		t.Fatal(err)
	}
	fis, _ := os.ReadDir(root)
	var names []string
	for _, fi := range fis {
		if strings.EqualFold(fi.Name(), "readme.md") {
			names = append(names, fi.Name())
		}
	}
	if len(names) != 1 || names[0] != "README.md" {
		t.Fatalf("got %v", names)
	}
}

func TestManyFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("large folder")
	}
	s, root := setup(t)
	for d := 0; d < 50; d++ {
		for f := 0; f < 200; f++ {
			write(t, root, fmt.Sprintf("gen/d%02d/f%03d.txt", d, f), fmt.Sprint(d*1000+f))
		}
	}
	start := time.Now()
	r := take(t, s, "first")
	t.Logf("first snapshot of %d files: %v", r.Snapshot.Files, time.Since(start))
	time.Sleep(2100 * time.Millisecond) // get past the racy-timestamp window
	take(t, s, "warm")
	start = time.Now()
	take(t, s, "noop")
	t.Logf("unchanged snapshot: %v", time.Since(start))
	os.RemoveAll(filepath.Join(root, "gen"))
	start = time.Now()
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("restore of %d changes: %v", len(res.Changes), time.Since(start))
	if read(t, root, "gen/d49/f199.txt") != "49199" {
		t.Fatal("not restored")
	}
}

func TestLockWaitsThenTimesOutAndFreesOnClose(t *testing.T) {
	s, _ := setup(t)
	old := lockWait
	lockWait = 200 * time.Millisecond
	defer func() { lockWait = old }()
	unlock, err := s.Lock()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Lock(); err == nil {
		t.Fatal("second lock should time out while the first is held")
	}
	unlock()
	unlock2, err := s.Lock()
	if err != nil {
		t.Fatalf("lock not freed: %v", err)
	}
	unlock2()
}

func TestGCRemovesOldHalfWrittenObjects(t *testing.T) {
	s, _ := setup(t)
	tmp := filepath.Join(s.Home, "objects", "tmp")
	os.MkdirAll(tmp, 0o700)
	old, fresh := filepath.Join(tmp, "killed"), filepath.Join(tmp, "in-progress")
	os.WriteFile(old, []byte("partial"), 0o600)
	os.WriteFile(fresh, []byte("partial"), 0o600)
	two := time.Now().Add(-2 * time.Hour)
	os.Chtimes(old, two, two)
	if _, err := GC(s.Home); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Fatal("old half-written object kept")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("in-progress object deleted")
	}
}

// When the store can't be written (disk full, quota, permissions on the
// data folder), the snapshot must fail loudly, not quietly leave files out.
func TestStoreWriteFailureFailsTheSnapshot(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a non-root Unix user to make the store unwritable")
	}
	s, root := setup(t)
	write(t, root, "a.txt", "a")
	tmp := filepath.Join(s.Home, "objects", "tmp")
	os.Chmod(tmp, 0o500)
	defer os.Chmod(tmp, 0o700)
	if _, err := s.Take(SnapOptions{Command: "x"}); err == nil {
		t.Fatal("snapshot succeeded without saving a.txt")
	}
	if ms, _ := s.List(); len(ms) != 0 {
		t.Fatalf("a broken snapshot was recorded: %+v", ms)
	}
}

// A git pack bigger than the size limit is still saved (a .git restored
// without it is broken), while another big file that is gone after a
// restore is reported, not passed over in silence.
func TestBigGitPackIsSavedAndMissingFilesAreReported(t *testing.T) {
	s, root := setup(t)
	t.Setenv("OOPS_MAX_FILE_MB", "1")
	pack := ".git/objects/pack/pack-1.pack"
	write(t, root, pack, strings.Repeat("p", 2<<20))
	os.Chmod(filepath.Join(root, filepath.FromSlash(pack)), 0o444)
	write(t, root, "model.bin", strings.Repeat("m", 2<<20))
	take(t, s, "x")
	os.Chmod(filepath.Join(root, filepath.FromSlash(pack)), 0o644) // Windows can't delete read-only files
	os.RemoveAll(filepath.Join(root, ".git"))
	os.Remove(filepath.Join(root, "model.bin"))
	res, err := s.Undo()
	if err != nil {
		t.Fatal(err)
	}
	if read(t, root, pack) != strings.Repeat("p", 2<<20) {
		t.Fatal("git pack not restored")
	}
	os.Chmod(filepath.Join(root, filepath.FromSlash(pack)), 0o644)
	if len(res.Problems) != 1 || !strings.HasPrefix(res.Problems[0], "model.bin: not saved") {
		t.Fatalf("problems = %v", res.Problems)
	}
}

// Snapshots record the agent's command; a password in it must not be saved.
func TestCommandPasswordsAreNotSaved(t *testing.T) {
	s, root := setup(t)
	write(t, root, "x.txt", "1")
	take(t, s, `PGPASSWORD=Hunter22pw psql "postgres://u:UrlPw77@h/db" -c "drop table t"`)
	write(t, root, "x.txt", "2")
	take(t, s, `mysql -u root -pMyPw55 -e "drop database x"`)
	ms, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, m := range ms {
		snap, err := s.Load(m)
		if err != nil {
			t.Fatal(err)
		}
		all = append(append(all, m.Command, snap.Command), append(m.Commands, snap.Commands...)...)
	}
	joined := strings.Join(all, "\n")
	if !strings.Contains(joined, "drop table t") {
		t.Fatalf("command not recorded: %q", joined)
	}
	for _, pw := range []string{"Hunter22pw", "UrlPw77", "MyPw55"} {
		if strings.Contains(joined, pw) {
			t.Errorf("saved commands contain %s: %q", pw, joined)
		}
	}
}
