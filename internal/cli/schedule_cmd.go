package cli

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/schedule"
)

func (a *app) cmdSchedule(args []string) int {
	// The composite action passes --config before the subcommand. Accept both
	// that shape and `schedule plan --config ...`.
	configPath := ""
	for len(args) > 0 {
		arg := args[0]
		switch {
		case arg == "--config":
			if len(args) < 2 {
				fmt.Fprintln(a.stderr, "opencode-ci schedule: --config requires a path")
				return 2
			}
			configPath = args[1]
			args = args[2:]
		case strings.HasPrefix(arg, "--config="):
			configPath = strings.TrimPrefix(arg, "--config=")
			args = args[1:]
		default:
			goto subcommand
		}
	}
subcommand:
	if len(args) == 0 {
		fmt.Fprint(a.stderr, `usage: opencode-ci schedule <plan|lint> [options]

  plan   resolve due actions and extensions for one schedule group
  lint   validate schedule config without running anything
`)
		return 2
	}
	switch args[0] {
	case "plan":
		return a.cmdSchedulePlan(configPath, args[1:])
	case "lint":
		return a.cmdScheduleLint(configPath, args[1:])
	case "help", "-h", "--help":
		fmt.Fprint(a.stdout, `Usage:
  opencode-ci schedule plan --group <name> [--at RFC3339|YYYY-MM-DD] [options]
  opencode-ci schedule lint [--config path]
`)
		return 0
	default:
		fmt.Fprintf(a.stderr, "opencode-ci schedule: unknown subcommand %q\n", args[0])
		return 2
	}
}

func (a *app) cmdSchedulePlan(leadingConfig string, args []string) int {
	fs := newFlagSet("schedule plan", a.stderr)
	configPath := fs.String("config", leadingConfig, "config file path")
	group := fs.String("group", schedule.DefaultGroup, "schedule group name")
	atRaw := fs.String("at", "", "plan timestamp (RFC3339 or YYYY-MM-DD; default now UTC)")
	enableImplement := fs.Bool("enable-implement", true, "allow the built-in implement action")
	enableHarden := fs.Bool("enable-harden", true, "allow the built-in harden action")
	enableDocs := fs.Bool("enable-docs", true, "allow the built-in docs action")
	enableSlop := fs.Bool("enable-slop", true, "allow the built-in slop action")
	implementTmpl := fs.String("implement-template", "", "override implement template")
	hardenTmpl := fs.String("harden-template", "", "override harden template")
	docsTmpl := fs.String("docs-template", "", "override docs template")
	slopTmpl := fs.String("slop-template", "", "override slop template")
	hardenCadence := fs.String("harden-cadence", "", "override harden cadence")
	hardenAnchor := fs.String("harden-anchor", "", "override harden every-other-day anchor")
	docsCadence := fs.String("docs-cadence", "", "override docs cadence")
	docsDay := fs.String("docs-day", "", "override docs weekly day")
	slopCadence := fs.String("slop-cadence", "", "override slop cadence")
	slopDay := fs.String("slop-day", "", "override slop weekly day")
	noGitHub := fs.Bool("no-github", false, "do not write GITHUB_OUTPUT / step summary")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.stderr, "opencode-ci schedule plan: unexpected argument %q\n", fs.Arg(0))
		return 2
	}

	at := nowUTC()
	if strings.TrimSpace(*atRaw) != "" {
		parsed, err := parseScheduleAt(*atRaw)
		if err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci schedule plan: --at: %v\n", err)
			return 2
		}
		at = parsed
	}

	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci schedule plan: %v\n", err)
		return 1
	}
	groupName := strings.TrimSpace(*group)
	if groupName == "" {
		groupName = schedule.DefaultGroup
	}
	cfgGroup := cfg.Schedules[groupName]
	in := schedule.Input{
		Group:             groupName,
		At:                at,
		EnableImplement:   enableImplement,
		EnableHarden:      enableHarden,
		EnableDocs:        enableDocs,
		EnableSlop:        enableSlop,
		ImplementTemplate: *implementTmpl,
		HardenTemplate:    *hardenTmpl,
		DocsTemplate:      *docsTmpl,
		SlopTemplate:      *slopTmpl,
		HardenCadence:     *hardenCadence,
		HardenAnchor:      *hardenAnchor,
		DocsCadence:       *docsCadence,
		DocsDay:           *docsDay,
		SlopCadence:       *slopCadence,
		SlopDay:           *slopDay,
	}
	plan, err := schedule.PlanGroup(groupName, cfgGroup, in)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci schedule plan: %v\n", err)
		return 1
	}
	if err := writeJSON(a.stdout, plan); err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci schedule plan: %v\n", err)
		return 1
	}
	if !*noGitHub && a.gh.Enabled {
		if err := a.gh.SetOutputs(scheduleOutputs(plan)); err != nil {
			fmt.Fprintf(a.stderr, "opencode-ci schedule plan: %v\n", err)
			return 1
		}
		_ = a.gh.AppendSummary(scheduleSummary(plan))
	}
	return 0
}

func (a *app) cmdScheduleLint(leadingConfig string, args []string) int {
	fs := newFlagSet("schedule lint", a.stderr)
	configPath := fs.String("config", leadingConfig, "config file path")
	if err := parseInterspersed(fs, args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(a.stderr, "opencode-ci schedule lint: unexpected argument %q\n", fs.Arg(0))
		return 2
	}
	cfg, err := a.loadConfig(*configPath)
	if err != nil {
		fmt.Fprintf(a.stderr, "opencode-ci schedule lint: %v\n", err)
		return 1
	}
	actions := 0
	extensions := 0
	for _, g := range cfg.Schedules {
		actions += len(g.Actions)
		extensions += len(g.Extend)
	}
	fmt.Fprintf(a.stdout, "schedule lint: %d group(s), %d override(s), %d extension(s) clean\n",
		len(cfg.Schedules), actions, extensions)
	return 0
}

func parseScheduleAt(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		return t.UTC(), nil
	}
	if t, err := time.Parse("2006-01-02", raw); err == nil {
		return t.UTC(), nil
	}
	return time.Time{}, fmt.Errorf("want RFC3339 or YYYY-MM-DD, got %q", raw)
}

func scheduleOutputs(plan schedule.Plan) map[string]string {
	outs := map[string]string{
		"group":              plan.Group,
		"at":                 plan.At,
		"run_implement":      strconv.FormatBool(plan.Actions[schedule.ActionImplement].Due),
		"run_harden":         strconv.FormatBool(plan.Actions[schedule.ActionHarden].Due),
		"run_docs":           strconv.FormatBool(plan.Actions[schedule.ActionDocs].Due),
		"run_slop":           strconv.FormatBool(plan.Actions[schedule.ActionSlop].Due),
		"implement_template": plan.Actions[schedule.ActionImplement].Template,
		"harden_template":    plan.Actions[schedule.ActionHarden].Template,
		"docs_template":      plan.Actions[schedule.ActionDocs].Template,
		"slop_template":      plan.Actions[schedule.ActionSlop].Template,
		"harden_anchor":      plan.Actions[schedule.ActionHarden].Anchor,
	}
	type matrixEntry struct {
		ID             string `json:"id"`
		Run            string `json:"run"`
		TimeoutMinutes int    `json:"timeoutMinutes"`
	}
	var entries []matrixEntry
	for _, e := range plan.Extensions {
		if !e.Enabled || !e.Due || strings.TrimSpace(e.Run) == "" {
			continue
		}
		entries = append(entries, matrixEntry{
			ID:             e.ID,
			Run:            e.Run,
			TimeoutMinutes: e.TimeoutMinutes,
		})
	}
	outs["run_extensions"] = strconv.FormatBool(len(entries) > 0)
	if len(entries) == 0 {
		// GitHub rejects an empty matrix even when the job is skipped; a
		// no-op entry keeps the workflow valid while run_extensions is false.
		entries = []matrixEntry{{ID: "noop", Run: "true", TimeoutMinutes: 1}}
	}
	matrix, _ := json.Marshal(entries)
	outs["extensions_matrix"] = string(matrix)
	return outs
}

func scheduleSummary(plan schedule.Plan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## schedule group: %s\n\n", plan.Group)
	fmt.Fprintf(&b, "Planned at `%s` UTC.\n\n", plan.At)
	b.WriteString("| Action | Due | Cadence | Reason |\n|---|---:|---|---|\n")
	for _, id := range []string{schedule.ActionImplement, schedule.ActionHarden, schedule.ActionDocs, schedule.ActionSlop} {
		ap := plan.Actions[id]
		fmt.Fprintf(&b, "| %s | %t | %s | %s |\n", id, ap.Due, ap.Cadence, escapeMD(ap.Reason))
	}
	if len(plan.Extensions) > 0 {
		b.WriteString("\n| Extension | Due | Cadence | Timeout | Reason |\n|---|---:|---|---:|---|\n")
		for _, e := range plan.Extensions {
			fmt.Fprintf(&b, "| %s | %t | %s | %dm | %s |\n",
				e.ID, e.Due, e.Cadence, e.TimeoutMinutes, escapeMD(e.Reason))
		}
	}
	return b.String()
}
