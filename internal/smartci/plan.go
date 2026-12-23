package smartci

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultTimeout bounds one probe command when the config leaves it empty.
const DefaultTimeout = 10 * time.Minute

func parseTimeout(s string) (time.Duration, error) {
	if s == "" {
		return DefaultTimeout, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("must be a Go duration, got %q", s)
	}
	if d <= 0 {
		return 0, fmt.Errorf("must be > 0, got %q", s)
	}
	return d, nil
}

// TimeoutDuration returns the configured per-probe timeout, falling back to
// DefaultTimeout when the value is empty or invalid.
func (c Config) TimeoutDuration() time.Duration {
	d, err := parseTimeout(c.Timeout)
	if err != nil {
		return DefaultTimeout
	}
	return d
}

// PlanFor detects stacks and selects the probes that apply. cfg overrides
// (disable/only) filter the result; tools defaults to the real PATH lookup.
func PlanFor(root string, cfg Config, tools ToolLookup) (Plan, error) {
	if err := cfg.Validate(); err != nil {
		return Plan{}, err
	}
	facts, err := Detect(root)
	if err != nil {
		return Plan{}, err
	}
	return PlanFacts(facts, cfg, tools), nil
}

// PlanFacts selects probes from an existing detection inventory. It is pure so
// callers (and tests) can reuse one walk for plan and run.
func PlanFacts(f *Facts, cfg Config, tools ToolLookup) Plan {
	if tools == nil {
		tools = pathLookup{}
	}
	plan := Plan{Root: f.Root, Stacks: DetectStacks(f), Probes: []PlannedProbe{}}
	only := setOf(cfg.Only)
	disable := setOf(cfg.Disable)

	for _, p := range AllProbes() {
		if len(only) > 0 && !only[p.ID] && !only[p.Stack] {
			continue
		}
		if disable[p.ID] || disable[p.Stack] {
			continue
		}
		sel := p.Select(f, tools)
		if !sel.Applies {
			continue
		}
		plan.Probes = append(plan.Probes, PlannedProbe{
			ID:       p.ID,
			Stack:    p.Stack,
			Title:    p.Title,
			Command:  sel.Command,
			Reason:   sel.Reason,
			Runnable: len(sel.Command.Argv) > 0,
		})
	}
	plan.Selected = len(plan.Probes)
	return plan
}

func setOf(values []string) map[string]bool {
	if len(values) == 0 {
		return nil
	}
	out := make(map[string]bool, len(values))
	for _, v := range values {
		out[v] = true
	}
	return out
}

// HasStack reports whether the plan detected the stack id.
func (p Plan) HasStack(id string) bool {
	for _, s := range p.Stacks {
		if s.ID == id {
			return true
		}
	}
	return false
}

// StackOutputs returns the `has_<stack>` GitHub output map for every known
// stack, so a workflow can decide which setup steps to run.
func (p Plan) StackOutputs() map[string]string {
	out := map[string]string{}
	for _, id := range StackIDs() {
		out[OutputKey(id)] = "false"
	}
	for _, s := range p.Stacks {
		out[OutputKey(s.ID)] = "true"
	}
	ids := make([]string, 0, len(p.Probes))
	runnable := make([]string, 0, len(p.Probes))
	for _, pr := range p.Probes {
		ids = append(ids, pr.ID)
		if pr.Runnable {
			runnable = append(runnable, pr.ID)
		}
	}
	out["smartci_probes"] = joinCSV(ids)
	out["smartci_runnable_probes"] = joinCSV(runnable)
	out["smartci_probe_count"] = strconv.Itoa(len(ids))
	return out
}

func joinCSV(items []string) string {
	return strings.Join(items, ",")
}
