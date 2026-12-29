package cli

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/runner"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

func (a *app) cmdReport(args []string) int {
	fs := newFlagSet("report", a.stderr)
	events := fs.String("events", "", "NDJSON events file from a run")
	eventsDir := fs.String("run-dir", "", "run artifact directory (uses events.ndjson inside)")
	jsonOut := fs.Bool("json", false, "print JSON")
	out := fs.String("out", "", "write output to this file")
	usageBefore := fs.String("usage-before", "", "usage snapshot before the run")
	usageAfter := fs.String("usage-after", "", "usage snapshot after the run")
	model := fs.String("model", "", "model label for the summary")
	failOnError := fs.Bool("fail-on-error", false, "exit 1 if the event stream contains errors")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	path := *events
	if path == "" && *eventsDir != "" {
		path = filepath.Join(*eventsDir, "events.ndjson")
	}
	if path == "" {
		fmt.Fprintln(a.stderr, "opencode-ci report: --events or --run-dir is required")
		return 2
	}
	summary, err := runner.ParseEvents(path)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
		return 1
	}
	var before, after *usage.Snapshot
	if *usageBefore != "" {
		before, err = usage.Load(*usageBefore)
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	}
	if *usageAfter != "" {
		after, err = usage.Load(*usageAfter)
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	}

	report := map[string]any{
		"events":     summary.Events,
		"eventTypes": summary.Types,
		"sessionId":  summary.SessionID,
		"cost":       summary.Cost,
		"tokens":     summary.Tokens,
		"errors":     summary.Errors,
	}
	if *model != "" {
		report["model"] = *model
	}
	if before != nil && after != nil {
		report["deltas"] = gate.Deltas(before, after)
	}

	var rendered string
	if *jsonOut {
		data, merr := json.MarshalIndent(report, "", "  ")
		if merr != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", merr)
			return 1
		}
		rendered = string(data) + "\n"
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "## opencode-ci report\n\n")
		fmt.Fprintf(&b, "- Events: %d\n", summary.Events)
		if summary.SessionID != "" {
			fmt.Fprintf(&b, "- Session: `%s`\n", summary.SessionID)
		}
		if summary.Cost > 0 {
			fmt.Fprintf(&b, "- Cost: $%.4f\n", summary.Cost)
		}
		if len(summary.Tokens) > 0 {
			fmt.Fprintf(&b, "- Tokens: %v\n", summary.Tokens)
		}
		if len(summary.Errors) > 0 {
			fmt.Fprintf(&b, "- Errors:\n")
			for _, e := range summary.Errors {
				fmt.Fprintf(&b, "  - %s\n", e)
			}
		}
		if len(summary.Types) > 0 {
			fmt.Fprintf(&b, "\n| Event type | Count |\n|---|---:|\n")
			types := make([]string, 0, len(summary.Types))
			for t := range summary.Types {
				types = append(types, t)
			}
			sort.Strings(types)
			for _, t := range types {
				fmt.Fprintf(&b, "| %s | %d |\n", t, summary.Types[t])
			}
		}
		rendered = b.String()
	}

	if *out != "" {
		if err := writeText(*out, rendered); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci report: %v\n", err)
			return 1
		}
	} else {
		fmt.Fprint(a.stdout, rendered)
	}
	if *failOnError && len(summary.Errors) > 0 {
		return 1
	}
	return 0
}
