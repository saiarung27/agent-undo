// Command oops is an undo button for AI coding agents.
package main

import (
	"os"

	"github.com/saiarung27/oops-guard/internal/cli"
)

func main() {
	os.Exit(cli.Main(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}
