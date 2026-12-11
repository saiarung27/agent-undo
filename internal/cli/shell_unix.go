//go:build !windows

package cli

import (
	"os"
	"os/exec"
)

func shellCommand(line string) *exec.Cmd {
	sh := os.Getenv("SHELL")
	if sh == "" {
		sh = "/bin/sh"
	}
	return exec.Command(sh, "-c", line)
}
