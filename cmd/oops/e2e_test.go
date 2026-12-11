package main

// End-to-end tests: build the real oops binary, feed it the JSON each
// agent sends to its hook, wreck the project, and run `oops`.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

var bin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "oops-e2e-bin")
	if err != nil {
		panic(err)
	}
	bin = filepath.Join(dir, "oops")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	out, err := exec.Command("go", "build", "-o", bin, ".").CombinedOutput()
	if err != nil {
		fmt.Fprintf(os.Stderr, "build failed: %v\n%s", err, out)
		os.Exit(1)
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t     *testing.T
	home  string // fake user home
	data  string // OOPS_HOME
	proj  string
	extra []string // more environment for the oops process
}

func newEnv(t *testing.T) *env {
	base := t.TempDir()
	e := &env{t: t, home: filepath.Join(base, "home"), data: filepath.Join(base, "data"), proj: filepath.Join(base, "home", "code", "app")}
	files := map[string]string{
		"README.md":       "# app\n",
		"src/main.go":     "package main\n\nfunc main() {}\n",
		"src/lib/util.go": "package lib\n",
		".env":            "API_KEY=abc\n",
		".git/HEAD":       "ref: refs/heads/main\n",
		"docs/guide.md":   "guide\n",
	}
	for rel, body := range files {
		p := filepath.Join(e.proj, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func (e *env) environ() []string {
	var out []string
	for _, kv := range os.Environ() {
		if strings.HasPrefix(kv, "OOPS_") || strings.HasPrefix(kv, "HOME=") || strings.HasPrefix(kv, "USERPROFILE=") ||
			strings.HasPrefix(kv, "CLAUDE_CONFIG_DIR=") || strings.HasPrefix(kv, "CODEX_HOME=") || strings.HasPrefix(kv, "PWD=") {
			continue
		}
		out = append(out, kv)
	}
	out = append(out, "HOME="+e.home, "USERPROFILE="+e.home, "OOPS_HOME="+e.data, "NO_COLOR=1")
	return append(out, e.extra...)
}

// oops runs the binary in dir with stdin and returns stdout, stderr.
func (e *env) oops(dir, stdin string, args ...string) (string, string, int) {
	e.t.Helper()
	cmd := exec.Command(bin, args...)
	cmd.Dir = dir
	cmd.Env = e.environ()
	cmd.Stdin = strings.NewReader(stdin)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		e.t.Fatal(err)
	}
	return out.String(), errb.String(), code
}

func (e *env) read(rel string) string {
	b, err := os.ReadFile(filepath.Join(e.proj, filepath.FromSlash(rel)))
	if err != nil {
		e.t.Fatalf("%s: %v", rel, err)
	}
	return string(b)
}

func payload(agent, cmd, cwd string) string {
	var v any
	switch agent {
	case "claude", "codex":
		v = map[string]any{"session_id": "s1", "hook_event_name": "PreToolUse", "cwd": cwd, "tool_name": "Bash", "tool_input": map[string]any{"command": cmd}}
	case "cursor":
		v = map[string]any{"hook_event_name": "beforeShellExecution", "command": cmd, "cwd": cwd, "workspace_roots": []string{cwd}}
	case "gemini":
		v = map[string]any{"hook_event_name": "BeforeTool", "cwd": cwd, "tool_name": "run_shell_command", "tool_input": map[string]any{"command": cmd}}
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func TestEveryAgentHookThenOops(t *testing.T) {
	for _, agent := range []string{"claude", "codex", "cursor", "gemini"} {
		t.Run(agent, func(t *testing.T) {
			e := newEnv(t)
			out, stderr, code := e.oops(e.proj, payload(agent, "rm -rf src docs", e.proj), "hook", agent)
			if code != 0 {
				t.Fatalf("hook exit %d: %s", code, stderr)
			}
			if agent == "gemini" && strings.TrimSpace(out) != "{}" || agent != "gemini" && out != "" {
				t.Fatalf("hook should allow silently, got %q", out)
			}
			// The agent now runs the command.
			os.RemoveAll(filepath.Join(e.proj, "src"))
			os.RemoveAll(filepath.Join(e.proj, "docs"))
			os.WriteFile(filepath.Join(e.proj, "README.md"), []byte("overwritten"), 0o644)

			out, stderr, code = e.oops(e.proj, "")
			if code != 0 {
				t.Fatalf("oops failed: %s", stderr)
			}
			if !strings.Contains(out, "Restored") || !strings.Contains(out, "rm -rf src docs") {
				t.Fatalf("unexpected output:\n%s", out)
			}
			if e.read("src/lib/util.go") != "package lib\n" || e.read("README.md") != "# app\n" || e.read("docs/guide.md") != "guide\n" {
				t.Fatal("files not restored")
			}
			// Redo puts the damage back; oops again restores again.
			e.oops(e.proj, "", "redo")
			if _, err := os.Stat(filepath.Join(e.proj, "src")); err == nil {
				t.Fatal("redo didn't put the state back")
			}
			e.oops(e.proj, "")
			if e.read("src/main.go") == "" {
				t.Fatal("second oops failed")
			}
		})
	}
}

func TestWholeProjectDeleted(t *testing.T) {
	e := newEnv(t)
	e.oops(e.proj, payload("claude", "rm -rf ~/code/app", e.proj), "hook", "claude")
	os.RemoveAll(e.proj)
	// The user's shell is still "in" the deleted folder; -C names it.
	out, stderr, code := e.oops(e.home, "", "-C", e.proj)
	if code != 0 {
		t.Fatalf("%s %s", out, stderr)
	}
	if e.read(".git/HEAD") != "ref: refs/heads/main\n" || e.read(".env") != "API_KEY=abc\n" {
		t.Fatal("project not restored")
	}
}

func TestDeletedSubfolderAsCwd(t *testing.T) {
	e := newEnv(t)
	sub := filepath.Join(e.proj, "src", "lib")
	e.oops(sub, payload("claude", "rm -rf ../../src", sub), "hook", "claude")
	os.RemoveAll(filepath.Join(e.proj, "src"))
	_, stderr, code := e.oops(e.proj, "", "-C", sub)
	if code != 0 {
		t.Fatal(stderr)
	}
	if e.read("src/lib/util.go") != "package lib\n" {
		t.Fatal("not restored")
	}
}

func TestOutsideProjectAsks(t *testing.T) {
	e := newEnv(t)
	// Temp folders are never flagged, and the test's fake home lives in
	// one, so name a path outside them.
	cmd, want := "rm -rf /srv/oops-e2e-docs", "oops-e2e-docs"
	if runtime.GOOS == "windows" {
		cmd = `Remove-Item -Recurse C:\oops-e2e-docs`
	}
	out, _, _ := e.oops(e.proj, payload("claude", cmd, e.proj), "hook", "claude")
	var v struct {
		H struct {
			Decision string `json:"permissionDecision"`
			Reason   string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if v.H.Decision != "ask" || !strings.Contains(v.H.Reason, want) {
		t.Fatalf("got %+v", v.H)
	}
}

func TestReadOnlyCommandIsFast(t *testing.T) {
	e := newEnv(t)
	e.oops(e.proj, payload("claude", "git status && cat README.md | grep app", e.proj), "hook", "claude")
	out, _, _ := e.oops(e.proj, "", "list")
	if strings.Contains(out, "git status") {
		t.Fatal("read-only command should not create a snapshot")
	}
}

func TestInstallThenRunTheInstalledCommand(t *testing.T) {
	e := newEnv(t)
	os.MkdirAll(filepath.Join(e.home, ".claude"), 0o755)
	os.WriteFile(filepath.Join(e.home, ".claude", "settings.json"), []byte(`{"theme":"dark"}`), 0o644)
	out, stderr, code := e.oops(e.home, "", "install", "claude")
	if code != 0 {
		t.Fatal(stderr)
	}
	if !strings.Contains(out, "installed") {
		t.Fatal(out)
	}
	b, _ := os.ReadFile(filepath.Join(e.home, ".claude", "settings.json"))
	var cfg struct {
		Theme string
		Hooks struct {
			PreToolUse []struct {
				Matcher string
				Hooks   []struct{ Command string }
			}
		}
	}
	if err := json.Unmarshal(b, &cfg); err != nil || cfg.Theme != "dark" || len(cfg.Hooks.PreToolUse) != 1 {
		t.Fatalf("%v\n%s", err, b)
	}
	command := cfg.Hooks.PreToolUse[0].Hooks[0].Command
	// Run the hook exactly the way Claude Code does: through a shell.
	var sh *exec.Cmd
	if runtime.GOOS == "windows" {
		sh = exec.Command("cmd", "/c", command)
	} else {
		sh = exec.Command("sh", "-c", command)
	}
	sh.Dir = e.proj
	sh.Env = e.environ()
	sh.Stdin = strings.NewReader(payload("claude", "rm -rf src", e.proj))
	if out, err := sh.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	out, _, _ = e.oops(e.proj, "", "list")
	if !strings.Contains(out, "rm -rf src") {
		t.Fatalf("hook didn't snapshot:\n%s", out)
	}
	out, _, _ = e.oops(e.home, "", "status")
	if !strings.Contains(out, "claude  hook installed") {
		t.Fatalf("status:\n%s", out)
	}
	e.oops(e.home, "", "uninstall", "claude")
	b, _ = os.ReadFile(filepath.Join(e.home, ".claude", "settings.json"))
	if strings.Contains(string(b), "hook claude") || !strings.Contains(string(b), "dark") {
		t.Fatalf("uninstall:\n%s", b)
	}
}

func TestRunWrapper(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sh")
	}
	e := newEnv(t)
	_, stderr, code := e.oops(e.proj, "", "run", "--", "sh", "-c", "rm -rf src")
	if code != 0 {
		t.Fatal(stderr)
	}
	if _, err := os.Stat(filepath.Join(e.proj, "src")); err == nil {
		t.Fatal("command didn't run")
	}
	e.oops(e.proj, "")
	if e.read("src/main.go") == "" {
		t.Fatal("not restored")
	}
}

func TestRestoreSinglePathAndDryRun(t *testing.T) {
	e := newEnv(t)
	e.oops(e.proj, "", "snap", "before edits")
	os.WriteFile(filepath.Join(e.proj, "README.md"), []byte("new readme"), 0o644)
	os.WriteFile(filepath.Join(e.proj, "src/main.go"), []byte("broken"), 0o644)
	out, _, _ := e.oops(e.proj, "", "restore", "--dry-run", "1")
	if !strings.Contains(out, "~ README.md") || !strings.Contains(out, "~ src/main.go") {
		t.Fatalf("dry run:\n%s", out)
	}
	if e.read("README.md") != "new readme" {
		t.Fatal("dry run changed files")
	}
	_, stderr, code := e.oops(filepath.Join(e.proj, "src"), "", "restore", "1", "main.go")
	if code != 0 {
		t.Fatal(stderr)
	}
	if e.read("src/main.go") != "package main\n\nfunc main() {}\n" || e.read("README.md") != "new readme" {
		t.Fatal("single-path restore touched the wrong files")
	}
	out, _, _ = e.oops(e.proj, "", "diff", "1")
	if !strings.Contains(out, "README.md") || strings.Contains(out, "main.go") {
		t.Fatalf("diff:\n%s", out)
	}
}

func TestNothingToUndo(t *testing.T) {
	e := newEnv(t)
	_, stderr, code := e.oops(e.proj, "")
	if code == 0 || !strings.Contains(stderr, "no snapshots") {
		t.Fatalf("%d %s", code, stderr)
	}
	e.oops(e.proj, "", "snap")
	out, _, code := e.oops(e.proj, "")
	if code != 0 || !strings.Contains(out, "Nothing to undo") {
		t.Fatalf("%d %s", code, out)
	}
}

func TestSQLiteDropIsBackedUpAndRestorable(t *testing.T) {
	py, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("needs python3 to create a SQLite database")
	}
	e := newEnv(t)
	db := filepath.Join(e.proj, "dev.db")
	mk := `import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.execute("create table users(name)"); c.execute("insert into users values('ada')"); c.commit()`
	if out, err := exec.Command(py, "-c", mk, db).CombinedOutput(); err != nil {
		t.Fatal(string(out))
	}
	cmd := `sqlite3 dev.db "DROP TABLE users"`
	out, stderr, _ := e.oops(e.proj, payload("claude", cmd, e.proj), "hook", "claude")
	if out != "" {
		t.Fatalf("should allow after backing up, got %s / %s", out, stderr)
	}
	drop := `import sqlite3,sys; c=sqlite3.connect(sys.argv[1]); c.execute("drop table users"); c.commit()`
	exec.Command(py, "-c", drop, db).Run()
	out, _, _ = e.oops(e.proj, "", "db", "list")
	if !strings.Contains(out, "#1") || !strings.Contains(out, "sqlite") {
		t.Fatalf("db list:\n%s", out)
	}
	_, stderr, code := e.oops(e.proj, "", "db", "restore", "1", "-y")
	if code != 0 {
		t.Fatal(stderr)
	}
	q := `import sqlite3,sys; print(sqlite3.connect(sys.argv[1]).execute("select name from users").fetchone()[0])`
	got, err := exec.Command(py, "-c", q, db).Output()
	if err != nil || strings.TrimSpace(string(got)) != "ada" {
		t.Fatalf("table not back: %v %s", err, got)
	}
}
