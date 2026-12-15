#!/usr/bin/env bash
# Weekly upstream reconciliation: rebuild the dependents index for pre-existing
# links, then re-run release broadcasts for recent releases. Both commands are
# idempotent: backfill skips existing dependents comments and broadcast skips
# releases already recorded in a subscriber digest.
set -euo pipefail

bin="${OPENCODE_CI_BIN:-opencode-ci}"
repo="${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is required}"
owner="${GITHUB_REPOSITORY_OWNER:?GITHUB_REPOSITORY_OWNER is required}"
dry_run="${RECONCILE_DRY_RUN:-false}"
args=()
if [ "$dry_run" = "true" ] || [ "$dry_run" = "1" ]; then args+=(--dry-run); fi
status=0

echo "== upstream backfill (${owner}) =="
if ! "$bin" upstream backfill --owner "$owner" --json "${args[@]}"; then
  status=1
fi

echo "== release broadcast reconciliation (${repo}) =="
releases="$(gh api "repos/${repo}/releases?per_page=100" | jq '[.[] | select(.draft != true)][:5]')"
count="$(jq 'length' <<<"$releases")"
for i in $(seq 0 $((count - 1))); do
  [ "$i" -ge 0 ] || continue
  tag="$(jq -r ".[$i].tag_name // empty" <<<"$releases")"
  [ -n "$tag" ] || continue
  url="$(jq -r ".[$i].html_url // empty" <<<"$releases")"
  title="$(jq -r ".[$i].name // empty" <<<"$releases")"
  summary="$(jq -r ".[$i].body // empty" <<<"$releases")"
  echo "-- release ${tag}"
  if ! "$bin" upstream broadcast --repo "$repo" --event release \
    --tag "$tag" --url "$url" --title "$title" --summary "$summary" \
    --json "${args[@]}"; then
    status=1
  fi
done
echo "reconcile: complete (dry-run=${dry_run})"
exit "$status"
