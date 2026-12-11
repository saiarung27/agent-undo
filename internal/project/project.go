// Package project finds the folder a command works in and where oops
// keeps its data for it.
package project

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"runtime"
)

// Home returns the directory where oops stores snapshots and dumps.
// It lives outside every project so that deleting a project can't
// delete its snapshots. Override with OOPS_HOME.
func Home() string {
	if h := os.Getenv("OOPS_HOME"); h != "" {
		return h
	}
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LOCALAPPDATA"); d != "" {
			return filepath.Join(d, "oops")
		}
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		return filepath.Join(d, "oops")
	}
	h, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "oops")
	}
	return filepath.Join(h, ".local", "share", "oops")
}

// Root returns the project folder for dir: the nearest parent holding a
// .git entry, or dir itself. A deleted cwd is handled by walking up to the
// nearest folder that still exists.
func Root(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	// If the working directory itself was deleted, step up until we find
	// something that exists; the snapshot index is keyed by path so a
	// later lookup still matches.
	for {
		if _, err := os.Stat(abs); err == nil {
			break
		}
		p := filepath.Dir(abs)
		if p == abs {
			return "", errors.New("no existing directory")
		}
		abs = p
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		abs = r
	}
	for d := abs; ; {
		if _, err := os.Lstat(filepath.Join(d, ".git")); err == nil {
			return d, nil
		}
		p := filepath.Dir(d)
		if p == d {
			break
		}
		d = p
	}
	return abs, nil
}

// TooBroad reports whether root is a folder oops refuses to snapshot as a
// whole (the filesystem root or the user's home directory).
func TooBroad(root string) bool {
	root = filepath.Clean(root)
	if filepath.Dir(root) == root {
		return true
	}
	if h, err := os.UserHomeDir(); err == nil {
		if r, err := filepath.EvalSymlinks(h); err == nil {
			h = r
		}
		if filepath.Clean(h) == root {
			return true
		}
	}
	return false
}

// ID is a stable short id for a project root path.
func ID(root string) string {
	s := sha256.Sum256([]byte(filepath.Clean(root)))
	return filepath.Base(root) + "-" + hex.EncodeToString(s[:])[:10]
}

// Inside reports whether p is root or inside root.
func Inside(root, p string) bool {
	rel, err := filepath.Rel(root, p)
	if err != nil {
		return false
	}
	return rel == "." || (rel != ".." && !startsWithDotDot(rel))
}

func startsWithDotDot(rel string) bool {
	return len(rel) >= 3 && rel[:2] == ".." && os.IsPathSeparator(rel[2])
}
