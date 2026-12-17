#!/usr/bin/env bash
# Central health / dead-man check for the org repositories.
# Writes a Markdown report, files/updates an alert issue, and exits non-zero
# when any alert is present so the workflow run is visibly red.
set -euo pipefail

repos=(
  Cairnstew-Projects/opencode-ci
  Cairnstew-Projects/tickerkit
  Cairnstew-Projects/ticker-ml
  Cairnstew-Projects/ticker-news-signals
  Cairnstew-Projects/researcher-python
  Cairnstew-Projects/Cairnstew-Projects.github.io
  Cairnstew-Projects/paper-handler
)
required_vars=(OPENCODE_ISSUE_AUTOFIX OPENCODE_ISSUE_AUTOMERGE OPENCODE_PR_AUTOMERGE OPENCODE_UPSTREAM_ALLOW OPENCODE_UPSTREAM_MODE)
since="$(date -u -d '30 hours ago' +%Y-%m-%dT%H:%M:%SZ)"
stale_since="$(date -u -d '24 hours ago' +%Y-%m-%dT%H:%M:%SZ)"
summary="${RUNNER_TEMP:-/tmp}/opencode-health.md"
alerts=0
warnings=0
lines=()

alert() { alerts=$((alerts + 1)); lines+=("- **ALERT**: $1"); }
warn() { warnings=$((warnings + 1)); lines+=("- **warn**: $1"); }
ok() { lines+=("- **ok**: $1"); }

for repo in "${repos[@]}"; do
  lines+=("### ${repo}")

  if ! wf_json="$(gh api "repos/${repo}/actions/workflows/opencode-ci.yml" 2>/dev/null)"; then
    alert "cannot read opencode-ci.yml workflow"
    continue
  fi
  state="$(jq -r '.state // "unknown"' <<<"$wf_json")"
  if [ "$state" = "active" ]; then ok "workflow active"; else alert "workflow state is ${state}"; fi

  runs="$(gh run list -R "$repo" -w opencode-ci.yml -e schedule -L 20 --json conclusion,status,createdAt 2>/dev/null || echo '[]')"
  ok_runs="$(jq --arg since "$since" '[.[] | select(.conclusion == "success" and .createdAt >= $since)] | length' <<<"$runs")"
  if [ "${ok_runs:-0}" -gt 0 ]; then
    ok "successful scheduled run within 30h"
  else
    alert "no successful scheduled opencode-ci.yml run in the last 30h"
  fi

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
    if ! grep -qx 'OPENCODE_UPSTREAM_REPOS' <<<"$vars"; then
      warn "OPENCODE_UPSTREAM_REPOS unset (App token spans all installed repositories)"
    fi
    if grep -qx 'OPENCODE_CI_PAUSED' <<<"$vars"; then
      paused="$(GH_TOKEN="$vars_token" gh variable get OPENCODE_CI_PAUSED -R "$repo" 2>/dev/null | tr -d '[:space:]' || true)"
      if [ "$paused" = "true" ] || [ "$paused" = "1" ]; then alert "OPENCODE_CI_PAUSED is set"; fi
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
      'types: [published]' \
      'pr-environment:' \
      'task: ${{ inputs.task }}' \
      'mode: ${{ inputs.mode }}' \
      'scope: ${{ inputs.scope }}' \
      'issue-number: ${{ inputs.issue-number }}' \
      'pr-number: ${{ inputs.pr-number }}' \
      'pr-base: ${{ inputs.pr-base }}' \
      'run-id: ${{ inputs.run-id }}' \
      'upstream: ${{ inputs.upstream }}' \
      'upstream-tag: ${{ inputs.upstream-tag }}'; do
      grep -qF -- "$needle" <<<"$caller" || drift+=("missing ${needle}")
    done
    cron_count="$(grep -cE '^[[:space:]]*- cron:' <<<"$caller" || true)"
    if [ "${cron_count:-0}" -lt 2 ]; then drift+=("expected at least 2 schedule crons, found ${cron_count:-0}"); fi
    if [ "${#drift[@]}" -gt 0 ]; then
      alert "caller workflow drift: ${drift[*]}"
    else
      ok "caller workflow inputs and triggers match baseline"
    fi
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
    canary_since="$(date -u -d '8 days ago' +%Y-%m-%dT%H:%M:%SZ)"
    canary_runs="$(gh run list -R "$repo" -w opencode-canary.yml -L 10 --json conclusion,createdAt 2>/dev/null || echo '[]')"
    canary_ok="$(jq --arg since "$canary_since" '[.[] | select(.conclusion == "success" and .createdAt >= $since)] | length' <<<"$canary_runs")"
    if [ "${canary_ok:-0}" -gt 0 ]; then
      ok "canary passed within 8 days"
    else
      alert "no successful opencode-canary.yml run in the last 8 days"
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
