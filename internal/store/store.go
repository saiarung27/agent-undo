// Package store keeps snapshots of a project folder.
//
// File contents go into a content-addressed object store shared by all
// projects (objects/ab/cdef...), copied with copy-on-write clones where
// the filesystem supports them. A snapshot is a manifest: a list of
// paths with their type, mode, size, mtime and content hash. Unchanged
// files are recognised by size+mtime+inode, so a snapshot of a project
// where nothing changed costs one directory walk.
//
// Objects are separate copies, never hard links, so an agent that edits
// a file in place (truncate, >>, sed -i on some systems) can't corrupt a
// snapshot.
package store

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/saiarung27/oops-guard/internal/clone"
	"github.com/saiarung27/oops-guard/internal/project"
	"github.com/saiarung27/oops-guard/internal/redact"
)

// Snapshot kinds.
const (
	KindAuto       = "auto"        // taken by an agent hook before a command
	KindManual     = "manual"      // oops snap
	KindPreRestore = "pre-restore" // state just before oops restored something
)

// Entry is one path in a manifest.
type Entry struct {
	Path  string      `json:"p"`
	Type  string      `json:"y"` // f file, d folder, l symlink, x present but not saved (see Skipped)
	Mode  fs.FileMode `json:"m"`
	Size  int64       `json:"s,omitempty"`
	MTime int64       `json:"t,omitempty"`
	Ino   uint64      `json:"i,omitempty"`
	CTime int64       `json:"c,omitempty"`
	Hash  string      `json:"h,omitempty"`
	Link  string      `json:"l,omitempty"`
}

// Meta describes a snapshot.
type Meta struct {
	ID         string    `json:"id"`
	Seq        int       `json:"seq"`
	Created    time.Time `json:"created"`
	Started    int64     `json:"started_ns"`
	Root       string    `json:"root"`
	Kind       string    `json:"kind"`
	Command    string    `json:"command,omitempty"`
	Agent      string    `json:"agent,omitempty"`
	Commands   []string  `json:"later_commands,omitempty"` // commands that ran with no file changes in between
	Files      int       `json:"files"`
	Dirs       int       `json:"dirs"`
	Bytes      int64     `json:"bytes"`
	NewObjects int       `json:"new_objects"`
	NewBytes   int64     `json:"new_bytes"`
	CoW        bool      `json:"cow"`
	Skipped    []string  `json:"skipped,omitempty"`
	DurationMS int64     `json:"duration_ms"`
}

// Snapshot is a manifest plus its metadata.
type Snapshot struct {
	Meta
	Entries []Entry `json:"-"`
}

// Limits for a single snapshot.
var (
	MaxFileSize int64 = 256 << 20 // OOPS_MAX_FILE_MB overrides
	MaxFiles          = 300000    // OOPS_MAX_FILES overrides
	Keep              = int(envInt("OOPS_KEEP", 200))
	KeepDays          = envInt("OOPS_KEEP_DAYS", 14)
)

// ErrTooBig means the folder has more files than MaxFiles.
var ErrTooBig = errors.New("folder has too many files to snapshot (set OOPS_MAX_FILES or add an .oopsignore)")

func envInt(k string, def int64) int64 {
	if v, err := strconv.ParseInt(os.Getenv(k), 10, 64); err == nil && v > 0 {
		return v
	}
	return def
}

// Store is the snapshot store of one project.
type Store struct {
	Home string // oops data folder
	Root string // project folder
	Dir  string // Home/projects/<id>

	staleTemps []string // restore temp files found by the last scan
}

type projectFile struct {
	Root    string    `json:"root"`
	Created time.Time `json:"created"`
}

// Open returns the store for root, creating it if needed.
func Open(home, root string) (*Store, error) {
	root = project.Canonical(root)
	if project.Inside(root, project.Canonical(home)) {
		// The store must never live inside the folder it protects.
		return nil, fmt.Errorf("oops data folder %s is inside %s; set OOPS_HOME somewhere else", home, root)
	}
	s := &Store{Home: home, Root: root, Dir: filepath.Join(home, "projects", project.ID(root))}
	for _, d := range []string{s.Dir, filepath.Join(s.Dir, "snaps"), filepath.Join(home, "objects", "tmp")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, err
		}
	}
	pf := filepath.Join(s.Dir, "project.json")
	if _, err := os.Stat(pf); err != nil {
		b, _ := json.MarshalIndent(projectFile{Root: root, Created: time.Now()}, "", "  ")
		if err := os.WriteFile(pf, b, 0o600); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// KnownRoots lists every project folder oops has data for.
func KnownRoots(home string) []string {
	var roots []string
	ds, _ := os.ReadDir(filepath.Join(home, "projects"))
	for _, d := range ds {
		b, err := os.ReadFile(filepath.Join(home, "projects", d.Name(), "project.json"))
		if err != nil {
			continue
		}
		var pf projectFile
		if json.Unmarshal(b, &pf) == nil && pf.Root != "" {
			roots = append(roots, pf.Root)
		}
	}
	sort.Strings(roots)
	return roots
}

func (s *Store) objectPath(hash string) string {
	return filepath.Join(s.Home, "objects", hash[:2], hash[2:])
}

// --- locking -------------------------------------------------------------

// Lock takes the project's lock so two hooks can't snapshot at once. It's
// an operating-system lock on the file, not the file's existence, so a
// crashed or killed run can't leave the project locked.
func (s *Store) Lock() (func(), error) {
	p := filepath.Join(s.Dir, "lock")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(lockWait)
	for !tryLock(f) {
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("timed out after %s waiting for another oops run on this project (lock %s)", lockWait, p)
		}
		time.Sleep(20 * time.Millisecond)
	}
	return func() { f.Close() }, nil // closing releases the lock
}

// lockWait is how long to wait for another oops run on the same project.
var lockWait = 60 * time.Second

// --- reading snapshots ---------------------------------------------------

// List returns snapshot metadata, oldest first.
func (s *Store) List() ([]Meta, error) {
	ds, err := os.ReadDir(filepath.Join(s.Dir, "snaps"))
	if err != nil {
		return nil, err
	}
	var out []Meta
	for _, d := range ds {
		if !strings.HasSuffix(d.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.Dir, "snaps", d.Name()))
		if err != nil {
			continue
		}
		var m Meta
		if json.Unmarshal(b, &m) == nil {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Seq < out[j].Seq })
	return out, nil
}

// Load reads a snapshot with its manifest. The newest snapshot is read
// from the uncompressed index copy when present.
func (s *Store) Load(m Meta) (*Snapshot, error) {
	es, err := readManifestFile(filepath.Join(s.Dir, "index", m.ID+".bin"), false)
	if err != nil {
		es, err = readManifestFile(filepath.Join(s.Dir, "snaps", m.ID+".m"), true)
	}
	if err != nil {
		return nil, fmt.Errorf("snapshot #%d: %w", m.Seq, err)
	}
	return &Snapshot{Meta: m, Entries: es}, nil
}

// BySeq finds a snapshot by its number.
func (s *Store) BySeq(seq int) (*Snapshot, error) {
	ms, err := s.List()
	if err != nil {
		return nil, err
	}
	for _, m := range ms {
		if m.Seq == seq {
			return s.Load(m)
		}
	}
	return nil, fmt.Errorf("no snapshot #%d", seq)
}

func (s *Store) latest(kinds ...string) (*Snapshot, error) {
	ms, err := s.List()
	if err != nil {
		return nil, err
	}
	for i := len(ms) - 1; i >= 0; i-- {
		if len(kinds) == 0 || contains(kinds, ms[i].Kind) {
			return s.Load(ms[i])
		}
	}
	return nil, nil
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func (s *Store) writeMeta(m Meta) error {
	b, _ := json.MarshalIndent(m, "", "  ")
	return writeAtomic(filepath.Join(s.Dir, "snaps", m.ID+".json"), func(w io.Writer) error {
		_, err := w.Write(b)
		return err
	})
}

func (s *Store) writeManifest(id string, es []Entry) error {
	if err := writeManifestFile(filepath.Join(s.Dir, "snaps", id+".m"), es, true); err != nil {
		return err
	}
	// Keep an uncompressed copy of the newest manifest for fast loading.
	idx := filepath.Join(s.Dir, "index")
	if err := os.MkdirAll(idx, 0o700); err != nil {
		return err
	}
	if err := writeManifestFile(filepath.Join(idx, id+".bin"), es, false); err != nil {
		return nil // only a speed-up
	}
	old, _ := os.ReadDir(idx)
	for _, f := range old {
		if f.Name() != id+".bin" {
			os.Remove(filepath.Join(idx, f.Name()))
		}
	}
	return nil
}

// --- scanning ------------------------------------------------------------

type scanStats struct {
	hashed     int // files read because the stat cache couldn't vouch for them
	newObjects int
	newBytes   int64
	cow        bool
	skipped    []string
}

// scan walks the project. With store=true every file's content is put in
// the object store; otherwise files are only hashed. prev provides cached
// hashes for files whose size, mtime and inode haven't changed.
func (s *Store) scan(prev []Entry, prevStart int64, store bool) ([]Entry, scanStats, error) {
	var st scanStats
	// A cached hash is trusted only for files that were last modified
	// well before the previous scan began. A file written during or just
	// before that scan may have changed again within the same mtime tick
	// (the "racy git" problem), so it is re-hashed.
	racyCutoff := prevStart - int64(2*time.Second)
	cache := make(map[string]Entry, len(prev))
	for _, e := range prev {
		if e.Type == "f" {
			cache[e.Path] = e
		}
	}
	ig := LoadIgnore(s.Root)
	var entries []Entry
	var work []int // indexes of file entries needing hashing/copying
	homeAbs, _ := filepath.Abs(s.Home)

	if !project.Inside(homeAbs, s.Root) {
		homeAbs = "" // only needed when the store is somewhere under the project
	}
	var tempMu sync.Mutex
	s.staleTemps = nil
	skip := func(rel string, isDir bool) bool {
		if isDir {
			return ig.Match(rel, true) || (homeAbs != "" && filepath.Join(s.Root, filepath.FromSlash(rel)) == homeAbs)
		}
		if isTemp(path.Base(rel)) {
			// Left by a restore that was killed halfway. Never part of a
			// snapshot; the next restore (which holds the lock) deletes it.
			tempMu.Lock()
			s.staleTemps = append(s.staleTemps, rel)
			tempMu.Unlock()
			return true
		}
		return ig.Match(rel, false)
	}
	maxFile := envInt("OOPS_MAX_FILE_MB", MaxFileSize>>20) << 20
	items, err := walkParallel(s.Root, skip, walkWorkers(), int(envInt("OOPS_MAX_FILES", int64(MaxFiles))))
	if err != nil {
		if os.IsNotExist(err) {
			return nil, st, nil
		}
		return nil, st, err
	}
	for _, it := range items {
		rel := it.rel
		if it.err != nil {
			// Unreadable: record it so a restore knows the path existed
			// and leaves it alone instead of deleting it.
			st.skipped = append(st.skipped, rel+": "+shortErr(it.err))
			entries = append(entries, Entry{Path: rel, Type: "x"})
			continue
		}
		info := it.info
		e := Entry{Path: rel, Mode: info.Mode().Perm()}
		switch {
		case info.Mode()&fs.ModeSymlink != 0:
			e.Type = "l"
			l, err := os.Readlink(filepath.Join(s.Root, filepath.FromSlash(rel)))
			if err != nil {
				continue
			}
			e.Link = l
		case info.IsDir():
			e.Type = "d"
		case info.Mode().IsRegular():
			e.Type = "f"
			e.Size = info.Size()
			e.MTime = info.ModTime().UnixNano()
			e.Ino, e.CTime = fileID(info)
			if e.Size > maxFile && !gitObject(rel, info.Mode()) {
				st.skipped = append(st.skipped, rel+": larger than OOPS_MAX_FILE_MB")
				entries = append(entries, Entry{Path: rel, Type: "x"})
				continue
			}
			if c, ok := cache[rel]; ok && c.Hash != "" && c.Size == e.Size && c.MTime == e.MTime &&
				c.Ino == e.Ino && c.CTime == e.CTime && c.MTime < racyCutoff && c.CTime < racyCutoff {
				e.Hash = c.Hash
			} else {
				work = append(work, len(entries))
			}
		default:
			// Sockets, devices, fifos: never read (a fifo would block),
			// but recorded so a restore leaves them alone.
			entries = append(entries, Entry{Path: rel, Type: "x"})
			continue
		}
		entries = append(entries, e)
	}

	// Hash/copy changed files in parallel.
	var mu sync.Mutex
	var wg sync.WaitGroup
	jobs := make(chan int)
	n := runtime.NumCPU()
	if n > 8 {
		n = 8
	}
	if n < 2 {
		n = 2
	}
	failed := map[int]bool{}
	var storeErr error
	for w := 0; w < n; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range jobs {
				e := &entries[i]
				src := filepath.Join(s.Root, filepath.FromSlash(e.Path))
				var sum string
				var cow bool
				var isNew bool
				var err error
				if store {
					sum, cow, isNew, err = s.putObject(src)
				} else {
					sum, err = clone.HashFile(src)
				}
				mu.Lock()
				if err != nil {
					if os.IsNotExist(err) {
						failed[i] = true // deleted while we were scanning
					} else if store && readable(src) {
						// The file is fine, so the store is the problem
						// (disk full, quota, I/O error). Fail the whole
						// snapshot rather than quietly leaving it out.
						if storeErr == nil {
							storeErr = err
						}
					} else {
						// Unreadable (permissions, or locked on Windows): keep
						// the path so a restore won't delete it.
						e.Type, e.Hash, e.Size, e.MTime, e.Ino, e.CTime = "x", "", 0, 0, 0, 0
						st.skipped = append(st.skipped, e.Path+": "+shortErr(err))
					}
				} else {
					e.Hash = sum
					if cow {
						st.cow = true
					}
					if isNew {
						st.newObjects++
						st.newBytes += e.Size
					}
				}
				mu.Unlock()
			}
		}()
	}
	st.hashed = len(work)
	for _, i := range work {
		jobs <- i
	}
	close(jobs)
	wg.Wait()
	if storeErr != nil {
		return nil, st, fmt.Errorf("couldn't save files to %s: %w", s.Home, storeErr)
	}
	if len(failed) > 0 {
		kept := entries[:0]
		for i, e := range entries {
			if !failed[i] {
				kept = append(kept, e)
			}
		}
		entries = kept
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Path < entries[j].Path })
	return entries, st, nil
}

// readable reports whether the file at p can be opened and read.
func readable(p string) bool {
	f, err := os.Open(p)
	if err != nil {
		return false
	}
	defer f.Close()
	_, err = f.Read(make([]byte, 1))
	return err == nil || errors.Is(err, io.EOF)
}

// tempPrefix marks files oops writes inside a project during a restore.
const tempPrefix = ".oops-tmp-"

func isTemp(name string) bool { return strings.HasPrefix(name, tempPrefix) }

var tempSeq atomic.Uint64

// uniqueName returns a temp file name that no other goroutine or process
// will pick. The clock alone isn't enough: on Windows, parallel workers
// can read the same time.Now() value.
func uniqueName(prefix string) string {
	return fmt.Sprintf("%s%d-%d-%d", prefix, os.Getpid(), time.Now().UnixNano(), tempSeq.Add(1))
}

func walkWorkers() int {
	n := runtime.NumCPU() * 4 // folder listing waits on the disk more than the CPU
	if n > 32 {
		n = 32
	}
	return n
}

func shortErr(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
}

// putObject copies src into the object store and returns its hash.
func (s *Store) putObject(src string) (sum string, cow, isNew bool, err error) {
	tmpDir := filepath.Join(s.Home, "objects", "tmp")
	tmp := filepath.Join(tmpDir, uniqueName(""))
	sum, cow, err = clone.File(src, tmp, 0o400)
	if err != nil {
		os.Remove(tmp)
		return "", false, false, err
	}
	dst := s.objectPath(sum)
	if _, err := os.Stat(dst); err == nil {
		os.Remove(tmp)
		now := time.Now()
		os.Chtimes(dst, now, now) // touch so a concurrent GC keeps it
		return sum, cow, false, nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		os.Remove(tmp)
		return "", false, false, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		os.Remove(tmp)
		if _, serr := os.Stat(dst); serr == nil {
			// Another snapshot stored the same contents meanwhile
			// (Windows won't rename over a read-only file).
			return sum, cow, false, nil
		}
		return "", false, false, err
	}
	return sum, cow, true, nil
}

// gitObject reports whether rel is one of git's read-only object files
// (packs, indexes, loose objects). Git writes these once and never
// changes them, so the size limit doesn't apply: a big pack is copied
// once and reused by every later snapshot, and without it a restored
// .git is broken.
func gitObject(rel string, mode fs.FileMode) bool {
	if mode.Perm()&0o222 != 0 {
		return false
	}
	return strings.HasPrefix(rel, ".git/objects/") || strings.Contains(rel, "/.git/objects/")
}

// --- taking snapshots ----------------------------------------------------

// SnapOptions describes why a snapshot is taken.
type SnapOptions struct {
	Kind    string
	Command string
	Agent   string
}

// Result of Snapshot.
type SnapResult struct {
	Snapshot *Snapshot
	Deduped  bool // nothing changed since the previous snapshot; it was reused
}

// Take snapshots the project. The caller must hold the lock.
func (s *Store) Take(o SnapOptions) (*SnapResult, error) {
	start := time.Now()
	startNS := start.UnixNano()
	if o.Kind == "" {
		o.Kind = KindAuto
	}
	o.Command = redact.Command(o.Command) // never save a password the agent typed
	ms, err := s.List()
	if err != nil {
		return nil, err
	}
	var prev *Snapshot
	if len(ms) > 0 {
		prev, _ = s.Load(ms[len(ms)-1])
	}
	var prevEntries []Entry
	var prevStart int64
	if prev != nil {
		prevEntries, prevStart = prev.Entries, prev.Started
	}
	entries, st, err := s.scan(prevEntries, prevStart, true)
	if err != nil {
		return nil, err
	}
	// If nothing changed since the last snapshot taken before a command,
	// record this command on it instead of storing a copy.
	if o.Kind == KindAuto && prev != nil && prev.Kind != KindPreRestore && SameContent(prev.Entries, entries) {
		if o.Command != "" {
			prev.Commands = append(prev.Commands, o.Command)
			if len(prev.Commands) > 50 {
				prev.Commands = prev.Commands[len(prev.Commands)-50:]
			}
		}
		if st.hashed > 0 {
			// Same content, fresher stat data: refresh the index so these
			// files aren't re-read on every later command.
			prev.Started = startNS
			prev.Entries = entries
			_ = writeManifestFile(filepath.Join(s.Dir, "index", prev.ID+".bin"), entries, false)
		}
		_ = s.writeMeta(prev.Meta)
		return &SnapResult{Snapshot: prev, Deduped: true}, nil
	}
	seq := 1
	if len(ms) > 0 {
		seq = ms[len(ms)-1].Seq + 1
	}
	now := time.Now().UTC()
	m := Meta{
		ID:      fmt.Sprintf("%s-%04d", now.Format("20060102T150405.000"), seq),
		Seq:     seq,
		Created: now,
		Started: startNS,
		Root:    s.Root,
		Kind:    o.Kind,
		Command: o.Command,
		Agent:   o.Agent,
		CoW:     st.cow,
		Skipped: st.skipped,
	}
	m.NewObjects, m.NewBytes = st.newObjects, st.newBytes
	for _, e := range entries {
		switch e.Type {
		case "f":
			m.Files++
			m.Bytes += e.Size
		case "d":
			m.Dirs++
		}
	}
	m.DurationMS = time.Since(start).Milliseconds()
	if err := s.writeManifest(m.ID, entries); err != nil {
		return nil, err
	}
	if err := s.writeMeta(m); err != nil {
		return nil, err
	}
	if len(ms)+1 > Keep+20 {
		_, _ = s.Prune(Keep, time.Duration(KeepDays)*24*time.Hour)
	}
	return &SnapResult{Snapshot: &Snapshot{Meta: m, Entries: entries}}, nil
}

// Current returns the project's present state as a manifest without
// storing anything (files that changed since the latest snapshot are hashed).
func (s *Store) Current() ([]Entry, error) {
	prev, _ := s.latest()
	var pe []Entry
	var ps int64
	if prev != nil {
		pe, ps = prev.Entries, prev.Started
	}
	es, _, err := s.scan(pe, ps, false)
	return es, err
}

// SameContent reports whether two manifests describe the same tree.
func SameContent(a, b []Entry) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !sameEntry(a[i], b[i]) {
			return false
		}
	}
	return true
}

// sameEntry compares what a restore would bring back, folder modes
// included: a chmod on a folder alone is still a change worth keeping.
func sameEntry(x, y Entry) bool {
	return x.Path == y.Path && x.Type == y.Type && x.Hash == y.Hash && x.Link == y.Link && x.Mode == y.Mode
}

// --- diffs ---------------------------------------------------------------

// Change is one difference between two manifests.
type Change struct {
	Path string
	Op   string // "added", "deleted", "modified"
}

// Diff lists what changed going from a to b.
func Diff(a, b []Entry) []Change {
	am := index(a)
	bm := index(b)
	var out []Change
	for _, e := range b {
		if e.Type == "d" || e.Type == "x" {
			continue
		}
		if o, ok := am[e.Path]; o.Type == "x" {
			continue
		} else if !ok || o.Type == "d" {
			out = append(out, Change{e.Path, "added"})
		} else if !sameEntry(o, e) {
			out = append(out, Change{e.Path, "modified"})
		}
	}
	for _, e := range a {
		if e.Type == "d" || e.Type == "x" {
			continue
		}
		if n, ok := bm[e.Path]; n.Type != "x" && (!ok || n.Type == "d") {
			out = append(out, Change{e.Path, "deleted"})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func index(es []Entry) map[string]Entry {
	m := make(map[string]Entry, len(es))
	for _, e := range es {
		m[e.Path] = e
	}
	return m
}

// --- restoring -----------------------------------------------------------

// RestoreResult reports what a restore changed.
type RestoreResult struct {
	Restored *Snapshot // the snapshot the project now matches
	Backup   *Snapshot // the state just before the restore (undo with oops redo)
	Changes  []Change  // relative to the state before the restore
	Problems []string
}

// Restore makes the project (or only the given paths) match snap.
// It first snapshots the current state so the restore can be undone.
// The caller must hold the lock.
func (s *Store) Restore(snap *Snapshot, paths []string) (*RestoreResult, error) {
	backup, err := s.Take(SnapOptions{Kind: KindPreRestore, Command: fmt.Sprintf("oops restore #%d", snap.Seq)})
	if err != nil {
		return nil, fmt.Errorf("could not save the current state before restoring: %w", err)
	}
	return s.restoreFrom(snap, backup.Snapshot, paths)
}

func inScope(p string, paths []string) bool {
	if len(paths) == 0 {
		return true
	}
	for _, q := range paths {
		q = strings.TrimSuffix(filepath.ToSlash(q), "/")
		if q == "" || q == "." || p == q || strings.HasPrefix(p, q+"/") {
			return true
		}
	}
	return false
}

func (s *Store) restoreFrom(snap, backup *Snapshot, paths []string) (*RestoreResult, error) {
	res := &RestoreResult{Restored: snap, Backup: backup}
	cur := index(backup.Entries)
	want := index(snap.Entries)

	var target, before []Entry
	for _, e := range snap.Entries {
		if inScope(e.Path, paths) {
			target = append(target, e)
		}
	}
	for _, e := range backup.Entries {
		if inScope(e.Path, paths) {
			before = append(before, e)
		}
	}
	res.Changes = Diff(before, target)

	if err := os.MkdirAll(s.Root, 0o755); err != nil {
		return nil, err
	}
	realRoot, err := filepath.EvalSymlinks(s.Root)
	if err != nil {
		return nil, err
	}
	abs := func(rel string) string { return filepath.Join(s.Root, filepath.FromSlash(rel)) }
	var mu sync.Mutex
	problem := func(rel string, err error) {
		mu.Lock()
		res.Problems = append(res.Problems, rel+": "+shortErr(err))
		mu.Unlock()
	}
	// safeParent makes sure writing at rel can't escape the project
	// through a symlinked folder. Results are cached per folder.
	checked := map[string]error{}
	safeParent := func(rel string) error {
		dir := filepath.Dir(abs(rel))
		mu.Lock()
		err, ok := checked[dir]
		mu.Unlock()
		if ok {
			return err
		}
		// Check the nearest folder that exists: anything we create
		// below it lands wherever it really points.
		probe := dir
		d, err := filepath.EvalSymlinks(probe)
		for err != nil && os.IsNotExist(err) && project.Inside(s.Root, filepath.Dir(probe)) && filepath.Dir(probe) != probe {
			probe = filepath.Dir(probe)
			d, err = filepath.EvalSymlinks(probe)
		}
		if err == nil && !project.Inside(realRoot, d) {
			err = fmt.Errorf("parent folder resolves outside the project (%s); not writing through it", d)
		}
		mu.Lock()
		checked[dir] = err
		mu.Unlock()
		return err
	}

	for _, t := range s.staleTemps {
		os.Remove(abs(t))
	}

	// 1. Remove what the snapshot doesn't have, deepest first, and
	// anything whose type changed. Paths the snapshot recorded as present
	// but unsaved ("x") are never touched.
	for i := len(before) - 1; i >= 0; i-- {
		e := before[i]
		w, ok := want[e.Path]
		if ok && (w.Type == e.Type || w.Type == "x") {
			continue
		}
		if e.Type == "x" {
			continue // we never saved it, so we don't delete it
		}
		p := abs(e.Path)
		err := removeWithRetry(p)
		if err != nil && !os.IsNotExist(err) {
			if e.Type == "d" && !ok {
				// The folder still holds ignored content (node_modules,
				// .venv...). Leaving it is the safe choice.
				continue
			}
			problem(e.Path, err)
		}
	}

	// 2. Create folders, then files and links. Folders are made writable
	// for the duration and get their real mode in step 3.
	var fileJobs []Entry
	for _, e := range target {
		p := abs(e.Path)
		switch e.Type {
		case "d":
			if err := safeParent(e.Path); err != nil {
				problem(e.Path, err)
				continue
			}
			if fi, err := os.Lstat(p); err == nil && !fi.IsDir() {
				_ = removeWithRetry(p)
			}
			if err := os.MkdirAll(p, 0o755); err != nil {
				problem(e.Path, err)
				continue
			}
			os.Chmod(p, e.Mode|0o700)
		case "f":
			if c, ok := cur[e.Path]; ok && c.Type == "f" && c.Hash == e.Hash {
				if c.Mode != e.Mode {
					os.Chmod(p, e.Mode)
				}
				continue
			}
			fileJobs = append(fileJobs, e)
		case "l":
			if c, ok := cur[e.Path]; ok && c.Type == "l" && c.Link == e.Link {
				continue
			}
			fileJobs = append(fileJobs, e)
		}
	}
	var wg sync.WaitGroup
	jobs := make(chan Entry)
	for w := 0; w < restoreWorkers(); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for e := range jobs {
				p := abs(e.Path)
				if err := safeParent(e.Path); err != nil {
					problem(e.Path, err)
					continue
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					problem(e.Path, err)
					continue
				}
				if e.Type == "l" {
					_ = removeWithRetry(p)
					if err := os.Symlink(e.Link, p); err != nil {
						problem(e.Path, err)
					}
					continue
				}
				if err := s.writeFile(p, e); err != nil {
					problem(e.Path, err)
				}
			}
		}()
	}
	for _, e := range fileJobs {
		jobs <- e
	}
	close(jobs)
	wg.Wait()
	// Paths the snapshot saw but couldn't save (too big, unreadable): if
	// they are gone now, say so rather than report a clean restore.
	for _, e := range target {
		if e.Type != "x" {
			continue
		}
		if _, err := os.Lstat(abs(e.Path)); os.IsNotExist(err) {
			res.Problems = append(res.Problems, e.Path+": not saved in that snapshot (too big or unreadable), so it couldn't be brought back")
		}
	}
	sort.Strings(res.Problems)
	// 3. Folder permissions last, so read-only folders don't block writes.
	for i := len(target) - 1; i >= 0; i-- {
		if e := target[i]; e.Type == "d" {
			os.Chmod(abs(e.Path), e.Mode)
		}
	}
	s.saveState(state{LastRestoredSeq: snap.Seq, BackupSeq: backup.Seq, At: time.Now()})
	return res, nil
}

// writeFile puts the object for e at p: copy to a temp file next to it,
// check the copy's hash, then rename over p in one step. A crash leaves
// either the old file or the new one, never half of one.
func (s *Store) writeFile(p string, e Entry) error {
	tmp := filepath.Join(filepath.Dir(p), uniqueName(tempPrefix))
	if err := clone.Plain(s.objectPath(e.Hash), tmp, 0o600); err != nil {
		os.Remove(tmp)
		if os.IsNotExist(err) {
			return fmt.Errorf("saved copy is missing from the oops store")
		}
		return err
	}
	sum, err := clone.HashFile(tmp)
	if err != nil || sum != e.Hash {
		os.Remove(tmp)
		if err == nil {
			err = fmt.Errorf("saved copy is corrupt (hash mismatch); left the current file alone")
		}
		return err
	}
	os.Chmod(tmp, e.Mode)
	mt := time.Unix(0, e.MTime)
	os.Chtimes(tmp, mt, mt)
	if err := renameWithRetry(tmp, p); err != nil {
		os.Remove(tmp)
		return err
	}
	return nil
}

// On Windows, antivirus scanners and editors briefly hold files open, and
// read-only files can't be replaced or deleted. Retry a few times and
// clear the read-only bit.
func restoreWorkers() int {
	n := runtime.NumCPU() * 2
	if n > 16 {
		n = 16
	}
	return n
}

func renameWithRetry(from, to string) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		if fi, serr := os.Lstat(to); serr == nil && fi.Mode().IsRegular() {
			os.Chmod(to, fi.Mode()|0o200)
		}
		if runtime.GOOS != "windows" && i >= 1 {
			break
		}
		time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
	}
	return err
}

func removeWithRetry(p string) error {
	var err error
	for i := 0; i < 5; i++ {
		if err = os.Remove(p); err == nil || os.IsNotExist(err) {
			return err
		}
		// A file in a read-only folder can't be removed on Unix; a
		// read-only file can't be removed on Windows.
		os.Chmod(filepath.Dir(p), 0o700)
		if fi, serr := os.Lstat(p); serr == nil && fi.Mode().IsRegular() {
			os.Chmod(p, fi.Mode()|0o200)
		}
		if runtime.GOOS != "windows" && i >= 1 {
			break
		}
		time.Sleep(time.Duration(50*(i+1)) * time.Millisecond)
	}
	return err
}

// --- choosing what "oops" restores ---------------------------------------

type state struct {
	LastRestoredSeq int       `json:"last_restored_seq"`
	BackupSeq       int       `json:"backup_seq"`
	At              time.Time `json:"at"`
}

func (s *Store) loadState() state {
	var st state
	b, err := os.ReadFile(filepath.Join(s.Dir, "state.json"))
	if err == nil {
		_ = json.Unmarshal(b, &st) // unreadable state just means "no previous restore"
	}
	return st
}

func (s *Store) saveState(st state) {
	b, _ := json.Marshal(st)
	// Best effort: without it, a second `oops` restores the same
	// snapshot again instead of stepping further back.
	_ = os.WriteFile(filepath.Join(s.Dir, "state.json"), b, 0o600)
}

// ErrNothing means there is no earlier state to go back to.
var ErrNothing = errors.New("nothing to undo: no snapshot differs from the current files")

// Undo restores the most recent snapshot that differs from the current
// files. Snapshots taken after the damage look the same as now and are
// skipped, so it still works if the agent kept running commands after
// breaking something. Running it again steps further back.
func (s *Store) Undo() (*RestoreResult, error) {
	ms, err := s.List()
	if err != nil {
		return nil, err
	}
	st := s.loadState()
	limit := 1 << 30
	if st.LastRestoredSeq > 0 {
		// If no new snapshot was taken since our last restore, keep
		// walking back from the snapshot we restored.
		newer := false
		for _, m := range ms {
			if m.Seq > st.BackupSeq && m.Kind != KindPreRestore {
				newer = true
			}
		}
		if !newer {
			limit = st.LastRestoredSeq
		}
	}
	backup, err := s.Take(SnapOptions{Kind: KindPreRestore, Command: "oops"})
	if err != nil {
		return nil, fmt.Errorf("could not save the current state before restoring: %w", err)
	}
	for i := len(ms) - 1; i >= 0; i-- {
		m := ms[i]
		if m.Kind == KindPreRestore || m.Seq >= limit {
			continue
		}
		snap, err := s.Load(m)
		if err != nil {
			continue
		}
		if SameContent(snap.Entries, backup.Snapshot.Entries) {
			continue
		}
		return s.restoreFrom(snap, backup.Snapshot, nil)
	}
	s.deleteSnap(backup.Snapshot.Meta) // nothing restored; the backup isn't needed
	return nil, ErrNothing
}

// Redo undoes the most recent restore by going back to the state saved
// just before it.
func (s *Store) Redo() (*RestoreResult, error) {
	st := s.loadState()
	if st.BackupSeq == 0 {
		return nil, errors.New("nothing to redo: oops hasn't restored anything here yet")
	}
	snap, err := s.BySeq(st.BackupSeq)
	if err != nil {
		return nil, err
	}
	res, err := s.Restore(snap, nil)
	if err != nil {
		return nil, err
	}
	s.saveState(state{}) // a fresh oops starts from the newest snapshot again
	return res, nil
}

// --- pruning -------------------------------------------------------------

func (s *Store) deleteSnap(m Meta) {
	os.Remove(filepath.Join(s.Dir, "snaps", m.ID+".json"))
	os.Remove(filepath.Join(s.Dir, "snaps", m.ID+".m"))
	os.Remove(filepath.Join(s.Dir, "index", m.ID+".bin"))
}

// Prune keeps the newest keep snapshots and drops older ones past maxAge,
// then deletes objects no snapshot of any project still uses.
func (s *Store) Prune(keep int, maxAge time.Duration) (removed int, err error) {
	ms, err := s.List()
	if err != nil {
		return 0, err
	}
	for i, m := range ms {
		fromEnd := len(ms) - i
		if fromEnd > keep || (maxAge > 0 && time.Since(m.Created) > maxAge && fromEnd > 1) {
			s.deleteSnap(m)
			removed++
		}
	}
	if removed > 0 {
		_, err = GC(s.Home)
	}
	return removed, err
}

// GC deletes objects that no manifest refers to. Objects touched in the
// last hour are kept, since a snapshot may be in progress.
func GC(home string) (freed int64, err error) {
	used := map[string]bool{}
	pds, _ := os.ReadDir(filepath.Join(home, "projects"))
	for _, pd := range pds {
		sd := filepath.Join(home, "projects", pd.Name(), "snaps")
		fs, _ := os.ReadDir(sd)
		for _, f := range fs {
			if !strings.HasSuffix(f.Name(), ".m") || strings.HasPrefix(f.Name(), ".") {
				continue
			}
			es, err := readManifestFile(filepath.Join(sd, f.Name()), true)
			if err != nil {
				// Never delete data we can't account for.
				return 0, fmt.Errorf("refusing to clean up: %s: %w", f.Name(), err)
			}
			for _, e := range es {
				if e.Hash != "" {
					used[e.Hash] = true
				}
			}
		}
	}
	od := filepath.Join(home, "objects")
	// Half-written objects from runs that were killed. Recent ones may
	// belong to a snapshot in progress (in any project), so keep those.
	tmps, _ := os.ReadDir(filepath.Join(od, "tmp"))
	for _, f := range tmps {
		p := filepath.Join(od, "tmp", f.Name())
		if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > time.Hour {
			if os.Remove(p) == nil {
				freed += fi.Size()
			}
		}
	}
	dirs, _ := os.ReadDir(od)
	for _, d := range dirs {
		if !d.IsDir() || len(d.Name()) != 2 {
			continue
		}
		files, _ := os.ReadDir(filepath.Join(od, d.Name()))
		for _, f := range files {
			if used[d.Name()+f.Name()] {
				continue
			}
			p := filepath.Join(od, d.Name(), f.Name())
			if fi, err := os.Stat(p); err == nil && time.Since(fi.ModTime()) > time.Hour {
				if os.Remove(p) == nil {
					freed += fi.Size()
				}
			}
		}
	}
	return freed, nil
}
