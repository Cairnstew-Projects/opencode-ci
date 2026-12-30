package network

import (
	"fmt"
	"regexp"
	"strings"
)

// callerNeedles are the literal shape markers the event caller must contain.
// They mirror scripts/health-check.sh so the Go status command and the shell
// health report agree on drift.
var callerNeedles = []string{
	"uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@",
	"types: [opened, reopened, labeled, closed]",
	"pr-environment:",
	"task: ${{ inputs.task }}",
	"mode: ${{ inputs.mode }}",
	"scope: ${{ inputs.scope }}",
	"issue-number: ${{ inputs.issue-number }}",
	"pr-number: ${{ inputs.pr-number }}",
	"pr-base: ${{ inputs.pr-base }}",
	"run-id: ${{ inputs.run-id }}",
	"upstream: ${{ inputs.upstream }}",
}

var retiredCallerInputs = []string{"daily-cron", "watch-cron", "sweep-cron", "enable-watch", "enable-sweep"}

var (
	scheduleHeader  = regexp.MustCompile(`(?m)^[ \t]*schedule:`)
	taskInline      = regexp.MustCompile(`^[ \t]*task:[ \t]*\{(.*)\}[ \t]*$`)
	inlineType      = regexp.MustCompile(`type:[ \t]*([A-Za-z]+)`)
	taskBlockHeader = regexp.MustCompile(`^[ \t]*task:[ \t]*$`)
	blockType       = regexp.MustCompile(`^[ \t]*type:[ \t]*(\S+)`)
	blockSkipKey    = regexp.MustCompile(`^[ \t]*(description|default|options):`)
)

// WorkflowsChecker validates workflow activation, caller shape, context files
// and the explicit scheduled workflow for every repository.
type WorkflowsChecker struct{}

func (WorkflowsChecker) ID() string { return "workflows" }

func (WorkflowsChecker) Description() string {
	return "workflow active, caller baseline, context files, explicit scheduled workflow"
}

func (WorkflowsChecker) Evaluate(in Input) Output {
	var out Output
	for _, d := range in.Repos {
		repo := d.Repo
		switch {
		case d.WorkflowErr != "":
			out.Checks = append(out.Checks, fail(repo, "workflow-active", d.WorkflowErr))
		case d.Workflow == nil:
			out.Checks = append(out.Checks, fail(repo, "workflow-active", "opencode-ci.yml workflow missing"))
		case d.Workflow.State != "active":
			out.Checks = append(out.Checks, fail(repo, "workflow-active", "workflow state is "+d.Workflow.State))
		default:
			out.Checks = append(out.Checks, pass(repo, "workflow-active", "workflow active"))
		}

		if d.CallerErr != "" {
			out.Checks = append(out.Checks, fail(repo, "caller-shape", "caller unreadable: "+d.CallerErr))
		} else if !d.CallerFound {
			out.Checks = append(out.Checks, fail(repo, "caller-shape", "missing .github/workflows/opencode-ci.yml"))
		} else {
			drift := callerDrift(string(d.Caller))
			if len(drift) > 0 {
				out.Checks = append(out.Checks, fail(repo, "caller-shape", "caller workflow drift: "+strings.Join(drift, "; ")))
			} else {
				out.Checks = append(out.Checks, pass(repo, "caller-shape", "caller matches baseline and has no hidden schedule"))
			}
			if d.CallerFound {
				if len(d.MissingContexts) > 0 {
					out.Checks = append(out.Checks, warn(repo, "context-files", "context file missing: "+strings.Join(d.MissingContexts, ", ")))
				} else {
					out.Checks = append(out.Checks, pass(repo, "context-files", "all context files present"))
				}
			}
		}

		switch {
		case d.ScheduledErr != "":
			out.Checks = append(out.Checks, fail(repo, "scheduled-workflow", d.ScheduledErr))
		case !d.ScheduledFound:
			out.Checks = append(out.Checks, pass(repo, "scheduled-workflow", "no explicit scheduled workflow"))
		default:
			drift := scheduledDrift(string(d.Scheduled))
			if len(drift) > 0 {
				out.Checks = append(out.Checks, fail(repo, "scheduled-workflow", "scheduled workflow drift: "+strings.Join(drift, "; ")))
			} else {
				out.Checks = append(out.Checks, pass(repo, "scheduled-workflow", "explicit scheduled workflow has visible schedule and schedule-group/mode"))
			}
		}
	}
	return out
}

func callerDrift(caller string) []string {
	var drift []string
	for _, needle := range callerNeedles {
		if !strings.Contains(caller, needle) {
			drift = append(drift, "missing "+needle)
		}
	}
	if scheduleHeader.MatchString(caller) {
		drift = append(drift, "event caller contains on.schedule; move it to an explicit opencode-scheduled.yml")
	}
	if t := taskInputType(caller); t != "string" {
		if t == "" {
			drift = append(drift, "task input type is 'missing'; use type: string")
		} else {
			drift = append(drift, fmt.Sprintf("task input type is '%s'; use type: string", t))
		}
	}
	for _, retired := range retiredCallerInputs {
		if strings.Contains(caller, retired+":") {
			drift = append(drift, "retired schedule input "+retired)
		}
	}
	return drift
}

// taskInputType returns the declared `type:` of the task input, or "" when it
// is not declared. It mirrors the python extractor in scripts/health-check.sh
// for both inline (`task: {type: string, ...}`) and block mappings.
func taskInputType(caller string) string {
	lines := strings.Split(caller, "\n")
	for i, raw := range lines {
		line := strings.TrimRight(raw, "\r")
		if m := taskInline.FindStringSubmatch(line); m != nil {
			if t := inlineType.FindStringSubmatch(m[1]); t != nil {
				return t[1]
			}
			continue
		}
		if !taskBlockHeader.MatchString(line) {
			continue
		}
		for _, nxt := range lines[i+1:] {
			nxt = strings.TrimRight(nxt, "\r")
			if m := blockType.FindStringSubmatch(nxt); m != nil {
				return m[1]
			}
			if blockSkipKey.MatchString(nxt) {
				continue
			}
			if strings.TrimSpace(nxt) != "" {
				break
			}
		}
		break
	}
	return ""
}

func scheduledDrift(scheduled string) []string {
	var drift []string
	if !scheduleHeader.MatchString(scheduled) {
		drift = append(drift, "missing on.schedule")
	}
	if !strings.Contains(scheduled, "opencode-defaults.yml@") {
		drift = append(drift, "defaults workflow not called")
	}
	if !strings.Contains(scheduled, "schedule-group: day") {
		drift = append(drift, "missing explicit schedule-group: day")
	}
	if strings.Contains(scheduled, "task: daily") {
		drift = append(drift, "legacy task: daily alias; use schedule-group: day")
	}
	if !strings.Contains(scheduled, "mode: apply") {
		drift = append(drift, "missing explicit mode: apply")
	}
	return drift
}
