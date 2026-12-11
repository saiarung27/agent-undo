//go:build windows

package cli

import "os/exec"

func shellCommand(line string) *exec.Cmd {
	if p, err := exec.LookPath("pwsh"); err == nil {
		return exec.Command(p, "-NoProfile", "-Command", line)
	}
	return exec.Command("powershell", "-NoProfile", "-Command", line)
}
