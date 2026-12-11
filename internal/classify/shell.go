// Package classify reads a shell command line well enough to answer two
// questions: can this command only read (so no snapshot is needed), and
// does it delete or move paths outside the project (which oops can't
// snapshot)?
//
// It deliberately does not try to decide whether a command is dangerous.
// Anything not provably read-only gets a snapshot, so a clever spelling of
// rm can't slip past it; the worst a misclassification can do here is
// cost one extra snapshot.
package classify

import (
	"runtime"
	"strings"
)

// Segment is one simple command: its words after quote removal, plus
// output redirection targets.
type Segment struct {
	Words     []string
	Redirects []string // targets of >, >>, &>, 1>, 2> etc. ("" when unknown)
}

// Parsed is a whole command line.
type Parsed struct {
	Segments []Segment
	// Dynamic is true when the line has command substitution, process
	// substitution, eval-like constructs or here-documents, which make
	// the words unknowable without running a shell.
	Dynamic bool
}

// Parse splits a bash/zsh/sh, PowerShell or cmd line into simple
// commands. It understands quotes, backslash escapes, ;, &, &&, ||, |,
// newlines, and redirections. It errs on the side of Dynamic=true.
// windowsPaths makes backslashes literal (except before a space, quote
// or newline), as Windows shells treat them.
var windowsPaths = runtime.GOOS == "windows"

func Parse(line string) Parsed {
	var p Parsed
	var seg Segment
	var word strings.Builder
	inWord := false
	pendingRedirect := false

	flushWord := func() {
		if !inWord {
			return
		}
		w := word.String()
		if pendingRedirect {
			seg.Redirects = append(seg.Redirects, w)
			pendingRedirect = false
		} else {
			seg.Words = append(seg.Words, w)
		}
		word.Reset()
		inWord = false
	}
	flushSeg := func() {
		flushWord()
		if pendingRedirect {
			seg.Redirects = append(seg.Redirects, "")
			pendingRedirect = false
		}
		if len(seg.Words) > 0 || len(seg.Redirects) > 0 {
			p.Segments = append(p.Segments, seg)
		}
		seg = Segment{}
	}

	rs := []rune(line)
	for i := 0; i < len(rs); i++ {
		c := rs[i]
		switch {
		case c == '\\' && i+1 < len(rs) && windowsPaths && !strings.ContainsRune(" \t'\"\n", rs[i+1]):
			// PowerShell and cmd don't escape with backslashes, and
			// C:\Users\me must stay a path.
			word.WriteRune(c)
			inWord = true
		case c == '\\' && i+1 < len(rs):
			i++
			if rs[i] == '\n' {
				continue // line continuation
			}
			word.WriteRune(rs[i])
			inWord = true
		case c == '\'':
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			word.WriteString(string(rs[i+1 : min(j, len(rs))]))
			inWord = true
			i = j
		case c == '"':
			j := i + 1
			for j < len(rs) && rs[j] != '"' {
				if rs[j] == '\\' && j+1 < len(rs) && (!windowsPaths || rs[j+1] == '"') {
					j++
					word.WriteRune(rs[j])
				} else {
					if rs[j] == '$' && j+1 < len(rs) && rs[j+1] == '(' {
						p.Dynamic = true
					}
					if rs[j] == '`' {
						p.Dynamic = true
					}
					word.WriteRune(rs[j])
				}
				j++
			}
			inWord = true
			i = j
		case c == '`':
			p.Dynamic = true
			word.WriteRune(c)
			inWord = true
		case c == '$' && i+1 < len(rs) && rs[i+1] == '(':
			p.Dynamic = true
			word.WriteRune(c)
			inWord = true
		case (c == '<' || c == '>') && i+1 < len(rs) && rs[i+1] == '(':
			p.Dynamic = true // process substitution
			word.WriteRune(c)
			inWord = true
		case c == '<' && i+1 < len(rs) && rs[i+1] == '<':
			p.Dynamic = true // here-document / here-string: body is unknowable here
			i++
		case c == ';' || c == '\n' || c == '\r':
			flushSeg()
		case c == '&':
			if i+1 < len(rs) && rs[i+1] == '>' { // &> file
				flushWord()
				i++
				if i+1 < len(rs) && rs[i+1] == '>' {
					i++
				}
				pendingRedirect = true
				continue
			}
			if i+1 < len(rs) && rs[i+1] == '&' {
				i++
			}
			flushSeg()
		case c == '|':
			if i+1 < len(rs) && rs[i+1] == '|' {
				i++
			}
			flushSeg()
		case c == '>':
			// A preceding fd number ("2>") is part of the operator.
			if inWord && isDigits(word.String()) {
				word.Reset()
				inWord = false
			} else {
				flushWord()
			}
			if i+1 < len(rs) && (rs[i+1] == '>' || rs[i+1] == '|') {
				i++
			}
			if i+1 < len(rs) && rs[i+1] == '&' { // 2>&1, >&2: duplicating a descriptor
				i++
				j := i + 1
				for j < len(rs) && (rs[j] >= '0' && rs[j] <= '9' || rs[j] == '-') {
					j++
				}
				i = j - 1
				continue
			}
			pendingRedirect = true
		case c == '<':
			flushWord() // input redirection reads only; the next word is a file name
			j := i + 1
			for j < len(rs) && (rs[j] == ' ' || rs[j] == '\t') {
				j++
			}
			for j < len(rs) && !strings.ContainsRune(" \t;&|\n", rs[j]) {
				j++
			}
			i = j - 1
		case c == ' ' || c == '\t':
			flushWord()
		default:
			word.WriteRune(c)
			inWord = true
		}
	}
	flushSeg()
	return p
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Name returns the command name of a segment with any leading variable
// assignments, wrappers (env, time, nice, nohup, command, builtin, exec,
// sudo, doas) and folder prefix removed, lower-cased, without .exe.
// The remaining arguments are returned too.
func (s Segment) Name() (string, []string) {
	ws := s.Words
	for len(ws) > 0 {
		w := ws[0]
		if eq := strings.IndexByte(w, '='); eq > 0 && !strings.ContainsAny(w[:eq], "/-.") {
			ws = ws[1:] // FOO=bar cmd
			continue
		}
		switch base(w) {
		case "env", "time", "nice", "nohup", "command", "builtin", "exec", "sudo", "doas", "&", ".":
			ws = ws[1:]
			for len(ws) > 0 && strings.HasPrefix(ws[0], "-") {
				ws = ws[1:]
			}
			continue
		}
		break
	}
	if len(ws) == 0 {
		return "", nil
	}
	return base(ws[0]), ws[1:]
}

func base(w string) string {
	if i := strings.LastIndexAny(w, `/\`); i >= 0 {
		w = w[i+1:]
	}
	w = strings.ToLower(w)
	return strings.TrimSuffix(w, ".exe")
}

func min(a, b int) int {
	if a < b {
		return a
	}
	return b
}
