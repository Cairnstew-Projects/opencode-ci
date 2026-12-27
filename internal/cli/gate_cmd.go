package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/safeio"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func (a *app) cmdGate(args []string) int {
	fs := newFlagSet("gate", a.stderr)
	var uo usageOptions
	uo.register(fs)
	configPath := fs.String("config", "", "config file path")
	jsonOut := fs.Bool("json", false, "print the gate result as JSON")
	out := fs.String("out", "", "write the gate result JSON to this file")
	ledgerPath := fs.String("ledger", "", "override the daily ledger path")
	exitOn := fs.String("exit-on", "block", "non-zero exit on: block|warn|never")
	failOnWarn := fs.Bool("fail-on-warn", false, "exit 10 when the decision is warn")
	noGitHub := fs.Bool("no-github", false, "do not write GITHUB_OUTPUT / step summary / annotations")
	quiet := fs.Bool("quiet", false, "print nothing; only set outputs and exit code")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci gate: %v\n", err)
		return 1
	}
	if *ledgerPath != "" {
		cfg.Gate.Daily.Ledger = *ledgerPath
	}

	ctx, cancel := context.WithTimeout(context.Background(), uo.timeout+5*time.Second)
	defer cancel()
	res, usageErr := a.loadUsage(ctx, cfg, uo)
	if usageErr != nil {
		a.log.Warn("usage unavailable", "error", usageErr.Error())
	}

	ledger, err := gate.ReadLedger(cfg.Gate.Daily.Ledger)
	if err != nil {
		a.log.Warn("ledger unreadable; daily cap disabled for this check", "error", err.Error())
		ledger = nil
	}
	result := gate.Evaluate(cfg.Gate, res.snap, usageErr, nowUTC(), ledger)

	if *out != "" {
		if err := writeJSONFile(*out, result); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci gate: %v\n", err)
			return 1
		}
	}
	if !*quiet {
		if *jsonOut {
			if err := writeJSON(a.stdout, result); err != nil {
				fmt.Fprintf(a.stderr, "opencode-ci gate: %v\n", err)
				return 1
			}
		} else {
			fmt.Fprint(a.stdout, humanGate(result))
		}
	}

	if !*noGitHub && a.gh.Enabled {
		_ = a.gh.SetOutputs(gateOutputs(result))
		_ = a.gh.AppendSummary(gateSummary(result))
		switch result.Decision {
		case gate.DecisionBlock:
			a.gh.Annotate("error", "opencode-ci gate", firstReason(result))
		case gate.DecisionWarn:
			a.gh.Annotate("warning", "opencode-ci gate", firstReason(result))
		}
	}

	return applyExitPolicy(result, *exitOn, *failOnWarn)
}

func gateOutputs(res gate.Result) map[string]string {
	outs := map[string]string{
		"decision":   string(res.Decision),
		"should_run": strconv.FormatBool(res.ShouldRun),
		"usage_ok":   strconv.FormatBool(res.UsageOK),
		"reason":     firstReason(res),
		"checked_at": res.CheckedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
	for _, name := range usage.WindowNames {
		wr, ok := res.Windows[name]
		if !ok {
			continue
		}
		outs[name+"_percent"] = strconv.FormatFloat(wr.Percent, 'f', 2, 64)
		if wr.Pace != nil && wr.Pace.Active {
			outs[name+"_pace_cap"] = strconv.FormatFloat(wr.Pace.Cap, 'f', 2, 64)
			outs[name+"_pace_elapsed"] = strconv.FormatFloat(wr.Pace.ElapsedPercent, 'f', 2, 64)
		}
	}
	if res.Daily != nil && res.Daily.Enabled {
		outs["daily_spent"] = strconv.FormatFloat(res.Daily.Spent, 'f', 2, 64)
		outs["daily_cap"] = strconv.FormatFloat(res.Daily.Hard, 'f', 2, 64)
	}
	return outs
}

func applyExitPolicy(res gate.Result, exitOn string, failOnWarn bool) int {
	switch strings.ToLower(exitOn) {
	case "never":
		return 0
	case "warn":
		return gate.ExitCode(res, true)
	default:
		return gate.ExitCode(res, failOnWarn)
	}
}

func writeJSONFile(path string, v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return safeio.WriteFileAtomic(path, buf.Bytes(), 0o755, 0o644)
}
