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
)
required_vars=(OPENCODE_ISSUE_AUTOFIX OPENCODE_ISSUE_AUTOMERGE OPENCODE_PR_AUTOMERGE OPENCODE_UPSTREAM_ALLOW OPENCODE_UPSTREAM_MODE)
since="$(date -u -d '30 hours ago' +%Y-%m-%dT%H:%M:%SZ)"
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

  if vars="$(gh variable list -R "$repo" --json name --jq '.[].name' 2>/dev/null)"; then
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
      paused="$(gh variable get OPENCODE_CI_PAUSED -R "$repo" 2>/dev/null | tr -d '[:space:]' || true)"
      if [ "$paused" = "true" ] || [ "$paused" = "1" ]; then alert "OPENCODE_CI_PAUSED is set"; fi
    fi
  else
    warn "cannot list repository variables with the App token"
  fi

  for label in ci-failure needs-human; do
    count="$(gh issue list -R "$repo" --label "$label" --state open --json number --jq 'length' 2>/dev/null || echo 0)"
    if [ "${count:-0}" -gt 0 ]; then alert "${count} open issue(s) labelled ${label}"; else ok "no open ${label} issues"; fi
  done

  prs="$(gh pr list -R "$repo" --state open --limit 100 --json number,headRefName,createdAt 2>/dev/null || echo '[]')"
  stale="$(jq --arg since "$since" '[.[] | select(.headRefName | startswith("opencode/")) | select(.createdAt < $since)] | length' <<<"$prs")"
  if [ "${stale:-0}" -gt 0 ]; then
    alert "${stale} stale automation PR(s) older than 24h"
  else
    ok "no stale automation PRs"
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
