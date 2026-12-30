#!/usr/bin/env bash
# Scheduled janitor for automation pull requests across the org repositories.
#
# - dispatches task=pr-sync for non-stale conflicting stable automation PRs
#   (base-branch pushes normally catch these first; this covers conflicts
#   created by a PR head push or a GITHUB_TOKEN base merge);
# - closes stale conflicting automation PRs and deletes their branch so the
#   next generator run starts from a clean branch;
# - closes stale PRs still using the retired per-run branch naming;
# - squash-merges green Dependabot PRs when checks are complete and clean.
#
# Run with --dry-run (or JANITOR_DRY_RUN=true) to report without writing.
set -euo pipefail

dry_run="${JANITOR_DRY_RUN:-false}"
if [ "${1:-}" = "--dry-run" ]; then dry_run=true; fi
stale_hours="${JANITOR_STALE_HOURS:-24}"
now="$(date -u +%s)"
stale_cutoff=$((now - stale_hours * 3600))

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
if [ -n "${JANITOR_REPOS:-}" ]; then
  read -r -a repos <<< "${JANITOR_REPOS//,/ }"
else
  if ! repo_list="$(bash "$script_dir/repo-list.sh")" || [ -z "$repo_list" ]; then
    echo "janitor: failed to resolve repositories from repo-connect.toml" >&2
    exit 1
  fi
  mapfile -t repos <<<"$repo_list"
fi

closed=0
commented=0
dispatched=0
merged=0
blocked=0
lines=()

log() { lines+=("$1"); }
comment_once() {
  local repo="$1" pr="$2" marker="$3" body="$4"
  local previous
  previous="$(gh pr view "$pr" -R "$repo" --json comments --jq '[.comments[].body] | join("\n")' 2>/dev/null || true)"
  if grep -qF "$marker" <<<"$previous"; then
    return 0
  fi
  if [ "$dry_run" = "true" ]; then
    log "- would comment on ${repo}#${pr}"
    return 0
  fi
  gh pr comment "$pr" -R "$repo" --body "$marker

$body" >/dev/null
  commented=$((commented + 1))
}

for repo in "${repos[@]}"; do
  prs="$(gh pr list -R "$repo" --state open --limit 100 \
    --json number,title,headRefName,isDraft,mergeable,mergeStateStatus,author,createdAt,labels 2>/dev/null || echo '[]')"
  count="$(jq 'length' <<<"$prs")"
  [ "$count" -gt 0 ] || continue

  # shellcheck disable=SC2034 # title is read to keep the tab-separated columns aligned
  while IFS=$'\t' read -r number title head draft mergeable merge_state author created labels; do
    [ -n "$number" ] || continue
    created_epoch="$(date -u -d "$created" +%s 2>/dev/null || echo "$now")"
    stale=false
    if [ "$created_epoch" -lt "$stale_cutoff" ]; then stale=true; fi

    # List queries can return UNKNOWN for mergeability; fetch the PR directly
    # so the janitor can act in the same run.
    if [ "$mergeable" = "UNKNOWN" ] || [ "$merge_state" = "UNKNOWN" ]; then
      if detail="$(gh pr view "$number" -R "$repo" --json mergeable,mergeStateStatus,isDraft 2>/dev/null)" &&
        jq -e 'type == "object" and has("mergeable") and has("mergeStateStatus") and has("isDraft")' >/dev/null 2>&1 <<<"$detail"; then
        mergeable="$(jq -r '.mergeable // "UNKNOWN"' <<<"$detail")"
        merge_state="$(jq -r '.mergeStateStatus // "UNKNOWN"' <<<"$detail")"
        draft="$(jq -r '.isDraft // false' <<<"$detail")"
      fi
    fi

    case "$head" in
      opencode/*)
        # A conflicting stable automation PR cannot get pull_request checks.
        # A base-branch push dispatches pr-sync immediately; this fallback
        # covers a conflict introduced by a PR head commit or a base merge made
        # with GITHUB_TOKEN (whose events are suppressed).
        if [ "$stale" != "true" ] &&
          { [ "$merge_state" = "DIRTY" ] || [ "$mergeable" = "CONFLICTING" ]; }; then
          case "$head" in
            opencode/issue-*|opencode/feature-*|opencode/harden-*|opencode/docs-*) ;;
            *)
              case ",$labels," in
                *,needs-human,*|*,opencode-autofix-breaker,*) ;;
                *)
                  if [ "$dry_run" = "true" ]; then
                    log "- ${repo}#${number}: would dispatch pr-sync for conflicting automation PR"
                  else
                    log "- ${repo}#${number}: conflicting automation PR (dispatching pr-sync)"
                    comment_once "$repo" "$number" "<!-- opencode-ci:janitor-sync -->" \
                      "This automation PR conflicts with its base. The janitor dispatched the PR conflict sync workflow; if it remains unresolved it will be labelled \`needs-human\` and closed when stale."
                    if gh workflow run opencode-ci.yml -R "$repo" -f task=pr-sync -f pr-number="$number" >/dev/null 2>&1; then
                      dispatched=$((dispatched + 1))
                    else
                      log "- ${repo}#${number}: pr-sync dispatch failed"
                    fi
                  fi
                  ;;
              esac
              ;;
          esac
        fi
        if [ "$stale" = "true" ]; then
          case "$head" in
            opencode/feature-*|opencode/harden-*|opencode/docs-*)
              log "- ${repo}#${number}: stale retired per-run automation PR (closed)"
              comment_once "$repo" "$number" "<!-- opencode-ci:janitor -->" \
                "Closing this stale automation PR: it uses the retired per-run branch naming. The generator now reuses a stable branch and will open a fresh PR on its next run."
              if [ "$dry_run" != "true" ]; then
                gh pr close "$number" -R "$repo" --comment "Stale automation PR (janitor)." >/dev/null 2>&1 || true
                gh api --method DELETE "repos/${repo}/git/refs/heads/${head}" >/dev/null 2>&1 || true
                closed=$((closed + 1))
              fi
              ;;
            *)
              if [ "$merge_state" = "DIRTY" ] || [ "$mergeable" = "CONFLICTING" ]; then
                log "- ${repo}#${number}: stale conflicting automation PR (closed, branch deleted)"
                comment_once "$repo" "$number" "<!-- opencode-ci:janitor -->" \
                  "Closing this stale conflicting automation PR and deleting its branch so the next generator run can recreate a clean PR."
                if [ "$dry_run" != "true" ]; then
                  gh pr close "$number" -R "$repo" --comment "Stale/conflicting automation PR (janitor)." >/dev/null 2>&1 || true
                  gh api --method DELETE "repos/${repo}/git/refs/heads/${head}" >/dev/null 2>&1 || true
                  closed=$((closed + 1))
                fi
              else
                log "- ${repo}#${number}: stale automation PR awaiting review (${head})"
                comment_once "$repo" "$number" "<!-- opencode-ci:janitor-stale -->" \
                  "This automation PR has been open for more than ${stale_hours}h. A human should review, merge, or close it; the generator will keep updating this branch."
              fi
              ;;
          esac
        fi
        ;;
      *)
        case "$author" in
          dependabot*|app/dependabot)
            if [ "$merge_state" = "BEHIND" ] && [ "$mergeable" = "MERGEABLE" ] && [ "$draft" != "true" ]; then
              log "- ${repo}#${number}: Dependabot PR behind base (updated branch)"
              if [ "$dry_run" != "true" ]; then
                gh pr update-branch "$number" -R "$repo" >/dev/null 2>&1 || log "- ${repo}#${number}: branch update failed"
              fi
              blocked=$((blocked + 1))
              continue
            fi
            if [ "$draft" = "true" ] || [ "$mergeable" != "MERGEABLE" ] || [ "$merge_state" != "CLEAN" ]; then
              log "- ${repo}#${number}: Dependabot PR not mergeable yet (${mergeable}/${merge_state})"
              blocked=$((blocked + 1))
              continue
            fi
            checks="$(gh pr checks "$number" -R "$repo" --json bucket,name 2>/dev/null || echo '[]')"
            total="$(jq 'length' <<<"$checks")"
            bad="$(jq '[.[] | select(.bucket != "pass" and .bucket != "skipping")] | length' <<<"$checks")"
            if [ "$total" -eq 0 ] || [ "$bad" -ne 0 ]; then
              log "- ${repo}#${number}: Dependabot PR checks not green (${total} checks, ${bad} not passing)"
              blocked=$((blocked + 1))
              continue
            fi
            log "- ${repo}#${number}: green Dependabot PR (squash merge)"
            if [ "$dry_run" != "true" ]; then
              if gh pr merge "$number" -R "$repo" --squash --delete-branch >/dev/null 2>&1; then
                merged=$((merged + 1))
              else
                log "- ${repo}#${number}: Dependabot merge failed (branch protection or conflict)"
                blocked=$((blocked + 1))
              fi
            fi
            ;;
        esac
        ;;
    esac
  done < <(jq -r '.[] | [.number, .title, .headRefName, .isDraft, .mergeable, .mergeStateStatus, .author.login, .createdAt, ([.labels[]?.name] | join(","))] | @tsv' <<<"$prs")
done

{
  echo "## opencode janitor"
  echo
  echo "- dry-run: ${dry_run}"
  echo "- stale threshold: ${stale_hours}h"
  echo "- closed: ${closed}"
  echo "- dispatched PR sync: ${dispatched}"
  echo "- merged Dependabot: ${merged}"
  echo "- blocked/skipped Dependabot: ${blocked}"
  echo
  if [ "${#lines[@]}" -gt 0 ]; then printf '%s\n' "${lines[@]}"; fi
} > "${RUNNER_TEMP:-/tmp}/opencode-janitor.md"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then cat "${RUNNER_TEMP:-/tmp}/opencode-janitor.md" >> "$GITHUB_STEP_SUMMARY"; fi
cat "${RUNNER_TEMP:-/tmp}/opencode-janitor.md"
