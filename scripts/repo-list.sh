#!/usr/bin/env bash
# Resolve repository scopes from the org repo-connect manifest.
#
# Default: subscribers of every topic plus the control repository (and any
# explicit EXTRA_REPOS) — the inventory used by health, janitor, and sweep.
# --topic NAME: subscribers of one topic only (publisher token scopes).
# --include-control with --topic adds the control repository explicitly.
# --names: output bare repository names (no owner prefix) for
# actions/create-github-app-token's `repositories:` input, which resolves each
# entry under its own `owner:` input.
#
# Output: newline-separated owner/name, or comma-separated with --csv.
set -euo pipefail

manifest="${REPO_CONNECT_MANIFEST:-repo-connect.toml}"
topic=""
csv=false
names=false
include_control=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --manifest) manifest="${2:?}"; shift 2 ;;
    --topic) topic="${2:?}"; shift 2 ;;
    --include-control) include_control=true; shift ;;
    --csv) csv=true; shift ;;
    --names) names=true; shift ;;
    -h|--help)
      echo "usage: $0 [--manifest PATH] [--topic NAME] [--include-control] [--csv]" >&2
      exit 0
      ;;
    *) echo "repo-list: unknown argument $1" >&2; exit 2 ;;
  esac
done
# Default: the org-wide inventory includes the control repository; a single
# topic scope (used for publisher tokens) excludes it unless asked for.
if [ -z "$include_control" ]; then
  if [ -n "$topic" ]; then include_control=false; else include_control=true; fi
fi

MANIFEST="$manifest" TOPIC="$topic" INCLUDE_CONTROL="$include_control" \
EXTRA_REPOS="${EXTRA_REPOS:-}" CSV="$csv" NAMES="$names" python3 - <<'PY'
import os
import sys
import tomllib

path = os.environ["MANIFEST"]
try:
    with open(path, "rb") as fh:
        data = tomllib.load(fh)
except (OSError, tomllib.TOMLDecodeError) as exc:
    print(f"repo-list: cannot read {path}: {exc}", file=sys.stderr)
    sys.exit(1)

org = data.get("org")
if not isinstance(org, str) or not org:
    print(f"repo-list: {path} has no org", file=sys.stderr)
    sys.exit(1)
topics = data.get("topics", [])
if not isinstance(topics, list):
    print("repo-list: topics must be an array", file=sys.stderr)
    sys.exit(1)

wanted = os.environ["TOPIC"]
if wanted:
    matching = [t for t in topics if isinstance(t, dict) and t.get("name") == wanted]
    if not matching:
        print(f"repo-list: topic {wanted!r} not in {path}", file=sys.stderr)
        sys.exit(1)
    topics = matching

repos = []
seen = set()
def add(repo):
    if not isinstance(repo, str) or not repo.strip():
        return
    repo = repo.strip()
    if "/" not in repo:
        repo = f"{org}/{repo}"
    key = repo.lower()
    if key not in seen:
        seen.add(key)
        repos.append(repo)

for t in topics:
    if not isinstance(t, dict):
        continue
    for sub in t.get("subscribers", []):
        add(sub)
if os.environ["INCLUDE_CONTROL"] == "true":
    add(f"{org}/opencode-ci")
for extra in os.environ.get("EXTRA_REPOS", "").replace(",", " ").split():
    add(extra)

sep = "," if os.environ["CSV"] == "true" else "\n"
if os.environ["NAMES"] == "true":
    repos = [repo.split("/", 1)[1] for repo in repos]
print(sep.join(repos))
PY
