package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
)

// ConfigPath returns the user-level config file oops edits for agent.
func ConfigPath(agent, home string) string {
	switch agent {
	case "claude":
		if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
			return filepath.Join(d, "settings.json")
		}
		return filepath.Join(home, ".claude", "settings.json")
	case "codex":
		if d := os.Getenv("CODEX_HOME"); d != "" {
			return filepath.Join(d, "hooks.json")
		}
		return filepath.Join(home, ".codex", "hooks.json")
	case "cursor":
		return filepath.Join(home, ".cursor", "hooks.json")
	case "gemini":
		return filepath.Join(home, ".gemini", "settings.json")
	}
	return ""
}

// Detected reports whether agent seems to be installed (its config folder exists).
func Detected(agent, home string) bool {
	_, err := os.Stat(filepath.Dir(ConfigPath(agent, home)))
	return err == nil
}

// HookCommand is the command line agents run. It prefers a bare "oops"
// on Windows (where hook shells differ and quoting is fragile) when it's
// on PATH, and an absolute path elsewhere, because GUI apps such as
// Cursor often start with a smaller PATH than your terminal.
func HookCommand(agent string) string {
	exe := "oops"
	if p, err := exec.LookPath("oops"); err == nil {
		if runtime.GOOS == "windows" {
			return "oops hook " + agent
		}
		if abs, err := filepath.Abs(p); err == nil {
			exe = abs
		}
	} else if self, err := os.Executable(); err == nil {
		exe = self
	}
	exe = filepath.ToSlash(exe)
	if strings.ContainsAny(exe, " \t'\"") {
		exe = `"` + exe + `"`
	}
	return exe + " hook " + agent
}

// entry builds the hook entry for agent, in that agent's config shape.
func entry(agent, command string) (event string, value any) {
	switch agent {
	case "claude":
		return "PreToolUse", map[string]any{
			"matcher": "Bash",
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 120}},
		}
	case "codex":
		return "PreToolUse", map[string]any{
			"matcher": "^Bash$",
			"hooks":   []any{map[string]any{"type": "command", "command": command, "timeout": 120}},
		}
	case "cursor":
		return "beforeShellExecution", map[string]any{"command": command, "timeout": 120}
	case "gemini":
		return "BeforeTool", map[string]any{
			"matcher": "^run_shell_command$",
			"hooks":   []any{map[string]any{"name": "oops", "type": "command", "command": command, "timeout": 120000}},
		}
	}
	return "", nil
}

// ourCommand matches the command lines HookCommand writes: an oops
// binary (bare, absolute or quoted, .exe on Windows) then "hook <agent>".
// The file name may carry a suffix (oops.exe, oops-linux-amd64) when the
// binary was run from where it was downloaded.
var ourCommand = regexp.MustCompile(`(?:^|[/\\"])oops[^/\\"\s]*"? hook (?:claude|codex|cursor|gemini)$`)

// isOurs reports whether a hook entry was written by oops: one of its
// "command" strings is an oops hook command. Someone else's hook that
// merely mentions oops is left alone.
func isOurs(raw json.RawMessage) bool {
	if !bytes.Contains(raw, []byte("oops")) {
		return false
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	var walk func(any) bool
	walk = func(x any) bool {
		switch t := x.(type) {
		case map[string]any:
			if c, ok := t["command"].(string); ok && ourCommand.MatchString(c) {
				return true
			}
			for _, y := range t {
				if walk(y) {
					return true
				}
			}
		case []any:
			for _, y := range t {
				if walk(y) {
					return true
				}
			}
		}
		return false
	}
	return walk(v)
}

// Install adds (or refreshes) oops's hook in agent's user config. Other
// settings and hooks are kept as they are. The original file is saved
// once as <file>.oops-backup.
func Install(agent, home, command string) (path string, changed bool, err error) {
	path = ConfigPath(agent, home)
	if path == "" {
		return "", false, fmt.Errorf("unknown agent %q (choose from %s)", agent, strings.Join(Agents, ", "))
	}
	event, value := entry(agent, command)
	root, orig, err := loadConfig(path)
	if err != nil {
		snippet, _ := json.MarshalIndent(value, "    ", "  ")
		return path, false, fmt.Errorf("%w\n  To add the hook by hand, put this in the %q list under \"hooks\":\n    %s", err, event, snippet)
	}
	hooksObj := root.object("hooks")
	if agent == "cursor" && !root.has("version") {
		root.set("version", json.RawMessage("1"))
	}
	list := hooksObj.array(event)
	var kept []json.RawMessage
	for _, e := range list {
		if !isOurs(e) {
			kept = append(kept, e)
		}
	}
	vb, _ := json.Marshal(value)
	kept = append(kept, vb)
	hooksObj.setArray(event, kept)
	root.setObject("hooks", hooksObj)
	changed, err = writeConfig(path, root, orig)
	return path, changed, err
}

// Uninstall removes oops's hook entries from agent's config.
func Uninstall(agent, home string) (path string, changed bool, err error) {
	path = ConfigPath(agent, home)
	if b, err := os.ReadFile(path); err != nil || !bytes.Contains(b, []byte(" hook "+agent)) {
		return path, false, nil // nothing of ours, so nothing to parse or rewrite
	}
	root, orig, err := loadConfig(path)
	if err != nil {
		return path, false, err
	}
	if !root.has("hooks") {
		return path, false, nil
	}
	hooksObj := root.object("hooks")
	for _, ev := range hooksObj.keys {
		list := hooksObj.array(ev)
		var kept []json.RawMessage
		for _, e := range list {
			if !isOurs(e) {
				kept = append(kept, e)
			}
		}
		if len(kept) != len(list) {
			if len(kept) == 0 {
				hooksObj.del(ev)
			} else {
				hooksObj.setArray(ev, kept)
			}
		}
	}
	root.setObject("hooks", hooksObj)
	changed, err = writeConfig(path, root, orig)
	return path, changed, err
}

// Installed reports whether agent's config has an oops hook.
func Installed(agent, home string) bool {
	b, err := os.ReadFile(ConfigPath(agent, home))
	if err != nil {
		return false
	}
	o, err := parseObject(b)
	if err != nil {
		return false
	}
	h := o.object("hooks")
	for _, ev := range h.keys {
		for _, e := range h.array(ev) {
			if isOurs(e) {
				return true
			}
		}
	}
	return false
}

func loadConfig(path string) (*object, []byte, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return &object{vals: map[string]json.RawMessage{}}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return &object{vals: map[string]json.RawMessage{}}, b, nil
	}
	o, err := parseObject(b)
	if err != nil {
		return nil, nil, fmt.Errorf("%s isn't valid JSON (%w); not touching it", path, err)
	}
	return o, b, nil
}

func writeConfig(path string, root *object, orig []byte) (bool, error) {
	out, err := root.MarshalJSON()
	if err != nil {
		return false, err
	}
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, out, "", "  "); err != nil {
		return false, err
	}
	pretty.WriteByte('\n')
	if orig != nil && bytes.Equal(normalize(orig), normalize(pretty.Bytes())) {
		return false, nil
	}
	// Dotfile managers (stow, chezmoi, home-manager) often make the
	// settings file a symlink. Write through it, keeping the link and
	// the file's permissions.
	mode := os.FileMode(0o600)
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
		if fi, err := os.Stat(real); err == nil {
			mode = fi.Mode().Perm()
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return false, err
	}
	if orig != nil {
		bak := path + ".oops-backup"
		if _, err := os.Stat(bak); err != nil {
			if err := os.WriteFile(bak, orig, 0o600); err != nil {
				return false, err
			}
		}
	}
	tmp := path + ".oops-tmp"
	if err := os.WriteFile(tmp, pretty.Bytes(), mode); err != nil {
		return false, err
	}
	os.Chmod(tmp, mode) // WriteFile's mode is filtered by the umask
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return false, err
	}
	return true, nil
}

func normalize(b []byte) []byte {
	var buf bytes.Buffer
	if json.Compact(&buf, b) != nil {
		return b
	}
	return buf.Bytes()
}

// object is a JSON object that keeps its keys in their original order,
// so rewriting someone's settings.json doesn't reshuffle it.
type object struct {
	keys []string
	vals map[string]json.RawMessage
}

func parseObject(b []byte) (*object, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := t.(json.Delim); !ok || d != '{' {
		return nil, errors.New("top level is not an object")
	}
	o := &object{vals: map[string]json.RawMessage{}}
	for dec.More() {
		kt, err := dec.Token()
		if err != nil {
			return nil, err
		}
		k := kt.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := o.vals[k]; !dup {
			o.keys = append(o.keys, k)
		}
		o.vals[k] = v
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o *object) MarshalJSON() ([]byte, error) {
	var buf bytes.Buffer
	buf.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			buf.WriteByte(',')
		}
		kb, _ := json.Marshal(k)
		buf.Write(kb)
		buf.WriteByte(':')
		buf.Write(o.vals[k])
	}
	buf.WriteByte('}')
	return buf.Bytes(), nil
}

func (o *object) has(k string) bool { _, ok := o.vals[k]; return ok }

func (o *object) set(k string, v json.RawMessage) {
	if !o.has(k) {
		o.keys = append(o.keys, k)
	}
	o.vals[k] = v
}

func (o *object) del(k string) {
	delete(o.vals, k)
	for i, x := range o.keys {
		if x == k {
			o.keys = append(o.keys[:i], o.keys[i+1:]...)
			break
		}
	}
}

func (o *object) object(k string) *object {
	if v, ok := o.vals[k]; ok {
		if c, err := parseObject(v); err == nil {
			return c
		}
	}
	return &object{vals: map[string]json.RawMessage{}}
}

func (o *object) setObject(k string, c *object) {
	b, _ := c.MarshalJSON()
	o.set(k, b)
}

func (o *object) array(k string) []json.RawMessage {
	var a []json.RawMessage
	if v, ok := o.vals[k]; ok {
		_ = json.Unmarshal(v, &a) // a non-array value is replaced
	}
	return a
}

func (o *object) setArray(k string, a []json.RawMessage) {
	if a == nil {
		a = []json.RawMessage{}
	}
	b, _ := json.Marshal(a)
	o.set(k, b)
}
