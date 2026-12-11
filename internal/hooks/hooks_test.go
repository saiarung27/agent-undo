package hooks

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/saiarung27/oops-guard/internal/store"
)

func TestParseInput(t *testing.T) {
	cases := []struct {
		agent, payload, cmd, cwd string
	}{
		{"claude", `{"session_id":"s","hook_event_name":"PreToolUse","cwd":"/p","tool_name":"Bash","tool_input":{"command":"rm -rf src","description":"x"}}`, "rm -rf src", "/p"},
		{"codex", `{"hook_event_name":"PreToolUse","cwd":"/p","tool_name":"Bash","tool_input":{"command":"ls"}}`, "ls", "/p"},
		{"cursor", `{"hook_event_name":"beforeShellExecution","command":"npm test","cwd":"","workspace_roots":["/w"]}`, "npm test", "/w"},
		{"gemini", `{"hook_event_name":"BeforeTool","cwd":"/p","tool_name":"run_shell_command","tool_input":{"command":"make","dir_path":"sub"}}`, "make", filepath.Join("/p", "sub")},
	}
	for _, c := range cases {
		in, err := ParseInput(c.agent, strings.NewReader(c.payload))
		if err != nil {
			t.Fatalf("%s: %v", c.agent, err)
		}
		if in.Command != c.cmd || in.Cwd != c.cwd || in.Agent != c.agent {
			t.Errorf("%s: got %+v", c.agent, in)
		}
	}
	if _, err := ParseInput("claude", strings.NewReader("not json")); err == nil {
		t.Error("bad JSON should be an error")
	}
}

func TestRender(t *testing.T) {
	ask := Decision{Action: "ask", Reason: "careful"}
	for _, agent := range Agents {
		var b bytes.Buffer
		if code := Render(agent, Decision{}, &b); code != 0 {
			t.Errorf("%s: exit %d", agent, code)
		}
		out := strings.TrimSpace(b.String())
		if agent == "gemini" {
			if out != "{}" {
				t.Errorf("gemini allow = %q", out)
			}
		} else if out != "" {
			t.Errorf("%s allow should print nothing (leave permissions to the agent), got %q", agent, out)
		}

		b.Reset()
		Render(agent, ask, &b)
		var m map[string]any
		if err := json.Unmarshal(b.Bytes(), &m); err != nil {
			t.Fatalf("%s: %v: %s", agent, err, b.String())
		}
		switch agent {
		case "claude", "codex":
			h := m["hookSpecificOutput"].(map[string]any)
			want := "ask"
			if agent == "codex" {
				want = "deny"
			}
			if h["permissionDecision"] != want || h["hookEventName"] != "PreToolUse" {
				t.Errorf("%s: %v", agent, h)
			}
		case "cursor":
			if m["permission"] != "deny" || !strings.Contains(m["agent_message"].(string), "careful") {
				t.Errorf("cursor: %v", m)
			}
		case "gemini":
			if m["decision"] != "deny" || !strings.Contains(m["reason"].(string), "careful") {
				t.Errorf("gemini: %v", m)
			}
		}
	}
}

func newProject(t *testing.T) (proj, home string) {
	t.Helper()
	base := t.TempDir()
	proj = filepath.Join(base, "proj")
	home = filepath.Join(base, "oopshome")
	if err := os.MkdirAll(filepath.Join(proj, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(proj, "main.go"), []byte("package main\n"), 0o644)
	return
}

func count(t *testing.T, home, proj string) int {
	s, err := store.Open(home, proj)
	if err != nil {
		t.Fatal(err)
	}
	ms, _ := s.List()
	return len(ms)
}

func TestGuardSnapshotsAndSkipsReadOnly(t *testing.T) {
	proj, home := newProject(t)
	o := Options{Home: home, Env: []string{}}
	if d := Guard(Input{Agent: "claude", Command: "git status && ls -la", Cwd: proj}, o); d.Action != "" {
		t.Fatal(d)
	}
	if n := count(t, home, proj); n != 0 {
		t.Fatalf("read-only command took %d snapshots", n)
	}
	if d := Guard(Input{Agent: "claude", Command: "rm -rf src", Cwd: proj}, o); d.Action != "" {
		t.Fatal(d)
	}
	if n := count(t, home, proj); n != 1 {
		t.Fatalf("want 1 snapshot, got %d", n)
	}
	// Disabled.
	Guard(Input{Agent: "claude", Command: "touch x", Cwd: proj}, Options{Home: home, Env: []string{"OOPS_DISABLE=1"}})
	os.WriteFile(filepath.Join(proj, "new.txt"), []byte("x"), 0o644)
	Guard(Input{Agent: "claude", Command: "touch y", Cwd: proj}, Options{Home: home, Env: []string{"OOPS_DISABLE=1"}})
	if n := count(t, home, proj); n != 1 {
		t.Fatalf("OOPS_DISABLE=1 still snapshotted (%d)", n)
	}
}

func TestGuardOutsideProject(t *testing.T) {
	proj, home := newProject(t)
	// Temp folders are deliberately ignored, so use a path outside them.
	other := "/srv/oops-test-other"
	if runtime.GOOS == "windows" {
		other = `C:\oops-test-other`
	}
	d := Guard(Input{Agent: "claude", Command: "rm -rf " + other, Cwd: proj}, Options{Home: home, Env: []string{}})
	if d.Action != "ask" || !strings.Contains(d.Reason, "can't bring back") {
		t.Fatalf("want ask, got %+v", d)
	}
	if n := count(t, home, proj); n != 1 {
		t.Fatal("snapshot should still be taken before asking")
	}
	d = Guard(Input{Agent: "claude", Command: "rm -rf " + other, Cwd: proj}, Options{Home: home, Env: []string{"OOPS_OUTSIDE=deny"}})
	if d.Action != "deny" {
		t.Fatal(d)
	}
	d = Guard(Input{Agent: "claude", Command: "rm -rf " + other, Cwd: proj}, Options{Home: home, Env: []string{"OOPS_OUTSIDE=allow"}})
	if d.Action != "" {
		t.Fatal(d)
	}
	// Inside the project: no question.
	d = Guard(Input{Agent: "claude", Command: "rm -rf ./build", Cwd: proj}, Options{Home: home, Env: []string{}})
	if d.Action != "" {
		t.Fatal(d)
	}
}

func TestGuardDatabase(t *testing.T) {
	proj, home := newProject(t)
	// Postgres with no reachable server or no pg_dump: oops can't back it
	// up, so it must ask instead of letting the drop through silently.
	env := []string{"DATABASE_URL=postgres://u:secret@127.0.0.1:1/app", "PATH=" + os.Getenv("PATH")}
	d := Guard(Input{Agent: "claude", Command: "npx prisma migrate reset --force", Cwd: proj}, Options{Home: home, Env: env})
	if d.Action != "ask" || !strings.Contains(d.Reason, "couldn't back the database up") {
		t.Fatalf("want ask, got %+v", d)
	}
	if strings.Contains(d.Reason, "secret") {
		t.Fatal("password leaked into the message")
	}
	if d := Guard(Input{Agent: "claude", Command: "npx prisma migrate reset --force", Cwd: proj}, Options{Home: home, Env: append(env, "OOPS_DB=off")}); d.Action != "" {
		t.Fatal(d)
	}

	// SQLite file in the project: dumped, then allowed.
	db := filepath.Join(proj, "dev.db")
	os.WriteFile(db, []byte("SQLite format 3\x00not really but copied as a file"), 0o644)
	d = Guard(Input{Agent: "claude", Command: "sqlite3 dev.db 'DROP TABLE users'", Cwd: proj}, Options{Home: home, Env: []string{"PATH=/nonexistent"}})
	if d.Action != "" {
		t.Fatalf("sqlite file should be backed up without a question, got %+v", d)
	}
	s, _ := store.Open(home, proj)
	if fis, _ := os.ReadDir(filepath.Join(s.Dir, "db")); len(fis) == 0 {
		t.Fatal("no database backup written")
	}
}

func TestInstallUninstallKeepsOtherSettings(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	existing := map[string]string{
		"claude": `{"model":"opus","hooks":{"PreToolUse":[{"matcher":"Edit","hooks":[{"type":"command","command":"fmt.sh"}]}]},"zeta":1}`,
		"codex":  ``,
		"cursor": `{"version":1,"hooks":{"afterFileEdit":[{"command":"./lint.sh"}]}}`,
		"gemini": `{"theme":"dark","general":{"vimMode":true}}`,
	}
	for _, a := range Agents {
		p := ConfigPath(a, home)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if existing[a] != "" {
			os.WriteFile(p, []byte(existing[a]), 0o644)
		}
		cmd := "/usr/local/bin/oops hook " + a
		path, changed, err := Install(a, home, cmd)
		if err != nil || !changed || path != p {
			t.Fatalf("%s: %v %v %s", a, err, changed, path)
		}
		if !Installed(a, home) {
			t.Fatalf("%s: not detected as installed", a)
		}
		_, changed, err = Install(a, home, cmd)
		if err != nil || changed {
			t.Fatalf("%s: second install should be a no-op (%v)", a, err)
		}
		b, _ := os.ReadFile(p)
		if strings.Count(string(b), "oops hook") != 1 {
			t.Fatalf("%s: hook written %d times:\n%s", a, strings.Count(string(b), "oops hook"), b)
		}
		var v map[string]any
		if err := json.Unmarshal(b, &v); err != nil {
			t.Fatalf("%s: invalid JSON: %v\n%s", a, err, b)
		}
		switch a {
		case "claude":
			if v["model"] != "opus" || !strings.Contains(string(b), "fmt.sh") {
				t.Fatalf("claude settings lost:\n%s", b)
			}
			if strings.Index(string(b), `"model"`) > strings.Index(string(b), `"zeta"`) {
				t.Fatal("key order changed")
			}
		case "cursor":
			if !strings.Contains(string(b), "lint.sh") || !strings.Contains(string(b), "beforeShellExecution") {
				t.Fatalf("cursor:\n%s", b)
			}
		case "gemini":
			if v["theme"] != "dark" || !strings.Contains(string(b), "BeforeTool") {
				t.Fatalf("gemini:\n%s", b)
			}
		}
		_, changed, err = Uninstall(a, home)
		if err != nil || !changed || Installed(a, home) {
			t.Fatalf("%s uninstall: %v %v", a, err, changed)
		}
		b, _ = os.ReadFile(p)
		if strings.Contains(string(b), "oops hook") {
			t.Fatalf("%s: hook left behind:\n%s", a, b)
		}
		if a == "claude" && !strings.Contains(string(b), "fmt.sh") {
			t.Fatal("uninstall removed someone else's hook")
		}
	}
}

func TestInstallRefusesBrokenJSON(t *testing.T) {
	home := t.TempDir()
	p := ConfigPath("cursor", home)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.WriteFile(p, []byte("{ this is not json"), 0o644)
	if _, _, err := Install("cursor", home, "oops hook cursor"); err == nil {
		t.Fatal("should refuse to rewrite a file it can't parse")
	}
	b, _ := os.ReadFile(p)
	if string(b) != "{ this is not json" {
		t.Fatal("broken file was modified")
	}
}

func TestHookCommandQuoting(t *testing.T) {
	c := HookCommand("claude")
	if !strings.HasSuffix(c, " hook claude") {
		t.Fatal(c)
	}
	if runtime.GOOS != "windows" && strings.Contains(c, `\`) {
		t.Fatal(c)
	}
}

// Dotfile managers make settings files symlinks; install must write
// through the link and keep the file's permissions.
func TestInstallKeepsSymlinkAndMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks need privileges on Windows")
	}
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	dotfiles := filepath.Join(home, "dotfiles", "claude-settings.json")
	os.MkdirAll(filepath.Dir(dotfiles), 0o755)
	os.WriteFile(dotfiles, []byte(`{"model":"opus"}`), 0o644)
	p := ConfigPath("claude", home)
	os.MkdirAll(filepath.Dir(p), 0o755)
	os.Symlink(dotfiles, p)
	if _, _, err := Install("claude", home, "/usr/local/bin/oops hook claude"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Lstat(p); err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatal("settings symlink was replaced by a file")
	}
	b, _ := os.ReadFile(dotfiles)
	if !strings.Contains(string(b), "oops hook claude") || !strings.Contains(string(b), "opus") {
		t.Fatalf("linked file not updated:\n%s", b)
	}
	if fi, _ := os.Stat(dotfiles); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode changed to %o", fi.Mode().Perm())
	}
}

// Someone else's hook that only mentions oops stays put; ours is found
// however the binary path is written.
func TestIsOurs(t *testing.T) {
	ours := []string{
		`{"command":"/usr/local/bin/oops hook claude"}`,
		`{"command":"oops hook gemini"}`,
		`{"matcher":"Bash","hooks":[{"type":"command","command":"\"C:/Program Files/oops/oops.exe\" hook codex"}]}`,
		`{"command":"/home/u/go/bin/oops hook cursor","timeout":120}`,
		`{"command":"/home/u/Downloads/oops-linux-amd64 hook claude"}`,
	}
	theirs := []string{
		`{"command":"/opt/oops-tools/lint hook claude"}`,
		`{"command":"oops hook claude --extra"}`,
		`{"command":"echo oops"}`,
		`{"command":"bash ~/scripts/whoops hook claude"}`,
		`{"name":"oops","command":"./my-guard.sh"}`,
	}
	for _, s := range ours {
		if !isOurs([]byte(s)) {
			t.Errorf("should be ours: %s", s)
		}
	}
	for _, s := range theirs {
		if isOurs([]byte(s)) {
			t.Errorf("should not be ours: %s", s)
		}
	}
}

// Gemini CLI allows comments in settings.json. oops won't rewrite such a
// file (the comments would be lost) and prints the entry to add by hand.
func TestInstallWithCommentsExplains(t *testing.T) {
	home := t.TempDir()
	p := ConfigPath("gemini", home)
	os.MkdirAll(filepath.Dir(p), 0o755)
	orig := "{\n  // my theme\n  \"theme\": \"dark\"\n}\n"
	os.WriteFile(p, []byte(orig), 0o644)
	_, _, err := Install("gemini", home, "/usr/local/bin/oops hook gemini")
	if err == nil || !strings.Contains(err.Error(), "BeforeTool") || !strings.Contains(err.Error(), "oops hook gemini") {
		t.Fatalf("want a by-hand snippet, got %v", err)
	}
	if b, _ := os.ReadFile(p); string(b) != orig {
		t.Fatal("file with comments was modified")
	}
}
