// Command opencode-ci runs OpenCode headlessly in CI with a usage budget gate.
package main

import (
	"os"

	"github.com/Cairnstew-Projects/opencode-ci/internal/cli"
)

func main() {
	os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr))
}
