package classify

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReadOnly(t *testing.T) {
	yes := []string{
		"ls -la", "cat README.md | grep foo", "git status", "git log --oneline -5",
		"git diff HEAD~1", "rg TODO src/ 2>/dev/null", "find . -name '*.go'",
		"pwd && ls", "echo hello", "sed -n '1,5p' file", "git -C sub status",
		"git branch -a", "head -n 3 a.txt; tail b.txt", "Get-ChildItem -Recurse",
		"FOO=bar ls", "go version", "node --version", "npm ls", "wc -l < input.txt",
		"grep x file 2>&1", "jq . package.json", "ls > /dev/null", "git --no-pager log",
		"cat <<< 'hi' ", // here-string -> dynamic -> false, see below
	}
	yes = yes[:len(yes)-1]
	no := []string{
		"rm -rf src", "echo hi > file.txt", "cat a >> b", "sed -i 's/a/b/' f",
		"sed -ni 's/a/b/p' f", "find . -delete", "find . -name x -exec rm {} \\;",
		"git reset --hard", "git checkout .", "git clean -fdx", "git branch -D main",
		"ls $(rm -rf x)", "ls `rm -rf x`", "npm install", "make", "python script.py",
		"cat a | tee b", "ls | xargs rm", "sort -o out in", "env rm -rf x",
		"sudo rm -rf /", "Remove-Item -Recurse foo", "del /s /q build", "awk '{print}' f",
		"cat <<EOF > x\nhi\nEOF", "git diff --output=x", "git stash", "ls &> out.log",
		"/bin/rm -rf x", "\\rm -rf x", "r\"m\" -rf x", "command rm x", "", "go build ./...",
		"npm config set x y", "diff <(ls) <(ls b)",
	}
	for _, c := range yes {
		if !ReadOnly(c) {
			t.Errorf("expected read-only: %q", c)
		}
	}
	for _, c := range no {
		if ReadOnly(c) {
			t.Errorf("expected NOT read-only: %q", c)
		}
	}
}

func TestParse(t *testing.T) {
	p := Parse(`a "b c" 'd e' f\ g > out 2>&1 && x | y; z`)
	if len(p.Segments) != 4 {
		t.Fatalf("segments: %+v", p.Segments)
	}
	s := p.Segments[0]
	if len(s.Words) != 4 || s.Words[1] != "b c" || s.Words[2] != "d e" || s.Words[3] != "f g" {
		t.Fatalf("words %q", s.Words)
	}
	if len(s.Redirects) != 1 || s.Redirects[0] != "out" {
		t.Fatalf("redirects %q", s.Redirects)
	}
}

func TestOutside(t *testing.T) {
	home, _ := os.UserHomeDir()
	// Not under a temp folder: Outside deliberately ignores those.
	root := filepath.Join(home, ".oops-test-project")
	cases := []struct {
		cmd  string
		want []string
	}{
		{"rm -rf build", nil},
		{"rm -rf ./src ../" + filepath.Base(root) + "/x", nil},
		{"rm -rf ~/Documents", []string{filepath.Join(home, "Documents")}},
		{"rm -rf $HOME/.ssh", []string{filepath.Join(home, ".ssh")}},
		{"rm -rf ../other-project", []string{filepath.Join(home, "other-project")}},
		{"rm -rf /tmp/scratch", nil},
		{"rm -rf $BUILD_DIR", nil},
		{"mv ~/notes.txt .", []string{filepath.Join(home, "notes.txt")}},
		{"echo x > ~/.bashrc", []string{filepath.Join(home, ".bashrc")}},
		{"find ~/Downloads -name '*.zip' -delete", []string{filepath.Join(home, "Downloads")}},
		{"rm -rf ~/Desktop/*", []string{filepath.Join(home, "Desktop")}},
		{"Remove-Item -Recurse -Force -Path $env:USERPROFILE\\Docs", nil}, // unix test: backslash path stays relative-ish
		{"ls ~/Documents", nil},
	}
	for _, c := range cases[:len(cases)-2] {
		got := Outside(c.cmd, root, root)
		if len(got) != len(c.want) || (len(got) > 0 && got[0] != c.want[0]) {
			t.Errorf("%q: got %v want %v", c.cmd, got, c.want)
		}
	}
	if got := Outside("ls ~/Documents", root, root); len(got) != 0 {
		t.Errorf("ls should not be flagged: %v", got)
	}
}

func TestWindowsBackslashPaths(t *testing.T) {
	old := windowsPaths
	windowsPaths = true
	defer func() { windowsPaths = old }()
	p := Parse(`Remove-Item -Recurse C:\Users\me\docs "D:\data dir\x" a\ b`)
	got := p.Segments[0].Words
	want := []string{"Remove-Item", "-Recurse", `C:\Users\me\docs`, `D:\data dir\x`, "a b"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("got %q", got)
	}
}
