package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"github.com/Cairnstew-Projects/opencode-ci/internal/slop"
)

func (a *app) cmdSlop(args []string) int {
	// The composite action may pass --config before the subcommand. The
	// scanner needs no config, so the value is accepted and ignored.
	_, rest, err := splitLeadingConfig(args)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci slop: %v\n", err)
		return 2
	}
	args = rest
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `usage: opencode-ci slop <scan> [options]

  scan   deterministically scan a repository or file for slop patterns (no model spend)
`)
		return 2
	}
	switch args[0] {
	case "scan":
		return a.cmdSlopScan(args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci slop scan [--path dir|file] [--out file] [--json] [--max N]

Writes a deterministic Markdown digest for the slop-review and deslop
templates. No model is called, so the scan costs nothing.
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci slop: unknown subcommand %q\n", args[0])
		return 2
	}
}

func (a *app) cmdSlopScan(args []string) int {
	fs := newFlagSet("slop scan", a.stderr)
	_ = fs.String("config", "", "config file path (ignored)")
	path := fs.String("path", ".", "directory or file to scan")
	out := fs.String("out", "", "write the digest to this file instead of stdout")
	jsonOut := fs.Bool("json", false, "print JSON instead of Markdown")
	max := fs.Int("max", 500, "maximum findings to report (0 = unlimited)")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.stderr, "opencode-ci slop scan: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	res, err := slop.Scan(*path)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci slop scan: %v\n", err)
		return 1
	}
	if *max > 0 && len(res.Findings) > *max {
		res.Truncated = len(res.Findings) - *max
		res.Findings = res.Findings[:*max]
	}

	var rendered string
	if *jsonOut {
		data, merr := json.MarshalIndent(res, "", "  ")
		if merr != nil {
			fmt.Fprintf(a.stderr, "opencode-ci slop scan: %v\n", merr)
			return 1
		}
		rendered = string(data) + "\n"
	} else {
		rendered = slop.Markdown(res)
	}

	if *out != "" {
		if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci slop scan: %v\n", err)
			return 1
		}
		if err := os.WriteFile(*out, []byte(rendered), 0o644); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci slop scan: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(a.stdout, rendered)
	return 0
}
