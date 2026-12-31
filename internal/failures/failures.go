// Package failures turns recent failed GitHub Actions runs into a stable
// digest and, optionally, into deduplicated issues.
//
// The sweep is deliberately read-plus-issue-writes: it never dispatches or
// re-runs a workflow. That is the loop-safety property the whole package is
// built around. A workflow that files issues about CI failures can otherwise
// observe its own failure, file an issue, trigger a fixer, fail again, and
// repeat forever.
package failures

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/Cairnstew-Projects/opencode-ci/internal/github"
)

// FailureConclusions are the run conclusions a human would call "failed".
// Cancelled and skipped runs are excluded: a cancelled run is usually a
// superseded concurrency group, and treating it as a failure would make the
// sweep noisy exactly when the repository is busiest.
//
// startup_failure is counted when present in a listing, but StatusFilters does
// not query it: the Actions runs API does not accept it as a status filter.
var FailureConclusions = map[string]bool{
	"failure":         true,
	"timed_out":       true,
	"startup_failure": true,
}

// Run is one failed workflow run.
type Run struct {
	ID         int64     `json:"id"`
	Workflow   string    `json:"workflow"`
	Path       string    `json:"path"`
	Event      string    `json:"event"`
	Branch     string    `json:"branch"`
	Conclusion string    `json:"conclusion"`
	URL        string    `json:"url"`
	Number     int       `json:"number"`
	CreatedAt  time.Time `json:"createdAt"`
}

// Failure is one workflow/event/branch group with every failed run in the
// window, newest first.
type Failure struct {
	Key      string `json:"key"`
	Workflow string `json:"workflow"`
	Path     string `json:"path"`
	Event    string `json:"event"`
	Branch   string `json:"branch"`
	Runs     []Run  `json:"runs"`
	// Total is every failed run in the window, even when Runs is capped for
	// the digest and issue body. Count() reports this, so a workflow that
	// failed 40 times is not described as having failed 5 times.
	Total int       `json:"total"`
	First time.Time `json:"first"`
	// Recovered is the newest green run that proves the workflow passes
	// again. A recovered group closes its issue on the next filing pass
	// instead of waiting for the rolling window to age out.
	Recovered *Run `json:"recovered,omitempty"`
}

// IsRecovered reports whether a newer green run proved the workflow healthy.
func (f Failure) IsRecovered() bool { return f.Recovered != nil }

// Count is the number of failed runs in the window, including runs omitted
// from the truncated Runs slice.
func (f Failure) Count() int {
	if f.Total > 0 {
		return f.Total
	}
	return len(f.Runs)
}

// Latest is the newest failed run by creation time, with the run ID as a
// tie-breaker. The caller may hand over an unsorted slice; newest is a
// property of the timestamps, not of the slice order.
func (f Failure) Latest() Run {
	var out Run
	for _, r := range f.Runs {
		if r.CreatedAt.After(out.CreatedAt) || (r.CreatedAt.Equal(out.CreatedAt) && r.ID > out.ID) {
			out = r
		}
	}
	return out
}

// IsRecurring reports whether the group has failed more than once.
func (f Failure) IsRecurring() bool { return len(f.Runs) > 1 }

// Key derives the stable dedupe key for a workflow/event/branch group. It is
// case-insensitive in the workflow name because GitHub treats workflow names as
// display strings that can be edited.
func Key(workflow, event, branch string) string {
	sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(workflow)) + "\x00" + event + "\x00" + branch))
	return hex.EncodeToString(sum[:8])
}

// StatusFilters are the conclusion values the Actions list endpoint accepts in
// its `status` query parameter. "failure" and "timed_out" are valid filters;
// "startup_failure" is a payload conclusion only, and sending it as a filter
// is rejected (or ignored) by the API, so the sweep must not query it.
func StatusFilters() []string {
	return []string{"failure", "timed_out"}
}

// CollectOptions controls one sweep window.
type CollectOptions struct {
	// Since is the start of the window (inclusive).
	Since time.Time
	// Exclude lists workflow names, paths, or path basenames to ignore. It
	// must include the sweep's own workflow; Collect also excludes the
	// workflow it is running inside (see SelfWorkflow).
	Exclude []string
	// Events is an allowlist of trigger events. Empty means every event; "*"
	// is an explicit wildcard. The CLI passes failures.events, which defaults
	// to repository-health events rather than pull_request.
	Events []string
	// MaxRunsPerFailure caps how many run links one failure carries.
	MaxRunsPerFailure int
}

// Collect filters and groups runs. The order is deterministic: most frequent
// failure first, then workflow name, branch, and event.
func Collect(runs []github.WorkflowRun, opts CollectOptions) []Failure {
	if opts.MaxRunsPerFailure <= 0 {
		opts.MaxRunsPerFailure = 5
	}
	exclude := append([]string{}, opts.Exclude...)
	if self := SelfWorkflow(); self != "" {
		exclude = append(exclude, self)
	}

	groups := map[string]*Failure{}
	for _, r := range runs {
		if !FailureConclusions[strings.ToLower(r.Conclusion)] {
			continue
		}
		if !opts.Since.IsZero() && r.CreatedAt.Before(opts.Since) {
			continue
		}
		if !eventAllowed(r.Event, opts.Events) {
			continue
		}
		if excluded(r.Name, r.Path, exclude) {
			continue
		}
		// Key on the path, not the display name: renaming a workflow's `name:`
		// must not create a second issue and close the first as "recovered".
		id := strings.TrimSpace(r.Path)
		if id == "" {
			id = r.Name
		}
		key := Key(id, r.Event, r.HeadBranch)
		g := groups[key]
		if g == nil {
			g = &Failure{
				Key:      key,
				Workflow: r.Name,
				Path:     r.Path,
				Event:    r.Event,
				Branch:   branchOrUnknown(r.HeadBranch),
				First:    r.CreatedAt,
			}
			groups[key] = g
		}
		if r.CreatedAt.Before(g.First) {
			g.First = r.CreatedAt
		}
		g.Total++
		g.Runs = append(g.Runs, Run{
			ID:         r.ID,
			Workflow:   r.Name,
			Path:       r.Path,
			Event:      r.Event,
			Branch:     branchOrUnknown(r.HeadBranch),
			Conclusion: strings.ToLower(r.Conclusion),
			URL:        r.HTMLURL,
			Number:     r.RunNumber,
			CreatedAt:  r.CreatedAt,
		})
	}

	out := make([]Failure, 0, len(groups))
	for _, g := range groups {
		sort.Slice(g.Runs, func(i, j int) bool {
			if g.Runs[i].CreatedAt.Equal(g.Runs[j].CreatedAt) {
				return g.Runs[i].ID > g.Runs[j].ID
			}
			return g.Runs[i].CreatedAt.After(g.Runs[j].CreatedAt)
		})
		if len(g.Runs) > opts.MaxRunsPerFailure {
			g.Runs = g.Runs[:opts.MaxRunsPerFailure]
		}
		out = append(out, *g)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count() != out[j].Count() {
			return out[i].Count() > out[j].Count()
		}
		if out[i].Workflow != out[j].Workflow {
			return out[i].Workflow < out[j].Workflow
		}
		if out[i].Branch != out[j].Branch {
			return out[i].Branch < out[j].Branch
		}
		return out[i].Event < out[j].Event
	})
	return out
}

// MarkRecovered annotates each failure group with a successful run that is
// newer than its latest failure and proves the workflow is healthy again.
//
// Matching is by the workflow identity the group was keyed on (path, falling
// back to name) and branch. A success for a different event is accepted only
// for the one cross-event case that is safe evidence: a default-branch `push`
// passing after a `workflow_dispatch` failed. A `workflow_dispatch` success
// never recovers another group, because an unrelated manual dispatch can pass
// while the failing trigger is still broken.
func MarkRecovered(groups []Failure, successes []github.WorkflowRun) []Failure {
	if len(groups) == 0 || len(successes) == 0 {
		return groups
	}
	green := make([]Run, 0, len(successes))
	for _, s := range successes {
		if !strings.EqualFold(s.Conclusion, "success") {
			continue
		}
		green = append(green, Run{
			ID:         s.ID,
			Workflow:   s.Name,
			Path:       s.Path,
			Event:      s.Event,
			Branch:     branchOrUnknown(s.HeadBranch),
			Conclusion: "success",
			URL:        s.HTMLURL,
			Number:     s.RunNumber,
			CreatedAt:  s.CreatedAt,
		})
	}
	if len(green) == 0 {
		return groups
	}
	for i := range groups {
		g := &groups[i]
		latest := g.Latest()
		if latest.ID == 0 {
			continue
		}
		var best *Run
		for _, r := range green {
			if !sameWorkflow(g.Path, g.Workflow, r.Path, r.Workflow) {
				continue
			}
			if !strings.EqualFold(r.Branch, g.Branch) {
				continue
			}
			if !r.CreatedAt.After(latest.CreatedAt) &&
				!(r.CreatedAt.Equal(latest.CreatedAt) && r.ID > latest.ID) {
				continue
			}
			if !eventRecovers(r.Event, g.Event) {
				continue
			}
			candidate := r
			if best == nil || candidate.CreatedAt.After(best.CreatedAt) ||
				(candidate.CreatedAt.Equal(best.CreatedAt) && candidate.ID > best.ID) {
				best = &candidate
			}
		}
		g.Recovered = best
	}
	return groups
}

func workflowIdentity(path, name string) string {
	if p := strings.TrimSpace(path); p != "" {
		return strings.ToLower(p)
	}
	return strings.ToLower(strings.TrimSpace(name))
}

func sameWorkflow(failurePath, failureName, successPath, successName string) bool {
	return workflowIdentity(failurePath, failureName) == workflowIdentity(successPath, successName)
}

func eventRecovers(successEvent, failureEvent string) bool {
	if strings.EqualFold(successEvent, failureEvent) {
		return true
	}
	return strings.EqualFold(failureEvent, "workflow_dispatch") && strings.EqualFold(successEvent, "push")
}

func branchOrUnknown(branch string) string {
	if strings.TrimSpace(branch) == "" {
		return "(unknown)"
	}
	return branch
}

// eventAllowed applies the allowlist. An empty list means every event, so the
// package stays neutral and the config owns the policy.
func eventAllowed(event string, allowed []string) bool {
	if len(allowed) == 0 {
		return true
	}
	for _, a := range allowed {
		a = strings.TrimSpace(a)
		if a == "*" || strings.EqualFold(a, event) {
			return true
		}
	}
	return false
}

// excluded matches an entry against the workflow name, its full path, and its
// basename. A glob is accepted so a user can exclude a family of workflows;
// a malformed pattern falls back to exact matching instead of failing the run.
func excluded(name, file string, patterns []string) bool {
	candidates := []string{name, file, path.Base(file)}
	for _, p := range patterns {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		for _, c := range candidates {
			if strings.EqualFold(c, p) {
				return true
			}
			if ok, err := path.Match(strings.ToLower(p), strings.ToLower(c)); err == nil && ok {
				return true
			}
		}
	}
	return false
}

// selfWorkflowEnv reads the workflow identity GitHub passes to a run. Tests
// override it rather than mutating the process environment.
var selfWorkflowEnv = func() string {
	for _, name := range []string{"GITHUB_WORKFLOW_REF", "GITHUB_WORKFLOW"} {
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

// SelfWorkflow returns the workflow that is currently running, as a path
// basename (`.github/workflows/opencode-failures.yml@refs/heads/main` becomes
// `opencode-failures.yml`). Collect always excludes it, so the sweep cannot
// report on itself.
func SelfWorkflow() string {
	ref := selfWorkflowEnv()
	if ref == "" {
		return ""
	}
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	return path.Base(strings.TrimSpace(ref))
}
