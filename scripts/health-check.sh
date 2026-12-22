#!/usr/bin/env bash
# Central health / dead-man check for the org repositories.
# Writes a Markdown report, files/updates an alert issue, and exits non-zero
# when any alert is present so the workflow run is visibly red.
set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if ! repo_list="$(bash "$script_dir/repo-list.sh")" || [ -z "$repo_list" ]; then
  echo "health-check: failed to resolve repositories from repo-connect.toml" >&2
  exit 1
fi
mapfile -t repos <<<"$repo_list"
required_vars=(OPENCODE_ISSUE_AUTOFIX OPENCODE_ISSUE_AUTOMERGE OPENCODE_PR_AUTOMERGE OPENCODE_UPSTREAM_ALLOW OPENCODE_UPSTREAM_MODE)
stale_since="$(date -u -d '24 hours ago' +%Y-%m-%dT%H:%M:%SZ)"
canary_max_age_hours="${HEALTH_CANARY_MAX_AGE_HOURS:-192}"
expected_workflows="${HEALTH_EXPECTED_WORKFLOWS:-}"
summary="${RUNNER_TEMP:-/tmp}/opencode-health.md"
alerts=0
warnings=0
lines=()

alert() { alerts=$((alerts + 1)); lines+=("- **ALERT**: $1"); }
warn() { warnings=$((warnings + 1)); lines+=("- **warn**: $1"); }
ok() { lines+=("- **ok**: $1"); }

# Extract the newline-separated files from a workflow's `context: |` block.
workflow_context_paths() {
  python3 -c '
import re, sys
lines = sys.stdin.read().splitlines()
for i, line in enumerate(lines):
    m = re.match(r"^(\s*)context:\s*\|\s*$", line)
    if not m:
        continue
    indent = len(m.group(1))
    for nxt in lines[i + 1:]:
        if not nxt.strip():
            continue
        if len(nxt) - len(nxt.lstrip()) <= indent:
            break
        print(nxt.strip())
    break
'
}

# Missing context files are skipped with a warning by the CLI, but the caller
# should still not drift from the repository's real file list.
check_context_files() {
  local repo="$1" workflow="$2" text="$3" path
  while IFS= read -r path; do
    [ -n "$path" ] || continue
    if ! gh api "repos/${repo}/contents/${path}" >/dev/null 2>&1; then
      warn "${workflow} context file missing: ${path}"
    fi
  done < <(workflow_context_paths <<<"$text")
}

for repo in "${repos[@]}"; do
  lines+=("### ${repo}")

  if ! wf_json="$(gh api "repos/${repo}/actions/workflows/opencode-ci.yml" 2>/dev/null)"; then
    alert "cannot read opencode-ci.yml workflow"
    continue
  fi
  state="$(jq -r '.state // "unknown"' <<<"$wf_json")"
  if [ "$state" = "active" ]; then ok "workflow active"; else alert "workflow state is ${state}"; fi

  # Schedules are explicit and optional per repository. Do not assume every
  # caller has a cron or a recent scheduled opencode-ci.yml run.

  vars_token="${OPENCODE_HEALTH_VARS_TOKEN:-$GH_TOKEN}"
  if vars="$(GH_TOKEN="$vars_token" gh variable list -R "$repo" --json name --jq '.[].name' 2>/dev/null)"; then
    missing=()
    for name in "${required_vars[@]}"; do
      grep -qx "$name" <<<"$vars" || missing+=("$name")
    done
    if [ "${#missing[@]}" -gt 0 ]; then
      alert "missing repository variables: ${missing[*]}"
    else
      ok "required variables present"
    fi
    if grep -qx 'OPENCODE_CI_PAUSED' <<<"$vars"; then
      paused="$(GH_TOKEN="$vars_token" gh variable get OPENCODE_CI_PAUSED -R "$repo" 2>/dev/null | tr -d '[:space:]' || true)"
      if [ "$paused" = "true" ] || [ "$paused" = "1" ]; then alert "OPENCODE_CI_PAUSED is set"; fi
    fi
    if grep -qx 'OPENCODE_AUTOFIX_ENABLED' <<<"$vars"; then
      autofix_on="$(GH_TOKEN="$vars_token" gh variable get OPENCODE_AUTOFIX_ENABLED -R "$repo" 2>/dev/null | tr -d '[:space:]' || true)"
      if [ "$autofix_on" = "false" ] || [ "$autofix_on" = "0" ]; then warn "OPENCODE_AUTOFIX_ENABLED is false"; fi
    fi
  else
    if [ -n "${OPENCODE_HEALTH_VARS_TOKEN:-}" ]; then
      alert "cannot list repository variables with OPENCODE_HEALTH_VARS_TOKEN"
    else
      warn "variable audit skipped (App token cannot read Actions variables; set OPENCODE_HEALTH_VARS_TOKEN)"
    fi
  fi

  caller="$(gh api -H 'Accept: application/vnd.github.raw' "repos/${repo}/contents/.github/workflows/opencode-ci.yml" 2>/dev/null || true)"
  if [ -z "$caller" ]; then
    alert "missing or unreadable .github/workflows/opencode-ci.yml"
  else
    drift=()
    grep -qF 'uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@' <<<"$caller" || drift+=("defaults workflow not called")
    for needle in \
      'types: [opened, reopened, labeled, closed]' \
      'pr-environment:' \
      'task: ${{ inputs.task }}' \
      'mode: ${{ inputs.mode }}' \
      'scope: ${{ inputs.scope }}' \
      'issue-number: ${{ inputs.issue-number }}' \
      'pr-number: ${{ inputs.pr-number }}' \
      'pr-base: ${{ inputs.pr-base }}' \
      'run-id: ${{ inputs.run-id }}' \
      'upstream: ${{ inputs.upstream }}'; do
      grep -qF -- "$needle" <<<"$caller" || drift+=("missing ${needle}")
    done
    if grep -qE '^[[:space:]]*schedule:' <<<"$caller"; then drift+=("event caller contains on.schedule; move it to an explicit opencode-scheduled.yml"); fi
    task_type="$(printf '%s\n' "$caller" | python3 -c '
import re, sys
lines = sys.stdin.read().splitlines()
for i, line in enumerate(lines):
    m = re.match(r"^(\s*)task:\s*(.*?)\s*$", line)
    if not m:
        continue
    indent = len(m.group(1))
    rest = m.group(2)
    if rest.startswith("#"):
        rest = ""
    if rest:
        # Inline flow mapping, e.g. `task: { type: string, default: gate }`.
        if rest.startswith("{") and rest.endswith("}"):
            body = rest[1:-1]
            tm = re.search(r"(?:^|[,{\s])type:\s*([A-Za-z0-9_-]+)", body)
            if tm:
                kind = tm.group(1)
                if re.search(r"(?:^|[,{\s])options:", body):
                    kind += "+options"
                print(kind)
                break
        continue
    kind = ""
    has_options = False
    for nxt in lines[i + 1:]:
        stripped = nxt.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if len(nxt) - len(nxt.lstrip()) <= indent:
            break
        tm = re.match(r"^type:\s*([A-Za-z0-9_-]+)", stripped)
        if tm:
            kind = tm.group(1)
        if re.match(r"^options:", stripped):
            has_options = True
    if kind:
        print(kind + ("+options" if has_options else ""))
    break
')"
    if [ "$task_type" != "string" ]; then
      drift+=("task input shape is '${task_type:-missing}'; use type: string with no fixed options list (validated centrally)")
    fi
    for retired in daily-cron watch-cron sweep-cron enable-watch enable-sweep; do
      grep -qF "${retired}:" <<<"$caller" || true
      if grep -qF "${retired}:" <<<"$caller"; then drift+=("retired schedule input ${retired}"); fi
    done
    if [ "${#drift[@]}" -gt 0 ]; then
      alert "caller workflow drift: ${drift[*]}"
    else
      ok "event caller matches baseline and has no hidden schedule"
    fi
    check_context_files "$repo" "opencode-ci.yml" "$caller"
  fi

  scheduled="$(gh api -H 'Accept: application/vnd.github.raw' "repos/${repo}/contents/.github/workflows/opencode-scheduled.yml" 2>/dev/null || true)"
  if [ -n "$scheduled" ]; then
    sched_drift=()
    grep -qE '^[[:space:]]*schedule:' <<<"$scheduled" || sched_drift+=("missing on.schedule")
    grep -qF 'opencode-defaults.yml@' <<<"$scheduled" || sched_drift+=("defaults workflow not called")
    grep -qF 'schedule-group: day' <<<"$scheduled" || sched_drift+=("missing explicit schedule-group: day")
    if grep -qF 'task: daily' <<<"$scheduled"; then sched_drift+=("legacy task: daily alias; use schedule-group: day"); fi
    grep -qF 'mode: apply' <<<"$scheduled" || sched_drift+=("missing explicit mode: apply")
    if [ "${#sched_drift[@]}" -gt 0 ]; then
      alert "explicit scheduled workflow drift: ${sched_drift[*]}"
    else
      ok "explicit scheduled workflow has visible schedule and schedule-group/mode"
    fi
    check_context_files "$repo" "opencode-scheduled.yml" "$scheduled"
  fi

  for label in ci-failure needs-human; do
    if issues_json="$(gh issue list -R "$repo" --label "$label" --state open --limit 100 --json number,body 2>/dev/null)"; then
      if [ "$label" = "ci-failure" ]; then
        # A failure sweep issue filed for the health workflow itself would
        # keep health red forever: the sweep watches failed workflows, health
        # alerts on open ci-failure issues, so that one issue closes the loop.
        # Ignore it here; the workflow is also excluded from the sweep.
        count="$(jq --arg self '.github/workflows/opencode-health.yml' '[.[] | select(((.body // "") | contains($self)) | not)] | length' <<<"$issues_json")"
      else
        count="$(jq 'length' <<<"$issues_json")"
      fi
      if [ "${count:-0}" -gt 0 ]; then alert "${count} open issue(s) labelled ${label}"; else ok "no open ${label} issues"; fi
    else
      alert "cannot list open ${label} issues"
    fi
  done

  if prs="$(gh pr list -R "$repo" --state open --limit 100 --json number,headRefName,createdAt 2>/dev/null)"; then
    stale="$(jq --arg since "$stale_since" '[.[] | select(.headRefName | startswith("opencode/")) | select(.createdAt < $since)] | length' <<<"$prs")"
    if [ "${stale:-0}" -gt 0 ]; then
      alert "${stale} stale automation PR(s) older than 24h"
    else
      ok "no stale automation PRs"
    fi
  else
    alert "cannot list open pull requests (App token needs Pull requests: Read)"
  fi

  if [ "$repo" = "Cairnstew-Projects/opencode-ci" ]; then
    for spec in ${expected_workflows//,/ }; do
      [ -n "$spec" ] || continue
      workflow="${spec%%:*}"
      max_hours="${spec#*:}"
      [ "$max_hours" != "$spec" ] || max_hours=26
      wf_since="$(date -u -d "${max_hours} hours ago" +%Y-%m-%dT%H:%M:%SZ)"
      wf_runs="$(gh run list -R "$repo" -w "$workflow" -L 10 --json conclusion,createdAt 2>/dev/null || echo '[]')"
      wf_ok="$(jq --arg since "$wf_since" '[.[] | select(.conclusion == "success" and .createdAt >= $since)] | length' <<<"$wf_runs")"
      if [ "${wf_ok:-0}" -gt 0 ]; then
        ok "expected ${workflow} passed within ${max_hours}h"
      else
        alert "no successful ${workflow} run in the last ${max_hours}h"
      fi
    done
    canary_since="$(date -u -d "${canary_max_age_hours} hours ago" +%Y-%m-%dT%H:%M:%SZ)"
    canary_runs="$(gh run list -R "$repo" -w opencode-canary.yml -L 10 --json conclusion,createdAt 2>/dev/null || echo '[]')"
    canary_ok="$(jq --arg since "$canary_since" '[.[] | select(.conclusion == "success" and .createdAt >= $since)] | length' <<<"$canary_runs")"
    if [ "${canary_ok:-0}" -gt 0 ]; then
      ok "canary passed within ${canary_max_age_hours}h"
    else
      alert "no successful opencode-canary.yml run in the last ${canary_max_age_hours}h"
    fi
  fi

  if env_json="$(gh api "repos/${repo}/environments/production" 2>/dev/null)"; then
    protected="$(jq -r '((.deployment_branch_policy.protected_branches // false) == true) or (((.protection_rules // []) | length) > 0)' <<<"$env_json")"
    if [ "$protected" = "true" ]; then ok "production environment protected"; else alert "production environment has no protection rules/branch policy"; fi
  else
    warn "production environment not readable"
  fi
done

{
  echo "## opencode health"
  echo
  echo "- checked: $(date -u +%Y-%m-%dT%H:%M:%SZ)"
  echo "- alerts: ${alerts}"
  echo "- warnings: ${warnings}"
  echo
  printf '%s\n' "${lines[@]}"
} >"$summary"

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then cat "$summary" >>"$GITHUB_STEP_SUMMARY"; fi
echo "opencode health: alerts=${alerts} warnings=${warnings}"

target="${HEALTH_TARGET_REPO:-Cairnstew-Projects/opencode-ci}"
alert_issue=""
if gh issue list -R "$target" --label "ops:alert" --state open --json number --jq '.[0].number // empty' >/tmp/health-issue 2>/dev/null; then
  alert_issue="$(cat /tmp/health-issue)"
fi
if [ "$alerts" -gt 0 ]; then
  gh label create "ops:alert" -R "$target" --color "b60205" --description "Central health alert" >/dev/null 2>&1 || true
  if [ -n "$alert_issue" ]; then
    gh issue comment "$alert_issue" -R "$target" --body-file "$summary" >/dev/null
  else
    gh issue create -R "$target" --title "opencode health alerts" --label "ops:alert" --body-file "$summary" >/dev/null
  fi
else
  if [ -n "$alert_issue" ]; then
    gh issue close "$alert_issue" -R "$target" --comment "Health checks recovered." >/dev/null
  fi
fi

if [ -n "${OPENCODE_HEALTH_WEBHOOK:-}" ]; then
  payload="$(jq -Rs '{text: ("opencode health\n" + .)}' "$summary")"
  curl -fsS -X POST -H 'Content-Type: application/json' --data "$payload" "$OPENCODE_HEALTH_WEBHOOK" >/dev/null
fi

if [ "$alerts" -gt 0 ]; then exit 1; fi
