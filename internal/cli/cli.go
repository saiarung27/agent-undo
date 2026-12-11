// Package cli implements the oops command.
package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/saiarung27/oops-guard/internal/dbguard"
	"github.com/saiarung27/oops-guard/internal/hooks"
	"github.com/saiarung27/oops-guard/internal/project"
	"github.com/saiarung27/oops-guard/internal/store"
)

// Version is set at build time by the release build. `go install ...@v0.1.0`
// doesn't set it, so it falls back to the module version Go recorded.
var Version = "dev"

func init() {
	if Version != "dev" {
		return
	}
	if bi, ok := debug.ReadBuildInfo(); ok && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
		Version = strings.TrimPrefix(bi.Main.Version, "v")
	}
}

const usage = `oopsguard: undo for AI coding agents.

Before your agent runs a shell command, oops snapshots the project (and
backs up databases the command could wipe). If something goes wrong:

  oops                     put files back the way they were before the damage
  oops redo                undo the last oops

Snapshots:
  oops list                show snapshots and the commands that ran
  oops diff [N]            what changed since snapshot N (default: newest)
  oops restore N [PATH..]  restore snapshot N, or only some paths from it
  oops snap [NOTE]         take a snapshot now

Databases:
  oops db list             show database backups
  oops db restore N        load backup N back into its database

Setup:
  oops install [AGENT..]   add the hook to claude, codex, cursor, gemini (default: all found)
  oops uninstall [AGENT..] remove it
  oops run -- CMD...       snapshot, then run CMD (for agents without hooks)
  oops status              where data lives, what's installed, disk use
  oops prune               delete old snapshots (keeps the newest 200 / 14 days)

Options: -C DIR to act on another project folder.
Docs: https://github.com/saiarung27/oops-guard
`

// Main runs the CLI and returns the process exit code.
func Main(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &ctx{out: stdout, err: stderr, in: stdin, color: useColor(stdout)}
	// Global -C flag.
	for len(args) >= 2 && args[0] == "-C" {
		c.dir = args[1]
		args = args[2:]
	}
	if len(args) == 0 {
		return c.run(c.undo)
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "undo":
		return c.run(c.undo)
	case "redo":
		return c.run(c.redo)
	case "list", "ls", "log":
		return c.run(func() error { return c.list(rest) })
	case "diff", "show":
		return c.run(func() error { return c.diff(rest) })
	case "restore":
		return c.run(func() error { return c.restore(rest) })
	case "snap", "snapshot", "save":
		return c.run(func() error { return c.snap(rest) })
	case "db":
		return c.run(func() error { return c.db(rest) })
	case "install":
		return c.run(func() error { return c.install(rest) })
	case "uninstall":
		return c.run(func() error { return c.uninstall(rest) })
	case "status":
		return c.run(c.status)
	case "prune":
		return c.run(func() error { return c.prune(rest) })
	case "hook":
		return c.hook(rest)
	case "run":
		return c.runCmd(rest)
	case "version", "--version", "-v":
		fmt.Fprintln(stdout, "oopsguard", Version)
		return 0
	case "help", "--help", "-h":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "oops: unknown command %q\n\n%s", cmd, usage)
	return 2
}

type ctx struct {
	out, err io.Writer
	in       io.Reader
	dir      string
	color    bool
}

func (c *ctx) run(f func() error) int {
	if err := f(); err != nil {
		fmt.Fprintln(c.err, c.red("oops: ")+err.Error())
		return 1
	}
	return 0
}

// --- project lookup ------------------------------------------------------

// openStore finds the project for the current folder. If the folder was
// deleted (rm -rf of the whole project), it still matches the project oops
// knows about, so "oops" works from a shell sitting in a deleted folder.
func (c *ctx) openStore() (*store.Store, error) {
	home := project.Home()
	dir := c.dir
	if dir == "" {
		dir = os.Getenv("PWD") // keeps the path even if the folder was deleted
		if wd, err := os.Getwd(); err == nil && (dir == "" || !sameDir(dir, wd)) {
			dir = wd
		}
		if dir == "" {
			return nil, errors.New("can't tell which folder you're in; use -C DIR")
		}
	}
	abs := project.Canonical(dir)
	// Longest known project that contains this folder.
	best := ""
	for _, r := range store.KnownRoots(home) {
		if project.Inside(r, abs) && len(r) > len(best) {
			best = r
		}
	}
	root := best
	if root == "" {
		r, err := project.Root(abs)
		if err != nil {
			return nil, err
		}
		root = r
	}
	if r, err := project.Root(abs); err == nil && best != "" && len(r) > len(best) {
		root = r // a nested repo inside a known project
	}
	s, err := store.Open(home, root)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func sameDir(a, b string) bool {
	fa, err1 := os.Stat(a)
	fb, err2 := os.Stat(b)
	if err1 != nil {
		return true // a is a deleted folder: keep it
	}
	return err2 == nil && os.SameFile(fa, fb)
}

func (c *ctx) noSnapshots(s *store.Store) error {
	msg := fmt.Sprintf("no snapshots for %s yet.", s.Root)
	home := project.Home()
	var hints []string
	for _, r := range store.KnownRoots(home) {
		if project.Inside(s.Root, r) && r != s.Root {
			hints = append(hints, r)
		}
	}
	if len(hints) > 0 {
		msg += "\nProjects inside this folder that do have snapshots:\n  " + strings.Join(hints, "\n  ") + "\nUse: oops -C <folder>"
	} else if !anyInstalled() {
		msg += "\nRun `oops install` so your agent snapshots before each command."
	}
	return errors.New(msg)
}

func anyInstalled() bool {
	h, _ := os.UserHomeDir()
	for _, a := range hooks.Agents {
		if hooks.Installed(a, h) {
			return true
		}
	}
	return false
}

// --- undo / redo / restore -----------------------------------------------

func (c *ctx) undo() error {
	s, err := c.openStore()
	if err != nil {
		return err
	}
	ms, _ := s.List()
	if len(ms) == 0 {
		return c.noSnapshots(s)
	}
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	res, err := s.Undo()
	if errors.Is(err, store.ErrNothing) {
		fmt.Fprintln(c.out, "Nothing to undo: your files already match every snapshot oops has.")
		return nil
	}
	if err != nil {
		return err
	}
	c.report(res, "oops redo")
	return nil
}

func (c *ctx) redo() error {
	s, err := c.openStore()
	if err != nil {
		return err
	}
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	res, err := s.Redo()
	if err != nil {
		return err
	}
	c.report(res, "oops")
	return nil
}

func (c *ctx) restore(args []string) error {
	fs := flag.NewFlagSet("restore", flag.ContinueOnError)
	fs.SetOutput(c.err)
	dry := fs.Bool("dry-run", false, "show what would change")
	if err := fs.Parse(flagsFirst(args, "url")); err != nil {
		return err
	}
	if fs.NArg() < 1 {
		return errors.New("usage: oops restore N [PATH...]   (see `oops list` for numbers)")
	}
	n, err := strconv.Atoi(strings.TrimPrefix(fs.Arg(0), "#"))
	if err != nil {
		return fmt.Errorf("%q is not a snapshot number", fs.Arg(0))
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	snap, err := s.BySeq(n)
	if err != nil {
		return err
	}
	paths := fs.Args()[1:]
	for i, p := range paths {
		paths[i] = c.relPath(s, p)
	}
	if *dry {
		cur, err := s.Current()
		if err != nil {
			return err
		}
		ch := store.Diff(filter(cur, paths), filter(snap.Entries, paths))
		c.printChanges(ch, 1000)
		if len(ch) == 0 {
			fmt.Fprintln(c.out, "No changes.")
		}
		return nil
	}
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	res, err := s.Restore(snap, paths)
	if err != nil {
		return err
	}
	c.report(res, "oops redo")
	return nil
}

// relPath turns a path typed by the user into a project-relative one.
func (c *ctx) relPath(s *store.Store, p string) string {
	if !filepath.IsAbs(p) {
		wd, err := os.Getwd()
		if err != nil {
			wd = s.Root
		}
		p = filepath.Join(wd, p)
	}
	p = project.Canonical(p)
	if rel, err := filepath.Rel(s.Root, p); err == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}

func filter(es []store.Entry, paths []string) []store.Entry {
	if len(paths) == 0 {
		return es
	}
	var out []store.Entry
	for _, e := range es {
		for _, p := range paths {
			p = strings.TrimSuffix(p, "/")
			if p == "." || e.Path == p || strings.HasPrefix(e.Path, p+"/") {
				out = append(out, e)
				break
			}
		}
	}
	return out
}

func (c *ctx) report(res *store.RestoreResult, undoCmd string) {
	snap := res.Restored
	var added, modified, deleted int
	for _, ch := range res.Changes {
		switch ch.Op {
		case "added":
			added++ // present in the snapshot, missing now: brought back
		case "modified":
			modified++
		case "deleted":
			deleted++
		}
	}
	what := "the state before: " + c.bold(describe(snap.Meta))
	if snap.Kind == store.KindPreRestore {
		what = "the state before your last oops"
	}
	fmt.Fprintf(c.out, "%s Restored %s, %s (snapshot #%d).\n", c.green("✔"), what, ago(snap.Created), snap.Seq)
	fmt.Fprintf(c.out, "  %d brought back, %d reverted, %d removed (newer than the snapshot)\n", added, modified, deleted)
	c.printChanges(res.Changes, 8)
	if len(res.Problems) > 0 {
		fmt.Fprintf(c.out, "%s %d path(s) couldn't be restored:\n", c.yellow("!"), len(res.Problems))
		for i, p := range res.Problems {
			if i == 10 {
				fmt.Fprintf(c.out, "    ... and %d more\n", len(res.Problems)-10)
				break
			}
			fmt.Fprintln(c.out, "    "+p)
		}
	}
	fmt.Fprintf(c.out, "Changed your mind? %s\n", c.bold(undoCmd))
}

func describe(m store.Meta) string {
	switch {
	case m.Command != "":
		cmd := m.Command
		if len(cmd) > 70 {
			cmd = cmd[:67] + "..."
		}
		cmd = strings.ReplaceAll(cmd, "\n", " ")
		if m.Agent != "" && m.Agent != "manual" {
			return cmd + " (" + m.Agent + ")"
		}
		return cmd
	case m.Kind == store.KindManual:
		return "manual snapshot"
	}
	return m.Kind
}

func (c *ctx) printChanges(ch []store.Change, max int) {
	for i, x := range ch {
		if i == max {
			fmt.Fprintf(c.out, "    ... and %d more (oops diff shows all)\n", len(ch)-max)
			break
		}
		sym := map[string]string{"added": c.green("+"), "deleted": c.red("-"), "modified": c.yellow("~")}[x.Op]
		fmt.Fprintf(c.out, "    %s %s\n", sym, x.Path)
	}
}

// --- list / diff / snap ----------------------------------------------------

func (c *ctx) list(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(c.err)
	n := fs.Int("n", 20, "how many to show")
	all := fs.Bool("a", false, "include snapshots oops took before its own restores")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	ms, err := s.List()
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		return c.noSnapshots(s)
	}
	fmt.Fprintf(c.out, "Snapshots of %s (newest first):\n", s.Root)
	shown := 0
	for i := len(ms) - 1; i >= 0 && shown < *n; i-- {
		m := ms[i]
		if m.Kind == store.KindPreRestore && !*all {
			continue
		}
		shown++
		fmt.Fprintf(c.out, "  %s  %-12s before: %s\n", c.bold(fmt.Sprintf("#%-4d", m.Seq)), ago(m.Created), describe(m))
		for j, later := range m.Commands {
			if j == 3 {
				fmt.Fprintf(c.out, "  %s  %-12s ... %d more commands that changed nothing\n", "     ", "", len(m.Commands)-3)
				break
			}
			fmt.Fprintf(c.out, "  %s  %-12s then: %s\n", "     ", "", describe(store.Meta{Command: later}))
		}
	}
	fmt.Fprintln(c.out, "Restore one with: oops restore N   (or just `oops` for the latest change)")
	return nil
}

func (c *ctx) diff(args []string) error {
	s, err := c.openStore()
	if err != nil {
		return err
	}
	ms, err := s.List()
	if err != nil {
		return err
	}
	if len(ms) == 0 {
		return c.noSnapshots(s)
	}
	var snap *store.Snapshot
	if len(args) > 0 {
		n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
		if err != nil {
			return fmt.Errorf("%q is not a snapshot number", args[0])
		}
		snap, err = s.BySeq(n)
		if err != nil {
			return err
		}
	} else {
		for i := len(ms) - 1; i >= 0; i-- {
			if ms[i].Kind != store.KindPreRestore {
				snap, err = s.Load(ms[i])
				if err != nil {
					return err
				}
				break
			}
		}
	}
	cur, err := s.Current()
	if err != nil {
		return err
	}
	ch := store.Diff(snap.Entries, cur)
	fmt.Fprintf(c.out, "Changes since snapshot #%d (%s, before: %s):\n", snap.Seq, ago(snap.Created), describe(snap.Meta))
	if len(ch) == 0 {
		fmt.Fprintln(c.out, "  none")
		return nil
	}
	c.printChanges(ch, 1<<30)
	return nil
}

func (c *ctx) snap(args []string) error {
	s, err := c.openStore()
	if err != nil {
		return err
	}
	if project.TooBroad(s.Root) {
		return fmt.Errorf("%s is your home folder or the disk root; run oops inside a project", s.Root)
	}
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	r, err := s.Take(store.SnapOptions{Kind: store.KindManual, Command: strings.Join(args, " "), Agent: "manual"})
	if err != nil {
		return err
	}
	m := r.Snapshot.Meta
	fmt.Fprintf(c.out, "%s Snapshot #%d of %s: %d files, %s, %s new, in %dms%s\n", c.green("✔"), m.Seq, s.Root, m.Files,
		human(m.Bytes), human(m.NewBytes), m.DurationMS, cowNote(m.CoW))
	if len(m.Skipped) > 0 {
		fmt.Fprintf(c.out, "%s %d path(s) skipped (unreadable or too big); they're left alone on restore.\n", c.yellow("!"), len(m.Skipped))
	}
	return nil
}

func cowNote(cow bool) string {
	if cow {
		return " (copy-on-write)"
	}
	return ""
}

// --- hooks -------------------------------------------------------------------

func (c *ctx) hook(args []string) int {
	if len(args) != 1 || !contains(hooks.Agents, args[0]) {
		fmt.Fprintf(c.err, "usage: oops hook {%s}\n", strings.Join(hooks.Agents, "|"))
		return 2
	}
	agent := args[0]
	in, err := hooks.ParseInput(agent, c.in)
	if err != nil {
		// Never break the agent because of oops: allow, but say why.
		fmt.Fprintln(c.err, "oops:", err)
		return hooks.Render(agent, hooks.Decision{}, c.out)
	}
	d := hooks.Guard(in, hooks.Options{})
	for _, n := range d.Notes {
		fmt.Fprintln(c.err, n)
	}
	return hooks.Render(agent, d, c.out)
}

func (c *ctx) runCmd(args []string) int {
	if len(args) > 0 && args[0] == "--" {
		args = args[1:]
	}
	if len(args) == 0 {
		fmt.Fprintln(c.err, "usage: oops run -- COMMAND [ARGS...]")
		return 2
	}
	line := strings.Join(quoteAll(args), " ")
	if len(args) == 1 {
		line = args[0] // a whole shell line passed as one argument
	}
	wd, _ := os.Getwd()
	if c.dir != "" {
		wd = c.dir
	}
	d := hooks.Guard(hooks.Input{Agent: "run", Command: line, Cwd: wd}, hooks.Options{})
	for _, n := range d.Notes {
		fmt.Fprintln(c.err, n)
	}
	if d.Action != "" {
		fmt.Fprintln(c.err, c.yellow("oops: ")+d.Reason)
		if !c.confirm("Run it anyway? [y/N] ") {
			return 1
		}
	}
	var cmd *exec.Cmd
	if len(args) == 1 {
		cmd = shellCommand(args[0])
	} else {
		cmd = exec.Command(args[0], args[1:]...)
	}
	cmd.Dir = wd
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, c.out, c.err
	if err := cmd.Run(); err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(c.err, "oops:", err)
		return 127
	}
	return 0
}

func (c *ctx) confirm(prompt string) bool {
	fmt.Fprint(c.err, prompt)
	var ans string
	_, _ = fmt.Fscanln(c.in, &ans)
	return strings.EqualFold(strings.TrimSpace(ans), "y") || strings.EqualFold(strings.TrimSpace(ans), "yes")
}

func quoteAll(args []string) []string {
	out := make([]string, len(args))
	for i, a := range args {
		if a == "" || strings.ContainsAny(a, " \t\"'$`\\|&;<>()*?[]{}~") {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		out[i] = a
	}
	return out
}

func (c *ctx) install(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	agents := args
	if len(agents) == 0 || (len(agents) == 1 && agents[0] == "all") {
		agents = nil
		for _, a := range hooks.Agents {
			if hooks.Detected(a, home) {
				agents = append(agents, a)
			}
		}
		if len(agents) == 0 {
			return fmt.Errorf("didn't find Claude Code, Codex, Cursor or Gemini CLI settings in %s. Name one: oops install claude", home)
		}
	}
	for _, a := range agents {
		if !contains(hooks.Agents, a) {
			return fmt.Errorf("unknown agent %q (choose from %s)", a, strings.Join(hooks.Agents, ", "))
		}
	}
	var failed []string
	for _, a := range agents {
		path, changed, err := hooks.Install(a, home, hooks.HookCommand(a))
		if err != nil {
			// Keep going: one unreadable config shouldn't leave the other agents unprotected.
			fmt.Fprintf(c.err, "%s %-7s not installed: %v\n", c.red("✘"), a, err)
			failed = append(failed, a)
			continue
		}
		state := "already installed"
		if changed {
			state = "installed"
		}
		fmt.Fprintf(c.out, "%s %-7s %s in %s\n", c.green("✔"), a, state, path)
		if a == "codex" && changed {
			fmt.Fprintln(c.out, "          Codex asks you to review new hooks: run /hooks in Codex once and trust it.")
		}
	}
	if len(failed) < len(agents) {
		fmt.Fprintln(c.out, "Restart running agent sessions so they pick up the hook.")
	}
	if len(failed) > 0 {
		return fmt.Errorf("couldn't install for %s (see above)", strings.Join(failed, ", "))
	}
	return nil
}

func (c *ctx) uninstall(args []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	agents := args
	if len(agents) == 0 {
		agents = hooks.Agents
	}
	var failed []string
	for _, a := range agents {
		path, changed, err := hooks.Uninstall(a, home)
		if err != nil {
			fmt.Fprintf(c.err, "%s %-7s %v\n", c.red("✘"), a, err)
			failed = append(failed, a)
			continue
		}
		if changed {
			fmt.Fprintf(c.out, "%s removed the oops hook from %s\n", c.green("✔"), path)
		}
	}
	fmt.Fprintf(c.out, "Snapshots are kept in %s; delete that folder to remove them.\n", project.Home())
	if len(failed) > 0 {
		return fmt.Errorf("couldn't remove the hook for %s (see above)", strings.Join(failed, ", "))
	}
	return nil
}

func (c *ctx) status() error {
	home := project.Home()
	h, _ := os.UserHomeDir()
	fmt.Fprintf(c.out, "oopsguard %s\nData folder: %s (%s)\n", Version, home, human(dirSize(home)))
	fmt.Fprintln(c.out, "Agents:")
	for _, a := range hooks.Agents {
		st := "not installed"
		if hooks.Installed(a, h) {
			st = c.green("hook installed")
		} else if !hooks.Detected(a, h) {
			st = "not found"
		}
		fmt.Fprintf(c.out, "  %-7s %s\n", a, st)
	}
	if s, err := c.openStore(); err == nil {
		ms, _ := s.List()
		fmt.Fprintf(c.out, "This project: %s, %d snapshots", s.Root, len(ms))
		if len(ms) > 0 {
			m := ms[len(ms)-1]
			fmt.Fprintf(c.out, ", newest %s (%d files, last took %dms%s)", ago(m.Created), m.Files, m.DurationMS, cowNote(m.CoW))
		}
		fmt.Fprintln(c.out)
		if ds, _ := dbguard.ListDumps(filepath.Join(s.Dir, "db")); len(ds) > 0 {
			fmt.Fprintf(c.out, "Database backups: %d (oops db list)\n", len(ds))
		}
	}
	return nil
}

func (c *ctx) prune(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ContinueOnError)
	fs.SetOutput(c.err)
	keep := fs.Int("keep", store.Keep, "snapshots to keep per project")
	days := fs.Int("days", int(store.KeepDays), "delete snapshots older than this many days")
	if err := fs.Parse(args); err != nil {
		return err
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	unlock, err := s.Lock()
	if err != nil {
		return err
	}
	defer unlock()
	n, err := s.Prune(*keep, time.Duration(*days)*24*time.Hour)
	if err != nil {
		return err
	}
	freed, err := store.GC(project.Home())
	if err != nil {
		return err
	}
	dbFreed, _ := dbguard.PruneDumps(filepath.Join(s.Dir, "db"), hooks.DumpKeep, time.Duration(*days)*24*time.Hour)
	freed += dbFreed
	fmt.Fprintf(c.out, "Removed %d snapshot(s), freed %s.\n", n, human(freed))
	return nil
}

// --- databases -----------------------------------------------------------------

func (c *ctx) db(args []string) error {
	if len(args) == 0 {
		args = []string{"list"}
	}
	s, err := c.openStore()
	if err != nil {
		return err
	}
	dir := filepath.Join(s.Dir, "db")
	ds, err := dbguard.ListDumps(dir)
	if err != nil {
		return err
	}
	switch args[0] {
	case "list", "ls":
		if len(ds) == 0 {
			fmt.Fprintln(c.out, "No database backups for this project yet.")
			return nil
		}
		for i := len(ds) - 1; i >= 0; i-- {
			d := ds[i]
			fmt.Fprintf(c.out, "  %s  %-12s %-8s %-40s %8s  before: %s\n", c.bold(fmt.Sprintf("#%-4d", d.Seq)), ago(d.Created), d.Engine, trunc(d.Target, 40), human(d.Size), trunc(d.Command, 50))
		}
		fmt.Fprintln(c.out, "Restore one with: oops db restore N")
		return nil
	case "restore":
		fs := flag.NewFlagSet("db restore", flag.ContinueOnError)
		fs.SetOutput(c.err)
		connURL := fs.String("url", "", "connection URL with credentials (default: found from the project's .env / environment)")
		yes := fs.Bool("y", false, "don't ask for confirmation")
		if err := fs.Parse(flagsFirst(args[1:], "url")); err != nil {
			return err
		}
		if fs.NArg() != 1 {
			return errors.New("usage: oops db restore N [--url URL]")
		}
		n, err := strconv.Atoi(strings.TrimPrefix(fs.Arg(0), "#"))
		if err != nil {
			return err
		}
		var d *dbguard.Dump
		for i := range ds {
			if ds[i].Seq == n {
				d = &ds[i]
			}
		}
		if d == nil {
			return fmt.Errorf("no database backup #%d", n)
		}
		u := *connURL
		if u == "" && d.Engine != "sqlite" {
			u = findCredentials(s.Root, *d)
			if u == "" {
				return fmt.Errorf("backups don't store passwords. Pass the connection URL: oops db restore %d --url 'postgres://user:pass@host/db'", n)
			}
		}
		fmt.Fprintf(c.out, "This loads backup #%d (%s, taken before: %s) into %s.\n", d.Seq, ago(d.Created), trunc(d.Command, 60), d.Target)
		if d.Engine == "postgres" || d.Engine == "mysql" {
			fmt.Fprintln(c.out, "Tables in the backup are replaced with their backed-up contents; tables created since are left alone.")
		}
		if !*yes && !c.confirm("Go ahead? [y/N] ") {
			return errors.New("cancelled")
		}
		if err := dbguard.RestoreDump(dir, *d, u); err != nil {
			return err
		}
		fmt.Fprintf(c.out, "%s Restored database backup #%d.\n", c.green("✔"), d.Seq)
		return nil
	}
	return fmt.Errorf("unknown db command %q (list, restore)", args[0])
}

// findCredentials looks for a live connection URL for the same database
// in the environment and the project's config.
func findCredentials(root string, d dbguard.Dump) string {
	t, err := dbguard.Resolve("", root, root, d.Engine, os.Environ())
	if err == nil && t.URL != "" && dbguard.SameDatabase(d.Target, t.URL) {
		return t.URL
	}
	if !strings.Contains(d.Target, "xxxxx") {
		return d.Target // the URL never had a password
	}
	if pw := os.Getenv("PGPASSWORD"); pw != "" && d.Engine == "postgres" {
		return strings.Replace(d.Target, "xxxxx", pw, 1)
	}
	if pw := os.Getenv("MYSQL_PWD"); pw != "" && d.Engine == "mysql" {
		return strings.Replace(d.Target, "xxxxx", pw, 1)
	}
	return ""
}

// flagsFirst moves flags in front of positional arguments so that
// "oops restore 3 --dry-run" works like "oops restore --dry-run 3".
// valueFlags take the next argument as their value. A "--" ends flags.
func flagsFirst(args []string, valueFlags ...string) []string {
	var flags, rest []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if !strings.Contains(name, "=") && contains(valueFlags, name) && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		rest = append(rest, a)
	}
	return append(append(flags, "--"), rest...)
}

// --- formatting helpers ----------------------------------------------------

func ago(t time.Time) string {
	d := time.Since(t)
	switch {
	case d < 5*time.Second:
		return "just now"
	case d < time.Minute:
		return fmt.Sprintf("%ds ago", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return t.Local().Format("Jan 2 15:04")
}

func human(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

func trunc(s string, n int) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > n {
		return s[:n-3] + "..."
	}
	return s
}

func dirSize(p string) int64 {
	var n int64
	_ = filepath.Walk(p, func(_ string, fi os.FileInfo, err error) error {
		if err == nil && fi.Mode().IsRegular() {
			n += fi.Size()
		}
		return nil
	})
	return n
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

func useColor(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	f, ok := w.(*os.File)
	if !ok {
		return false
	}
	fi, err := f.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func (c *ctx) wrap(code, s string) string {
	if !c.color {
		return s
	}
	return "\x1b[" + code + "m" + s + "\x1b[0m"
}
func (c *ctx) green(s string) string  { return c.wrap("32", s) }
func (c *ctx) red(s string) string    { return c.wrap("31", s) }
func (c *ctx) yellow(s string) string { return c.wrap("33", s) }
func (c *ctx) bold(s string) string   { return c.wrap("1", s) }
