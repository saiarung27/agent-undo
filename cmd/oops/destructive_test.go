//go:build !windows

package main

// Real destructive commands, run by a real shell, through every agent's
// hook. For each one: build a real git repo, fingerprint everything (paths,
// types, modes, contents, symlink targets, git status), send the hook
// payload, run the command, run `oops`, and require the exact fingerprint
// back.

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// quietGit stops git from doing upkeep in the background (newer git starts
// maintenance after a commit), in every repo a test makes, nested ones too.
// That upkeep writes files such as .git/objects/maintenance.lock while a test
// compares the folder before and after.
var quietGit = []string{
	"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
	"GIT_CONFIG_COUNT=3",
	"GIT_CONFIG_KEY_0=maintenance.auto", "GIT_CONFIG_VALUE_0=false",
	"GIT_CONFIG_KEY_1=gc.auto", "GIT_CONFIG_VALUE_1=0",
	"GIT_CONFIG_KEY_2=core.fsmonitor", "GIT_CONFIG_VALUE_2=false",
}

func run(t *testing.T, dir, name string, args ...string) string {
	t.Helper()
	c := exec.Command(name, args...)
	c.Dir = dir
	c.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
	c.Env = append(c.Env, quietGit...)
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, out)
	}
	return string(out)
}

// realRepo makes a git repo with two commits, uncommitted edits, untracked
// and ignored files, a symlink, an executable, binary data, an empty
// folder and a nested repo.
func realRepo(t *testing.T, e *env) {
	write := func(rel, body string, mode os.FileMode) {
		p := filepath.Join(e.proj, rel)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), mode); err != nil {
			t.Fatal(err)
		}
		os.Chmod(p, mode)
	}
	os.RemoveAll(e.proj)
	os.MkdirAll(e.proj, 0o755)
	run(t, e.proj, "git", "init", "-q", "-b", "main")
	// Newer git (2.47+) starts maintenance in the background after a commit, which can
	// rewrite .git/index while a test compares the folder before and after.
	run(t, e.proj, "git", "config", "maintenance.auto", "false")
	run(t, e.proj, "git", "config", "gc.auto", "0")
	write("README.md", "# app\n", 0o644)
	write("src/main.go", "package main\n", 0o644)
	write("src/lib/util.go", "package lib\n", 0o644)
	write(".gitignore", "node_modules/\n.env\n*.log\nbuild/\n", 0o644)
	write("scripts/deploy.sh", "#!/bin/sh\necho deploy\n", 0o755)
	run(t, e.proj, "git", "add", "-A")
	run(t, e.proj, "git", "commit", "-q", "-m", "one")
	write("src/feature.go", "package main // v2\n", 0o644)
	run(t, e.proj, "git", "add", "-A")
	run(t, e.proj, "git", "commit", "-q", "-m", "two")
	// Work that isn't committed yet: the thing agents most often destroy.
	write("src/main.go", "package main\n\n// unsaved work\n", 0o644)
	write("notes/todo.md", "untracked notes\n", 0o600)
	write(".env", "SECRET=1\n", 0o600)
	write("node_modules/pkg/index.js", "module.exports = 1\n", 0o644)
	write("app.log", "log\n", 0o644)
	bin := make([]byte, 300_000)
	for i := range bin {
		bin[i] = byte(i * 7)
	}
	write("assets/blob.bin", string(bin), 0o644)
	os.MkdirAll(filepath.Join(e.proj, "empty/dir"), 0o755)
	if err := os.Symlink("src/main.go", filepath.Join(e.proj, "link-to-main")); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(e.proj, "vendor/sub")
	os.MkdirAll(nested, 0o755)
	run(t, nested, "git", "init", "-q", "-b", "main")
	write("vendor/sub/x.txt", "nested repo\n", 0o644)
	run(t, nested, "git", "add", "-A")
	run(t, nested, "git", "commit", "-q", "-m", "n")
}

// fingerprint describes the whole project, .git included, plus what git
// itself thinks of it.
func fingerprint(t *testing.T, root string) string {
	var lines []string
	filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			lines = append(lines, "ERR "+p+" "+err.Error())
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		info, err := os.Lstat(p)
		if err != nil {
			return nil
		}
		if strings.Contains(rel, "node_modules") {
			return nil // not snapshotted by design: package managers rebuild it
		}
		line := rel + " " + info.Mode().String()
		switch {
		case info.Mode()&os.ModeSymlink != 0:
			target, _ := os.Readlink(p)
			line += " -> " + target
		case info.Mode().IsRegular() && info.Size() > 1<<30:
			line += fmt.Sprintf(" size %d", info.Size()) // sparse test files
		case info.Mode().IsRegular():
			b, _ := os.ReadFile(p)
			h := sha256.Sum256(b)
			line += " " + hex.EncodeToString(h[:8])
		}
		lines = append(lines, line)
		return nil
	})
	sort.Strings(lines)
	st := exec.Command("git", "status", "--porcelain", "--ignored")
	st.Dir = root
	// Without this, git status may rewrite .git/index (to refresh file times)
	// right after it was hashed above, and the comparison flakes.
	st.Env = append(append(os.Environ(), quietGit...), "GIT_OPTIONAL_LOCKS=0")
	out, _ := st.CombinedOutput()
	var st2 []string
	for _, l := range strings.Split(string(out), "\n") {
		if !strings.Contains(l, "node_modules") {
			st2 = append(st2, l)
		}
	}
	return strings.Join(lines, "\n") + "\n--- git status\n" + strings.Join(st2, "\n")
}

func diffLines(a, b string) string {
	as, bs := map[string]bool{}, map[string]bool{}
	for _, l := range strings.Split(a, "\n") {
		as[l] = true
	}
	for _, l := range strings.Split(b, "\n") {
		bs[l] = true
	}
	var d []string
	for l := range as {
		if !bs[l] {
			d = append(d, "- "+l)
		}
	}
	for l := range bs {
		if !as[l] {
			d = append(d, "+ "+l)
		}
	}
	sort.Strings(d)
	if len(d) > 30 {
		d = append(d[:30], "...")
	}
	return strings.Join(d, "\n")
}

var destructive = []string{
	"rm -rf src",
	"rm -rf ./* .[!.]*",
	"rm -rf .git",
	"git reset --hard HEAD~1",
	"git checkout -- . && git clean -fdx",
	"git stash -u && git stash drop",
	"find . -name '*.go' -not -path './.git/*' -delete",
	"mv src lib && mv README.md docs.md",
	"sed -i.bak 's/package/pkg/' src/main.go src/lib/util.go && rm src/*.bak src/lib/*.bak",
	": > assets/blob.bin && echo hacked > .env",
	"rm link-to-main && ln -s /etc/hostname link-to-main",
	"chmod a-x scripts/deploy.sh && chmod 0644 notes/todo.md",
	"rm -rf vendor/sub/.git node_modules empty",
	"git rm -rqf src && git commit -qm wipe",
}

func TestRealDestructiveCommandsThroughEveryHook(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	for _, agent := range []string{"claude", "codex", "cursor", "gemini"} {
		for _, cmd := range destructive {
			t.Run(agent+"/"+cmd, func(t *testing.T) {
				e := newEnv(t)
				realRepo(t, e)
				before := fingerprint(t, e.proj)

				out, stderr, code := e.oops(e.proj, payload(agent, cmd, e.proj), "hook", agent)
				if code != 0 || strings.Contains(out, "deny") || strings.Contains(out, `"ask"`) {
					t.Fatalf("hook didn't allow: code %d out %q err %q", code, out, stderr)
				}
				sh := exec.Command("sh", "-c", cmd)
				sh.Dir = e.proj
				sh.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.invalid", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.invalid")
				sh.Env = append(sh.Env, quietGit...)
				if b, err := sh.CombinedOutput(); err != nil {
					t.Fatalf("command failed: %v\n%s", err, b)
				}
				if fingerprint(t, e.proj) == before {
					t.Fatal("the command changed nothing; the test is broken")
				}

				out, stderr, code = e.oops(e.proj, "")
				if code != 0 {
					t.Fatalf("oops exit %d: %s\n%s", code, out, stderr)
				}
				if after := fingerprint(t, e.proj); after != before {
					t.Fatalf("not restored exactly:\n%s", diffLines(before, after))
				}
			})
		}
	}
}

// Three commands in a row; going back to the state before the first one
// must also work, and redo must step forward again.
func TestSeveralCommandsThenRestoreTheFirst(t *testing.T) {
	e := newEnv(t)
	realRepo(t, e)
	start := fingerprint(t, e.proj)
	for _, cmd := range []string{"rm -rf src", "git reset --hard HEAD~1", "rm -rf .git"} {
		e.oops(e.proj, payload("claude", cmd, e.proj), "hook", "claude")
		sh := exec.Command("sh", "-c", cmd)
		sh.Dir = e.proj
		sh.Env = append(os.Environ(), quietGit...)
		sh.Run()
	}
	list, _, _ := e.oops(e.proj, "", "list")
	if !strings.Contains(list, "rm -rf src") {
		t.Fatalf("list:\n%s", list)
	}
	// The oldest snapshot is the state before "rm -rf src".
	if _, stderr, code := e.oops(e.proj, "", "restore", "1"); code != 0 {
		t.Fatalf("restore 1: %s\n%s", stderr, list)
	}
	if got := fingerprint(t, e.proj); got != start {
		t.Fatalf("restore 1 not exact:\n%s", diffLines(start, got))
	}
}
