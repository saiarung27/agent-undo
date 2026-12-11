package classify

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// readOnly lists commands that never change files, whatever their
// arguments (output redirection is checked separately).
var readOnly = set(
	// POSIX and common tools
	"ls", "ll", "la", "dir", "vdir", "cat", "bat", "batcat", "head", "tail", "less", "more", "wc",
	"grep", "egrep", "fgrep", "rg", "ag", "ack", "pwd", "echo", "printf", "which", "whereis",
	"type", "whoami", "id", "groups", "date", "uname", "hostname", "printenv", "stat", "file",
	"du", "df", "tree", "diff", "cmp", "comm", "uniq", "cut", "tr", "nl", "column", "basename",
	"dirname", "realpath", "readlink", "true", "false", "test", "[", "cd", "pushd", "popd",
	"sleep", "jq", "md5sum", "sha1sum", "sha256sum", "sha512sum", "shasum", "cksum", "b2sum",
	"ps", "free", "uptime", "lsof", "man", "tldr", "help", "hexdump", "xxd", "od", "strings",
	"fd", "fdfind", "locate", "tokei", "cloc", "nproc", "arch", "sw_vers", "lsb_release",
	"exit", "clear",
	// PowerShell (names are matched lower-case)
	"get-childitem", "gci", "get-content", "gc", "get-location", "gl", "get-item", "gi",
	"select-string", "sls", "test-path", "write-output", "write-host", "get-command", "gcm",
	"resolve-path", "measure-object", "get-filehash", "get-help", "get-process", "set-location",
	"sl", "format-table", "format-list", "select-object", "where-object", "sort-object",
	"get-date", "get-itemproperty",
	// cmd.exe
	"where", "ver", "findstr", "chdir",
)

// writesInPlaceFlags lists commands that are read-only unless one of the
// given flags appears.
var conditional = map[string]func(args []string) bool{
	"find": func(a []string) bool {
		return !hasAny(a, "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls")
	},
	"sed": func(a []string) bool {
		for _, x := range a {
			if x == "--in-place" || strings.HasPrefix(x, "--in-place=") {
				return false
			}
			if strings.HasPrefix(x, "-") && !strings.HasPrefix(x, "--") && strings.ContainsRune(x, 'i') {
				return false
			}
		}
		return true
	},
	"sort": func(a []string) bool {
		for _, x := range a {
			if x == "-o" || strings.HasPrefix(x, "--output") || (strings.HasPrefix(x, "-o") && !strings.HasPrefix(x, "--")) {
				return false
			}
		}
		return true
	},
	"env": func(a []string) bool { return len(a) == 0 },
	"git": gitReadOnly,
	"go": func(a []string) bool {
		return len(a) > 0 && in(a[0], "version", "env", "list", "doc", "help")
	},
	"npm": func(a []string) bool {
		return len(a) > 0 && in(a[0], "ls", "list", "view", "info", "outdated", "-v", "--version", "help", "config") &&
			(a[0] != "config" || len(a) == 1 || in(a[1], "get", "list"))
	},
	"node":    versionOnly,
	"python":  versionOnly,
	"python3": versionOnly,
	"ruby":    versionOnly,
	"cargo":   func(a []string) bool { return len(a) > 0 && in(a[0], "--version", "-V", "tree", "metadata") },
	"docker": func(a []string) bool {
		return len(a) > 0 && in(a[0], "ps", "images", "logs", "inspect", "version", "info")
	},
	"kubectl": func(a []string) bool {
		return len(a) > 0 && in(a[0], "get", "describe", "logs", "version", "explain", "top")
	},
}

func versionOnly(a []string) bool {
	return len(a) == 1 && in(a[0], "--version", "-v", "-V", "version")
}

func gitReadOnly(a []string) bool {
	// Skip global options: -C dir, -c k=v, --no-pager, --git-dir=...
	for len(a) > 0 && strings.HasPrefix(a[0], "-") {
		if (a[0] == "-C" || a[0] == "-c") && len(a) > 1 {
			a = a[2:]
			continue
		}
		a = a[1:]
	}
	if len(a) == 0 {
		return true
	}
	sub, rest := a[0], a[1:]
	switch sub {
	case "status", "log", "diff", "show", "blame", "ls-files", "ls-tree", "rev-parse", "describe",
		"shortlog", "grep", "cat-file", "rev-list", "name-rev", "whatchanged", "show-ref", "merge-base",
		"count-objects", "check-ignore", "version", "help", "var":
		return !hasPrefix(rest, "--output")
	case "branch":
		return allIn(rest, "-a", "-r", "-v", "-vv", "--list", "-l", "--show-current", "--all", "--remotes", "--contains", "--merged", "--no-merged")
	case "tag":
		return len(rest) == 0 || allIn(rest, "-l", "--list", "-n")
	case "remote":
		return len(rest) == 0 || allIn(rest, "-v", "--verbose") || (rest[0] == "show" || rest[0] == "get-url")
	case "config":
		return hasAny(rest, "--get", "--get-all", "--list", "-l", "--get-regexp")
	case "stash":
		return len(rest) > 0 && in(rest[0], "list", "show")
	case "reflog":
		return len(rest) == 0 || in(rest[0], "show")
	case "worktree":
		return len(rest) > 0 && rest[0] == "list"
	}
	return false
}

// ReadOnly reports whether line provably changes no files. When in
// doubt it returns false.
func ReadOnly(line string) bool {
	p := Parse(line)
	if p.Dynamic || len(p.Segments) == 0 {
		return false
	}
	for _, s := range p.Segments {
		for _, r := range s.Redirects {
			if !isNullDevice(r) {
				return false
			}
		}
		name, args := s.Name()
		if name == "" {
			continue // only assignments: FOO=bar
		}
		if readOnly[name] {
			continue
		}
		if f, ok := conditional[name]; ok && f(args) {
			continue
		}
		return false
	}
	return true
}

func isNullDevice(t string) bool {
	switch strings.ToLower(t) {
	case "/dev/null", "nul", "$null", "/dev/stderr", "/dev/stdout":
		return true
	}
	return false
}

// destructive commands whose path arguments may be deleted, moved or
// overwritten.
var destructive = set(
	"rm", "rmdir", "unlink", "shred", "mv", "truncate", "srm", "trash", "trash-put",
	"remove-item", "ri", "del", "erase", "rd", "move-item", "mi", "move", "clear-content", "clc",
)

// Outside lists paths that line would delete or move and that lie
// outside root. Such paths are not covered by the project snapshot.
// Temporary folders are not reported. Paths whose value can't be known
// without running a shell ($VAR, globs that expand to anything) are
// resolved as far as possible; unknown variables make a path be skipped.
func Outside(line, cwd, root string) []string {
	p := Parse(line)
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		ap, ok := resolve(raw, cwd)
		if !ok || seen[ap] {
			return
		}
		if inside(root, ap) || isTemp(ap) {
			return
		}
		seen[ap] = true
		out = append(out, ap)
	}
	for _, s := range p.Segments {
		name, args := s.Name()
		switch {
		case destructive[name]:
			for _, a := range pathArgs(name, args) {
				add(a)
			}
		case name == "find" && hasAny(args, "-delete"):
			for _, a := range args {
				if strings.HasPrefix(a, "-") || a == "!" || a == "(" {
					break
				}
				add(a)
			}
		case name == "rsync" && hasPrefix(args, "--delete"):
			if pa := pathArgs(name, args); len(pa) > 0 {
				add(pa[len(pa)-1]) // the destination
			}
		case name == "dd":
			for _, a := range args {
				if strings.HasPrefix(a, "of=") {
					add(strings.TrimPrefix(a, "of="))
				}
			}
		}
		for _, r := range s.Redirects {
			if r != "" && !isNullDevice(r) {
				add(r) // > file truncates it
			}
		}
	}
	return out
}

// pathArgs drops option flags (and the values of PowerShell named
// parameters that aren't paths).
func pathArgs(name string, args []string) []string {
	var out []string
	endOpts := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if !endOpts && a == "--" {
			endOpts = true
			continue
		}
		if !endOpts && strings.HasPrefix(a, "-") && len(a) > 1 {
			la := strings.ToLower(a)
			if la == "-path" || la == "-literalpath" || la == "-destination" {
				if i+1 < len(args) {
					out = append(out, strings.Split(args[i+1], ",")...)
					i++
				}
			}
			continue
		}
		if !endOpts && strings.HasPrefix(a, "/") && len(a) <= 3 && (name == "rd" || name == "del" || name == "erase" || name == "rmdir") && runtime.GOOS == "windows" {
			continue // cmd switches like /s /q
		}
		out = append(out, a)
	}
	return out
}

// resolve expands ~ and home-directory variables and makes p absolute.
// It returns false when p depends on something it can't know.
func resolve(p, cwd string) (string, bool) {
	home, _ := os.UserHomeDir()
	for _, v := range []string{"$HOME", "${HOME}", "$env:USERPROFILE", "$env:HOME", "%USERPROFILE%", "%HOMEPATH%"} {
		if strings.HasPrefix(strings.ToLower(p), strings.ToLower(v)) {
			p = home + p[len(v):]
		}
	}
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, `~\`) {
		p = home + p[1:]
	}
	if strings.ContainsAny(p, "$%") {
		return "", false
	}
	// Strip glob parts: rm -rf ~/x/* affects ~/x.
	if i := strings.IndexAny(p, "*?["); i >= 0 {
		p = filepath.Dir(p[:i] + "x")
	}
	if !filepath.IsAbs(p) {
		if cwd == "" {
			return "", false
		}
		p = filepath.Join(cwd, p)
	}
	return filepath.Clean(p), true
}

func inside(root, p string) bool {
	// Resolve both the same way, so a symlink above them (macOS /home, /tmp,
	// /var) can't make one look outside the other.
	r, pp := realish(filepath.Clean(root)), realish(p)
	rel, err := filepath.Rel(r, pp)
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		// Case-insensitive file systems by default.
		rel2, err2 := filepath.Rel(strings.ToLower(r), strings.ToLower(pp))
		if err2 == nil && rel2 != ".." && !strings.HasPrefix(rel2, ".."+string(filepath.Separator)) {
			return true
		}
	}
	return rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)))
}

// realish resolves symlinks in the deepest existing parent of p; p itself may not exist.
func realish(p string) string {
	pp := p
	var tail []string
	for {
		if real, err := filepath.EvalSymlinks(pp); err == nil {
			return filepath.Join(append([]string{real}, tail...)...)
		}
		parent := filepath.Dir(pp)
		if parent == pp {
			return p
		}
		tail = append([]string{filepath.Base(pp)}, tail...)
		pp = parent
	}
}

func isTemp(p string) bool {
	for _, t := range []string{os.TempDir(), "/tmp", "/var/tmp", "/private/tmp", "/private/var/folders", "/var/folders"} {
		if t != "" && inside(t, p) && filepath.Clean(p) != filepath.Clean(t) {
			return true
		}
	}
	return false
}

func set(xs ...string) map[string]bool {
	m := make(map[string]bool, len(xs))
	for _, x := range xs {
		m[x] = true
	}
	return m
}

func in(x string, xs ...string) bool {
	for _, y := range xs {
		if x == y {
			return true
		}
	}
	return false
}

func hasAny(args []string, xs ...string) bool {
	for _, a := range args {
		if in(a, xs...) {
			return true
		}
	}
	return false
}

func hasPrefix(args []string, pre string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, pre) {
			return true
		}
	}
	return false
}

func allIn(args []string, xs ...string) bool {
	for _, a := range args {
		if !in(a, xs...) {
			return false
		}
	}
	return true
}
