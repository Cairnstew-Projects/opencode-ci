package network

import (
	"fmt"
	"math"
	"path"
	"strings"
	"time"
)

// Run-metric metric IDs (scope is the repository or "network").
const (
	metricRunsTotal        = "runs.total"
	metricRunsSuccess      = "runs.success"
	metricRunsFailure      = "runs.failure"
	metricRunsSkipped      = "runs.skipped"
	metricRunsCancelled    = "runs.cancelled"
	metricRunsFailureRatio = "runs.failureRatio"
)

// RunsChecker reports opencode workflow run counts and failure ratios over the
// window. Failure counts are a metric; only an unreadable or truncated listing
// changes the check level.
type RunsChecker struct{}

func (RunsChecker) ID() string { return "runs" }

func (RunsChecker) Description() string {
	return "opencode workflow run counts and failure ratio over the window"
}

func (RunsChecker) Evaluate(in Input) Output {
	var out Output
	var netTotal, netSuccess, netFailure, netSkipped, netCancelled int
	for _, d := range in.Repos {
		repo := d.Repo
		if d.RunsErr != "" {
			out.Checks = append(out.Checks, fail(repo, "opencode-runs", d.RunsErr))
			continue
		}
		var total, success, failure, skipped, cancelled int
		for _, r := range d.Runs {
			if r.CreatedAt.Before(in.Since) || r.CreatedAt.After(in.Now) || !isOpencodeWorkflow(r.Name) {
				continue
			}
			total++
			switch r.Conclusion {
			case "success":
				success++
			case "failure":
				failure++
			case "skipped":
				skipped++
			case "cancelled":
				cancelled++
			}
		}
		ratio := 0.0
		if total > 0 {
			ratio = round4(float64(failure) / float64(total))
		}
		out.Metrics = append(out.Metrics,
			Metric{Scope: repo, ID: metricRunsTotal, Value: float64(total), Unit: UnitCount},
			Metric{Scope: repo, ID: metricRunsSuccess, Value: float64(success), Unit: UnitCount},
			Metric{Scope: repo, ID: metricRunsFailure, Value: float64(failure), Unit: UnitCount},
			Metric{Scope: repo, ID: metricRunsSkipped, Value: float64(skipped), Unit: UnitCount},
			Metric{Scope: repo, ID: metricRunsCancelled, Value: float64(cancelled), Unit: UnitCount},
			Metric{Scope: repo, ID: metricRunsFailureRatio, Value: ratio, Unit: UnitRatio},
		)
		netTotal += total
		netSuccess += success
		netFailure += failure
		netSkipped += skipped
		netCancelled += cancelled

		detail := fmt.Sprintf("%d opencode run(s): %d success, %d failure, %d skipped, %d cancelled",
			total, success, failure, skipped, cancelled)
		if d.RunsTruncated {
			out.Checks = append(out.Checks, warn(repo, "opencode-runs", "run listing truncated; "+detail))
		} else {
			out.Checks = append(out.Checks, pass(repo, "opencode-runs", detail))
		}
	}
	netRatio := 0.0
	if netTotal > 0 {
		netRatio = round4(float64(netFailure) / float64(netTotal))
	}
	out.Metrics = append(out.Metrics,
		Metric{Scope: "network", ID: metricRunsTotal, Value: float64(netTotal), Unit: UnitCount},
		Metric{Scope: "network", ID: metricRunsSuccess, Value: float64(netSuccess), Unit: UnitCount},
		Metric{Scope: "network", ID: metricRunsFailure, Value: float64(netFailure), Unit: UnitCount},
		Metric{Scope: "network", ID: metricRunsSkipped, Value: float64(netSkipped), Unit: UnitCount},
		Metric{Scope: "network", ID: metricRunsCancelled, Value: float64(netCancelled), Unit: UnitCount},
		Metric{Scope: "network", ID: metricRunsFailureRatio, Value: netRatio, Unit: UnitRatio},
	)
	return out
}

func isOpencodeWorkflow(name string) bool {
	return strings.HasPrefix(name, "opencode ") || name == "opencode"
}

func round4(v float64) float64 {
	return math.Round(v*10000) / 10000
}

const (
	canaryWorkflowName = "opencode canary"
	canaryWorkflowPath = ".github/workflows/opencode-canary.yml"
	defaultCanaryAge   = 192 * time.Hour
	defaultExpectedAge = 26 * time.Hour
)

// CanaryChecker verifies the control repository's weekly canary (and any
// configured expected workflows) has a recent successful run. It uses the run
// listing collected for RunListSince, which covers the canary window.
type CanaryChecker struct{}

func (CanaryChecker) ID() string { return "canary" }

func (CanaryChecker) Description() string {
	return "control-repository canary and expected workflow recency"
}

func (CanaryChecker) Evaluate(in Input) Output {
	var out Output
	if strings.TrimSpace(in.ControlRepo) == "" {
		return out
	}
	var control *RepoData
	for i := range in.Repos {
		if strings.EqualFold(in.Repos[i].Repo, in.ControlRepo) {
			control = &in.Repos[i]
			break
		}
	}
	if control == nil {
		return out
	}
	repo := control.Repo
	if control.RunsErr != "" {
		out.Checks = append(out.Checks, fail(repo, "canary", control.RunsErr))
		return out
	}

	age := in.CanaryMaxAge
	if age <= 0 {
		age = defaultCanaryAge
	}
	found := false
	for _, r := range control.Runs {
		if !runMatches(r.Path, r.Name, canaryWorkflowPath, canaryWorkflowName) {
			continue
		}
		if r.Conclusion == "success" && !r.CreatedAt.Before(in.Now.Add(-age)) && !r.CreatedAt.After(in.Now) {
			found = true
			break
		}
	}
	if found {
		out.Checks = append(out.Checks, pass(repo, "canary", fmt.Sprintf("canary passed within %s", durationHours(age))))
	} else {
		detail := fmt.Sprintf("no successful opencode-canary.yml run in the last %s", durationHours(age))
		if control.RunsTruncated {
			detail += " (run listing truncated)"
		}
		out.Checks = append(out.Checks, fail(repo, "canary", detail))
	}

	for _, exp := range in.ExpectedWorkflows {
		name := strings.TrimSpace(exp.Workflow)
		if name == "" {
			continue
		}
		maxAge := exp.MaxAge
		if maxAge <= 0 {
			maxAge = defaultExpectedAge
		}
		ok := false
		for _, r := range control.Runs {
			if !runMatches(r.Path, r.Name, ".github/workflows/"+name, name) {
				continue
			}
			if r.Conclusion == "success" && !r.CreatedAt.Before(in.Now.Add(-maxAge)) && !r.CreatedAt.After(in.Now) {
				ok = true
				break
			}
		}
		id := "expected-" + name
		if ok {
			out.Checks = append(out.Checks, pass(repo, id, fmt.Sprintf("expected %s passed within %s", name, durationHours(maxAge))))
		} else {
			detail := fmt.Sprintf("no successful %s run in the last %s", name, durationHours(maxAge))
			if control.RunsTruncated {
				detail += " (run listing truncated)"
			}
			out.Checks = append(out.Checks, fail(repo, id, detail))
		}
	}
	return out
}

func runMatches(runPath, runName, specPath, specName string) bool {
	if runPath != "" && (runPath == specPath || path.Base(runPath) == path.Base(specPath)) {
		return true
	}
	return runName != "" && (runName == specName || runName == strings.TrimSuffix(path.Base(specPath), ".yml"))
}

func durationHours(d time.Duration) string {
	return fmt.Sprintf("%dh", int(d.Hours()))
}
