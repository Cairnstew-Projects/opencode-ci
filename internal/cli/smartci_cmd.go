package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/smartci"
)

func (a *app) cmdSmartci(args []string) int {
	// The composite action prepends --config before the subcommand. Accept it
	// there or after the subcommand.
	preConfig := ""
	for len(args) > 0 {
		arg := args[0]
		switch {
		case arg == "--config":
			if len(args) < 2 {
				fmt.Fprintln(a.stderr, "opencode-ci smartci: --config requires a path")
				return 2
			}
			preConfig = args[1]
			args = args[2:]
		case strings.HasPrefix(arg, "--config="):
			preConfig = strings.TrimPrefix(arg, "--config=")
			args = args[1:]
		default:
			goto subcommand
		}
	}
subcommand:
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `usage: opencode-ci smartci <list|plan|run> [options]

  list    list built-in stacks and modular probes (no model spend)
  plan    detect project infrastructure and select probes (no model spend)
  run     detect, select, and execute the probes (no model spend)
`)
		return 2
	}
	switch args[0] {
	case "list":
		return a.cmdSmartciList(args[1:], preConfig)
	case "plan":
		return a.cmdSmartciPlan(args[1:], preConfig)
	case "run":
		return a.cmdSmartciRun(args[1:], preConfig)
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci smartci list [--json]
  opencode-ci smartci plan [--path dir] [--json] [--out file] [--only ID ...] [--disable ID ...]
  opencode-ci smartci run  [--path dir] [--json] [--out file] [--only ID ...] [--disable ID ...]
                           [--timeout duration] [--fail-on-missing-tools] [--no-github]

Probes are auto-selected from the infrastructure detected in the project
(python, nix, go, node, rust, shell, terraform, docker, github-actions)
and run without a model. Missing tools are skipped unless
--fail-on-missing-tools is set.
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci smartci: unknown subcommand %q\n", args[0])
		return 2
	}
}

func (a *app) cmdSmartciList(args []string, preConfig string) int {
	fs := newFlagSet("smartci list", a.stderr)
	_ = fs.String("config", preConfig, "config file path (ignored)")
	jsonOut := fs.Bool("json", false, "print JSON instead of Markdown")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if *jsonOut {
		if err := writeJSON(a.stdout, smartci.AllProbes()); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci list: %v\n", err)
			return 1
		}
		return 0
	}
	fmt.Fprint(a.stdout, smartci.ListMarkdown())
	return 0
}

type smartciFlags struct {
	path        string
	jsonOut     bool
	out         string
	only        stringList
	disable     stringList
	timeout     string
	failMissing bool
	noGitHub    bool
	maxOutput   int
	configPath  string
}

func (a *app) smartciConfig(f *smartciFlags) (smartci.Config, error) {
	cfg, err := a.loadConfig(f.configPath)
	if err != nil {
		return smartci.Config{}, err
	}
	sc := cfg.SmartCI
	if len(f.only) > 0 {
		sc.Only = expandCSV(f.only)
	}
	if len(f.disable) > 0 {
		sc.Disable = expandCSV(f.disable)
	}
	if f.timeout != "" {
		sc.Timeout = f.timeout
	}
	if f.failMissing {
		sc.FailOnMissingTools = true
	}
	return sc, nil
}

func (a *app) cmdSmartciPlan(args []string, preConfig string) int {
	fs := newFlagSet("smartci plan", a.stderr)
	var f smartciFlags
	fs.StringVar(&f.configPath, "config", preConfig, "config file path")
	fs.StringVar(&f.path, "path", ".", "directory to detect")
	fs.BoolVar(&f.jsonOut, "json", false, "print JSON instead of Markdown")
	fs.StringVar(&f.out, "out", "", "write the plan to this file instead of stdout")
	fs.Var(&f.only, "only", "restrict selection to a stack or probe id (repeatable)")
	fs.Var(&f.disable, "disable", "disable a stack or probe id (repeatable)")
	fs.StringVar(&f.timeout, "timeout", "", "per-probe timeout override (Go duration)")
	fs.BoolVar(&f.noGitHub, "no-github", false, "do not write GitHub outputs or summary")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.stderr, "opencode-ci smartci plan: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	sc, err := a.smartciConfig(&f)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", err)
		return 1
	}
	plan, err := smartci.PlanFor(f.path, sc, nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", err)
		return 1
	}
	var rendered string
	if f.jsonOut {
		data, merr := json.MarshalIndent(plan, "", "  ")
		if merr != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", merr)
			return 1
		}
		rendered = string(data) + "\n"
	} else {
		rendered = smartci.PlanMarkdown(plan)
	}
	if f.out != "" {
		if err := writeText(f.out, rendered); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, rendered)
	}
	if !f.noGitHub {
		outputs := plan.StackOutputs()
		outputs["smartci_plan_file"] = f.out
		if err := a.gh.SetOutputs(outputs); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", err)
			return 1
		}
		if err := a.gh.AppendSummary(smartci.PlanMarkdown(plan)); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci plan: %v\n", err)
			return 1
		}
	}
	return 0
}

func (a *app) cmdSmartciRun(args []string, preConfig string) int {
	fs := newFlagSet("smartci run", a.stderr)
	var f smartciFlags
	fs.StringVar(&f.configPath, "config", preConfig, "config file path")
	fs.StringVar(&f.path, "path", ".", "directory to detect and test")
	fs.BoolVar(&f.jsonOut, "json", false, "print JSON instead of Markdown")
	fs.StringVar(&f.out, "out", "", "write the report to this file instead of stdout")
	fs.Var(&f.only, "only", "restrict selection to a stack or probe id (repeatable)")
	fs.Var(&f.disable, "disable", "disable a stack or probe id (repeatable)")
	fs.StringVar(&f.timeout, "timeout", "", "per-probe timeout override (Go duration)")
	fs.BoolVar(&f.failMissing, "fail-on-missing-tools", false, "fail when a selected probe's tool is unavailable")
	fs.BoolVar(&f.noGitHub, "no-github", false, "do not write GitHub outputs or summary")
	fs.IntVar(&f.maxOutput, "max-output", smartci.DefaultMaxOutputBytes, "per-probe output capture cap in bytes")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.stderr, "opencode-ci smartci run: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	sc, err := a.smartciConfig(&f)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", err)
		return 1
	}
	plan, err := smartci.PlanFor(f.path, sc, nil)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", err)
		return 1
	}
	res := smartci.Execute(context.Background(), plan, smartci.RunOptions{
		Timeout:            sc.TimeoutDuration(),
		FailOnMissingTools: sc.FailOnMissingTools,
		MaxOutputBytes:     f.maxOutput,
		Log: func(format string, args ...any) {
			fmt.Fprintf(a.stderr, "opencode-ci smartci: "+format+"\n", args...)
		},
	})
	var rendered string
	if f.jsonOut {
		data, merr := json.MarshalIndent(res, "", "  ")
		if merr != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", merr)
			return 1
		}
		rendered = string(data) + "\n"
	} else {
		rendered = smartci.Markdown(res)
	}
	if f.out != "" {
		if err := writeText(f.out, rendered); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, rendered)
	}
	if !f.noGitHub {
		outputs := plan.StackOutputs()
		outputs["smartci_status"] = res.Status
		outputs["smartci_passed"] = fmt.Sprintf("%d", res.Passed)
		outputs["smartci_failed"] = fmt.Sprintf("%d", res.Failed)
		outputs["smartci_skipped"] = fmt.Sprintf("%d", res.Skipped)
		outputs["smartci_report"] = f.out
		var failedIDs []string
		for _, p := range res.Probes {
			if p.Status == smartci.StatusFailed {
				failedIDs = append(failedIDs, p.ID)
				if f.out != "" {
					a.gh.Annotate("error", "smart-ci "+p.ID, p.Reason)
				}
			}
		}
		outputs["smartci_failed_probes"] = strings.Join(failedIDs, ",")
		if err := a.gh.SetOutputs(outputs); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", err)
			return 1
		}
		if err := a.gh.AppendSummary(smartci.Markdown(res)); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci smartci run: %v\n", err)
			return 1
		}
	}
	return res.ExitCode()
}

func writeText(path, content string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(content), 0o644)
}

// expandCSV flattens repeated flags so both `--only python --only nix` and
// `--only python,nix` work (the reusable workflow passes a single input).
func expandCSV(values []string) []string {
	var out []string
	for _, v := range values {
		out = append(out, splitCSV(v)...)
	}
	return out
}
