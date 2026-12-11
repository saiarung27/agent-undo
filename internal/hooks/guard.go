// Package hooks connects oops to coding agents: it reads each agent's
// pre-command hook input, snapshots the project (and dumps databases
// when needed), and answers in the agent's format.
package hooks

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/saiarung27/oops-guard/internal/classify"
	"github.com/saiarung27/oops-guard/internal/dbguard"
	"github.com/saiarung27/oops-guard/internal/project"
	"github.com/saiarung27/oops-guard/internal/store"
)

// Input is what an agent is about to run.
type Input struct {
	Agent   string
	Command string
	Cwd     string
}

// Decision is oops's answer. Action "" lets the agent's own permission
// rules decide; "ask" asks the human; "deny" blocks the command.
type Decision struct {
	Action string
	Reason string
	// Notes are printed to stderr for the human (and logs).
	Notes []string
}

// DumpKeep is how many database backups to keep per project.
var DumpKeep = 20

// Options tune Guard; zero values mean "read from the environment".
type Options struct {
	Home string
	Env  []string
}

// Guard runs everything oops does before a command: skip read-only
// commands, snapshot the project, dump databases a command may destroy,
// and flag deletions outside the project. It never returns an error:
// if oops itself fails, the command is allowed (fail open) and a note
// explains why, unless OOPS_STRICT=1.
func Guard(in Input, o Options) Decision {
	var d Decision
	if o.Home == "" {
		o.Home = project.Home()
	}
	if o.Env == nil {
		o.Env = os.Environ()
	}
	if getenv(o.Env, "OOPS_DISABLE") == "1" {
		return d
	}
	cmd := strings.TrimSpace(in.Command)
	if cmd == "" {
		return d
	}
	cwd := in.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}
	root, err := project.Root(cwd)
	if err != nil {
		return failOpen(d, o, "couldn't find the project folder: "+err.Error())
	}
	if classify.ReadOnly(cmd) {
		return d
	}
	strict := getenv(o.Env, "OOPS_STRICT") == "1"

	// 1. Snapshot the project.
	if project.TooBroad(root) {
		d.Notes = append(d.Notes, fmt.Sprintf("oops: not snapshotting %s (it's your whole home folder or the disk root). Open the agent inside a project folder.", root))
	} else if skipped, err := snapshot(o.Home, root, in); err != nil {
		if strict {
			return Decision{Action: "deny", Reason: "oops couldn't take a snapshot, and OOPS_STRICT=1 blocks commands without one: " + err.Error()}
		}
		d.Notes = append(d.Notes, "oops: snapshot failed, command allowed without one: "+err.Error())
	} else if len(skipped) > 0 {
		d.Notes = append(d.Notes, skippedNote(skipped))
	}

	// 2. Databases.
	if getenv(o.Env, "OOPS_DB") != "off" {
		if risk := dbguard.Detect(cmd); risk != nil {
			if dd := guardDB(o, in, cmd, cwd, root, risk); dd != nil {
				return mergeNotes(*dd, d)
			}
			d.Notes = append(d.Notes, "oops: backed up the database before: "+risk.Reason)
		}
	}

	// 3. Deletions outside the project can't be undone by the snapshot.
	if mode := getenv(o.Env, "OOPS_OUTSIDE"); mode != "allow" {
		if out := classify.Outside(cmd, cwd, root); len(out) > 0 {
			act := "ask"
			if mode == "deny" {
				act = "deny"
			}
			return mergeNotes(Decision{Action: act, Reason: fmt.Sprintf(
				"oops can only undo changes inside %s. This command deletes, moves or overwrites %s, which oops can't bring back. Only approve it if you're sure.",
				root, strings.Join(shorten(out), ", "))}, d)
		}
	}
	return d
}

func mergeNotes(d, from Decision) Decision {
	d.Notes = append(from.Notes, d.Notes...)
	return d
}

func failOpen(d Decision, o Options, why string) Decision {
	if getenv(o.Env, "OOPS_STRICT") == "1" {
		return Decision{Action: "deny", Reason: "oops: " + why}
	}
	d.Notes = append(d.Notes, "oops: "+why)
	return d
}

func snapshot(home, root string, in Input) ([]string, error) {
	s, err := store.Open(home, root)
	if err != nil {
		return nil, err
	}
	unlock, err := s.Lock()
	if err != nil {
		return nil, err
	}
	defer unlock()
	r, err := s.Take(store.SnapOptions{Kind: store.KindAuto, Command: in.Command, Agent: in.Agent})
	if err != nil {
		return nil, err
	}
	return r.Snapshot.Skipped, nil
}

// skippedNote says which files the snapshot couldn't include.
func skippedNote(skipped []string) string {
	shown := skipped
	if len(shown) > 3 {
		shown = shown[:3]
	}
	more := ""
	if len(skipped) > 3 {
		more = fmt.Sprintf(" and %d more", len(skipped)-3)
	}
	return fmt.Sprintf("oops: %d file(s) not in this snapshot, so oops can't bring them back: %s%s", len(skipped), strings.Join(shown, "; "), more)
}

func guardDB(o Options, in Input, cmd, cwd, root string, risk *dbguard.Risk) *Decision {
	block := func(why string) *Decision {
		return &Decision{Action: "ask", Reason: fmt.Sprintf(
			"This command can destroy database data (%s), and oops couldn't back the database up first: %s. Approve only if you're sure; you won't be able to undo it with oops.",
			risk.Reason, why)}
	}
	t, err := dbguard.Resolve(cmd, cwd, root, risk.Engine, o.Env)
	if err != nil {
		return block(err.Error())
	}
	if risk.Engine != "" && t.Engine != risk.Engine {
		return block(fmt.Sprintf("the command looks like %s but the project's database is %s", risk.Engine, t.Engine))
	}
	s, err := store.Open(o.Home, root)
	if err != nil {
		return block(err.Error())
	}
	dp, err := dbguard.TakeDump(filepath.Join(s.Dir, "db"), t, cmd, risk.Reason)
	if err != nil {
		return block(err.Error())
	}
	logEvent(s.Dir, map[string]any{"event": "db_dump", "agent": in.Agent, "command": cmd, "dump": dp.Seq, "target": dp.Target})
	_, _ = dbguard.PruneDumps(filepath.Join(s.Dir, "db"), DumpKeep, time.Duration(store.KeepDays)*24*time.Hour)
	return nil
}

func logEvent(dir string, ev map[string]any) {
	ev["time"] = time.Now().UTC().Format(time.RFC3339)
	b, _ := json.Marshal(ev)
	f, err := os.OpenFile(filepath.Join(dir, "events.jsonl"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	_, _ = f.Write(append(b, '\n'))
	f.Close()
}

func shorten(ps []string) []string {
	home, _ := os.UserHomeDir()
	out := make([]string, len(ps))
	for i, p := range ps {
		if home != "" && strings.HasPrefix(p, home) {
			p = "~" + p[len(home):]
		}
		out[i] = p
	}
	return out
}

func getenv(env []string, k string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if strings.HasPrefix(env[i], k+"=") {
			return env[i][len(k)+1:]
		}
	}
	return ""
}
