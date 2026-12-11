package hooks

import (
	"strings"
	"testing"
)

func FuzzParseInput(f *testing.F) {
	f.Add(`{"hook_event_name":"PreToolUse","cwd":"/p","tool_name":"Bash","tool_input":{"command":"rm -rf x"}}`)
	f.Add(`{"command":"rm x","cwd":"/p","workspace_roots":["/p"]}`)
	f.Add(`{"tool_input":{"command":"ls","dir_path":"sub"},"cwd":"C:\\p"}`)
	f.Add(`{`)
	f.Fuzz(func(t *testing.T, payload string) {
		for _, a := range Agents {
			ParseInput(a, strings.NewReader(payload))
		}
	})
}
