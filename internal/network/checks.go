package network

import (
	"fmt"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/gate"
	"github.com/Cairnstew-Projects/opencode-ci/internal/usage"
)

// Level is the outcome of one deterministic check.
type Level string

const (
	LevelPass Level = "pass"
	LevelWarn Level = "warn"
	LevelFail Level = "fail"
)

// Rank orders levels so reports can pick the worst level (pass < warn < fail).
func (l Level) Rank() int {
	switch l {
	case LevelFail:
		return 2
	case LevelWarn:
		return 1
	default:
		return 0
	}
}

// Metric units.
const (
	UnitCount   = "count"
	UnitPercent = "percent"
	UnitRatio   = "ratio"
)

// Check is one deterministic status assertion on a repository or the network.
// An empty Repo means the check is network-wide.
type Check struct {
	Repo   string `json:"repo"`
	ID     string `json:"id"`
	Level  Level  `json:"level"`
	Detail string `json:"detail"`
}

// Metric is one deterministic numeric observation. Scope is a repository
// ("owner/name") or "network".
type Metric struct {
	Scope  string  `json:"scope"`
	ID     string  `json:"id"`
	Value  float64 `json:"value"`
	Unit   string  `json:"unit"`
	Detail string  `json:"detail,omitempty"`
}

// ExpectedWorkflow is a control-repository workflow that must have a recent
// successful run.
type ExpectedWorkflow struct {
	Workflow string
	MaxAge   time.Duration
}

// Input is the immutable snapshot checkers evaluate. Everything a checker may
// read is here, so the same Input always produces the same Output.
type Input struct {
	Now               time.Time
	Since             time.Time
	Repos             []RepoData
	Usage             *usage.Snapshot
	UsageErr          error
	Policy            gate.Policy
	ControlRepo       string
	CanaryMaxAge      time.Duration
	ExpectedWorkflows []ExpectedWorkflow
}

// Output is what one checker contributes to the report.
type Output struct {
	Checks  []Check
	Metrics []Metric
}

// Checker evaluates one aspect of the network deterministically.
type Checker interface {
	ID() string
	Description() string
	Evaluate(in Input) Output
}

// DefaultCheckers returns the built-in checkers in canonical order.
func DefaultCheckers() []Checker {
	return []Checker{
		WorkflowsChecker{},
		VariablesChecker{},
		IssuesChecker{},
		PRsChecker{},
		EnvironmentChecker{},
		UsageChecker{},
		RunsChecker{},
		CanaryChecker{},
	}
}

// SelectCheckers returns the checkers for ids, in registry order. An empty ids
// slice selects every built-in checker; an unknown id is an error.
func SelectCheckers(ids []string) ([]Checker, error) {
	all := DefaultCheckers()
	if len(ids) == 0 {
		return all, nil
	}
	want := map[string]bool{}
	for _, id := range ids {
		want[id] = true
	}
	known := map[string]bool{}
	var out []Checker
	for _, c := range all {
		known[c.ID()] = true
		if want[c.ID()] {
			out = append(out, c)
		}
	}
	for id := range want {
		if !known[id] {
			return nil, fmt.Errorf("network: unknown checker %q", id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("network: no checker selected")
	}
	return out, nil
}

func pass(repo, id, detail string) Check {
	return Check{Repo: repo, ID: id, Level: LevelPass, Detail: detail}
}

func warn(repo, id, detail string) Check {
	return Check{Repo: repo, ID: id, Level: LevelWarn, Detail: detail}
}

func fail(repo, id, detail string) Check {
	return Check{Repo: repo, ID: id, Level: LevelFail, Detail: detail}
}
