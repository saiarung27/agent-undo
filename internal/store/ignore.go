package store

import (
	"bufio"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// DefaultIgnore lists folders that are large and can be rebuilt by a
// package manager or build tool. They are skipped unless .oopsignore
// says otherwise with a "!name" line.
var DefaultIgnore = []string{
	"node_modules/", ".venv/", "venv/", "__pycache__/", ".pytest_cache/",
	".mypy_cache/", ".ruff_cache/", ".tox/", ".next/", ".nuxt/", ".turbo/",
	".parcel-cache/", ".gradle/", ".terraform/", ".cache/", ".svelte-kit/",
	".DS_Store",
}

// Ignore decides which paths a snapshot skips.
type Ignore struct {
	patterns []pattern
	cargo    bool // project has Cargo.toml, so target/ is a build folder
}

type pattern struct {
	glob    string
	dirOnly bool
	negate  bool
	rooted  bool // contains a slash: match against the full relative path
}

// LoadIgnore reads the defaults plus root/.oopsignore (gitignore-like:
// one glob per line, trailing "/" for folders, "!" to un-ignore a default).
func LoadIgnore(root string) *Ignore {
	ig := &Ignore{}
	for _, p := range DefaultIgnore {
		ig.add(p)
	}
	if _, err := os.Stat(filepath.Join(root, "Cargo.toml")); err == nil {
		ig.cargo = true
		ig.add("/target/")
	}
	if f, err := os.Open(filepath.Join(root, ".oopsignore")); err == nil {
		defer f.Close()
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			ig.add(sc.Text())
		}
	}
	return ig
}

func (ig *Ignore) add(line string) {
	line = strings.TrimSpace(line)
	if line == "" || strings.HasPrefix(line, "#") {
		return
	}
	p := pattern{}
	if strings.HasPrefix(line, "!") {
		p.negate = true
		line = line[1:]
	}
	if strings.HasSuffix(line, "/") {
		p.dirOnly = true
		line = strings.TrimSuffix(line, "/")
	}
	if strings.HasPrefix(line, "/") {
		p.rooted = true
		line = strings.TrimPrefix(line, "/")
	} else if strings.Contains(line, "/") {
		p.rooted = true
	}
	p.glob = line
	ig.patterns = append(ig.patterns, p)
}

// Match reports whether rel (slash-separated, relative to the root) is ignored.
func (ig *Ignore) Match(rel string, isDir bool) bool {
	base := path.Base(rel)
	ignored := false
	for _, p := range ig.patterns {
		if p.dirOnly && !isDir {
			continue
		}
		var ok bool
		if p.rooted {
			ok, _ = path.Match(p.glob, rel)
		} else {
			ok, _ = path.Match(p.glob, base)
		}
		if ok {
			ignored = !p.negate
		}
	}
	return ignored
}
