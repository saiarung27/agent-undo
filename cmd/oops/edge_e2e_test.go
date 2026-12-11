//go:build !windows

package main

// Harsh cases through the real binary: odd files, odd names, big files,
// many agents at once, and oops being killed halfway.

import (
	"crypto/rand"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

func hookAndRun(t *testing.T, e *env, cmd string) {
	t.Helper()
	if _, stderr, code := e.oops(e.proj, payload("claude", cmd, e.proj), "hook", "claude"); code != 0 {
		t.Fatalf("hook: %s", stderr)
	}
	sh := exec.Command("sh", "-c", cmd)
	sh.Dir = e.proj
	sh.Env = append(os.Environ(), quietGit...)
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", cmd, err, out)
	}
}

func mustOops(t *testing.T, e *env, args ...string) string {
	t.Helper()
	out, stderr, code := e.oops(e.proj, "", args...)
	if code != 0 {
		t.Fatalf("oops %v exit %d:\n%s\n%s", args, code, out, stderr)
	}
	return out + stderr
}

func TestOddFilesAndNames(t *testing.T) {
	e := newEnv(t)
	realRepo(t, e)
	p := func(rel string) string { return filepath.Join(e.proj, rel) }
	// A fifo would hang anything that reads it.
	if err := syscall.Mkfifo(p("pipe"), 0o644); err != nil {
		t.Fatal(err)
	}
	names := []string{"spaces in name.txt", "ünïcødé-文件.md", "emoji 🎉.txt", "-leading-dash", "new\nline.txt", "back\\slash", "quote'\"s", strings.Repeat("l", 250)}
	for _, n := range names {
		if err := os.WriteFile(p(n), []byte(n), 0o644); err != nil {
			t.Fatalf("%q: %v", n, err)
		}
	}
	deep := e.proj
	for i := 0; i < 60; i++ {
		deep = filepath.Join(deep, fmt.Sprintf("d%02d", i))
	}
	os.MkdirAll(deep, 0o755)
	os.WriteFile(filepath.Join(deep, "bottom.txt"), []byte("deep"), 0o644)
	os.Symlink("loop", p("loop"))                 // points at itself
	os.Symlink("../..", p("src/up"))              // a folder loop
	os.Symlink("does-not-exist", p("dangling"))   // broken
	os.WriteFile(p("empty.txt"), nil, 0o644)      // empty file
	os.Link(p("README.md"), p("README-hardlink")) // hard link
	before := fingerprint(t, e.proj)

	done := make(chan struct{})
	go func() {
		defer close(done)
		hookAndRun(t, e, `rm -rf ./* .[!.]* && mkdir README.md && echo x > src`)
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("hook hung (fifo read?)")
	}
	// The fifo was deleted by the command; everything else must come back.
	mustOops(t, e)
	after := fingerprint(t, e.proj)
	want := strings.Replace(before, "\npipe prw-r--r--", "", 1)
	if after != want {
		t.Fatalf("not restored exactly:\n%s", diffLines(want, after))
	}
}

func TestFifoIsLeftAloneByRestore(t *testing.T) {
	e := newEnv(t)
	syscall.Mkfifo(filepath.Join(e.proj, "pipe"), 0o644)
	hookAndRun(t, e, "rm -rf src")
	mustOops(t, e)
	if fi, err := os.Lstat(filepath.Join(e.proj, "pipe")); err != nil || fi.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("restore removed or changed the fifo: %v", err)
	}
}

func TestBigFiles(t *testing.T) {
	if testing.Short() {
		t.Skip("short")
	}
	e := newEnv(t)
	big := make([]byte, 150<<20) // 150 MB of random data: no compression or dedupe help
	rand.Read(big)
	os.WriteFile(filepath.Join(e.proj, "model.bin"), big, 0o644)
	// A sparse 1 TB file must be skipped quickly, not read.
	f, _ := os.Create(filepath.Join(e.proj, "sparse.img"))
	f.Truncate(1 << 40)
	f.Close()
	before := fingerprint(t, e.proj)
	start := time.Now()
	hookAndRun(t, e, "rm -f model.bin && echo x > README.md")
	snapTime := time.Since(start)
	out := mustOops(t, e)
	after := fingerprint(t, e.proj)
	if after != before {
		t.Fatalf("not restored:\n%s", diffLines(before, after))
	}
	t.Logf("150 MB + 1 TB sparse: snapshot+command %v; oops output: %s", snapTime, strings.TrimSpace(out))
	if snapTime > 30*time.Second {
		t.Fatalf("too slow: %v", snapTime)
	}
}

// Agents run commands in parallel (sub-agents, several sessions). Every
// hook must finish, nothing may be corrupted, and every snapshot must be
// restorable.
func TestManyAgentsAtOnce(t *testing.T) {
	e := newEnv(t)
	realRepo(t, e)
	var wg sync.WaitGroup
	errs := make(chan string, 64)
	for i := 0; i < 24; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			agent := []string{"claude", "codex", "cursor", "gemini"}[i%4]
			// Each writes its own file while others snapshot.
			os.WriteFile(filepath.Join(e.proj, fmt.Sprintf("w%02d.txt", i)), []byte(fmt.Sprint(i)), 0o644)
			out, stderr, code := e.oops(e.proj, payload(agent, fmt.Sprintf("rm -f w%02d.txt", i), e.proj), "hook", agent)
			if code != 0 || strings.Contains(stderr, "failed") {
				errs <- fmt.Sprintf("hook %d: %d %s %s", i, code, out, stderr)
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	// The hooks don't run the commands, so after the first snapshot the
	// rest usually find nothing new and are folded into it.
	list := mustOops(t, e, "list")
	if strings.Count(list, "before:") < 1 {
		t.Fatalf("list:\n%s", list)
	}
	// Every listed snapshot restores cleanly.
	for n := 1; strings.Contains(list, fmt.Sprintf("#%d ", n)); n++ {
		mustOops(t, e, "restore", fmt.Sprint(n))
	}
	out, _, _ := e.oops(e.proj, "", "status")
	if strings.Contains(strings.ToLower(out), "corrupt") {
		t.Fatalf("status: %s", out)
	}
}

// Kill oops at random points while it snapshots and while it restores.
// Afterwards the store must still work and the newest good snapshot must
// restore exactly.
func TestKilledHalfway(t *testing.T) {
	e := newEnv(t)
	realRepo(t, e)
	for i := 0; i < 400; i++ {
		os.WriteFile(filepath.Join(e.proj, fmt.Sprintf("bulk/f%03d.dat", i)), make([]byte, 64<<10), 0o644)
		if i == 0 {
			os.MkdirAll(filepath.Join(e.proj, "bulk"), 0o755)
			os.WriteFile(filepath.Join(e.proj, "bulk/f000.dat"), make([]byte, 64<<10), 0o644)
		}
	}
	good := fingerprint(t, e.proj)
	hookAndRun(t, e, "rm -f no-such-file") // a complete snapshot of the good state
	killAt := func(args []string, stdin string, after time.Duration) {
		c := exec.Command(bin, args...)
		c.Dir = e.proj
		c.Env = e.environ()
		c.Stdin = strings.NewReader(stdin)
		c.Start()
		time.Sleep(after)
		c.Process.Signal(syscall.SIGKILL)
		c.Wait()
	}
	for i, d := range []time.Duration{1, 3, 8, 15, 30} {
		// Change every file so the snapshot has real work, then kill it.
		for j := 0; j < 400; j += 7 {
			os.WriteFile(filepath.Join(e.proj, fmt.Sprintf("bulk/f%03d.dat", j)), []byte(fmt.Sprint(i, j)), 0o644)
		}
		killAt([]string{"hook", "claude"}, payload("claude", "rm -rf bulk", e.proj), d*time.Millisecond)
	}
	mustOops(t, e, "list")
	// Restore the good snapshot, killing the first attempts partway.
	list := mustOops(t, e, "list")
	n := strings.Count(list, "before:")
	if n < 1 {
		t.Fatalf("list:\n%s", list)
	}
	first := "1"
	for _, d := range []time.Duration{2, 6, 12} {
		killAt([]string{"restore", first}, "", d*time.Millisecond)
	}
	mustOops(t, e, "restore", first)
	if got := fingerprint(t, e.proj); got != good {
		t.Fatalf("after kills, restore not exact:\n%s", diffLines(good, got))
	}
	for _, f := range mustGlob(t, filepath.Join(e.proj, "**", ".oops-tmp-*")) {
		t.Errorf("left a temp file: %s", f)
	}
}

func mustGlob(t *testing.T, pattern string) []string {
	var out []string
	filepath.Walk(filepath.Dir(filepath.Dir(pattern)), func(p string, info os.FileInfo, err error) error {
		if err == nil && strings.HasPrefix(filepath.Base(p), ".oops-tmp-") {
			out = append(out, p)
		}
		return nil
	})
	return out
}

// Restoring over a folder the user has since made read-only, or over files
// that are now folders and folders that are now files.
func TestRestoreOverChangedShapes(t *testing.T) {
	e := newEnv(t)
	realRepo(t, e)
	before := fingerprint(t, e.proj)
	hookAndRun(t, e, "rm -rf src README.md && mkdir -p README.md/inner && echo f > src && chmod 0555 scripts && chmod 0 notes/todo.md")
	mustOops(t, e)
	if got := fingerprint(t, e.proj); got != before {
		t.Fatalf("not exact:\n%s", diffLines(before, got))
	}
}
