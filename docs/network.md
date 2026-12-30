# Network status

`opencode-ci network` is a deterministic, read-only status command for the
`Cairnstew-Projects` automation network. It derives the repository inventory
from `repo-connect.toml`, collects a snapshot through the GitHub REST API,
evaluates a set of pure checkers, and emits a stable JSON (or human) report.
It never writes to GitHub and never calls a model.

The shell health workflow (`scripts/health-check.sh`, `opencode-health.yml`)
remains the scheduled dead-man alert that files `ops:alert` issues. The
`network status` command is the Go counterpart for local and CI invocations
that need machine-readable checks and numeric metrics.

## Commands

```bash
opencode-ci network repos  [--manifest PATH] [--topic NAME] [--no-control]
                           [--control OWNER/NAME] [--extra OWNER/NAME ...]
                           [--repo OWNER/NAME ...] [--json]
opencode-ci network checks [--json]
opencode-ci network status [options]
opencode-ci network usage  [options]
```

- `network repos` prints the resolved inventory, one `owner/name` per line.
  Subscribers of every topic appear in manifest order, deduplicated
  case-insensitively, followed by the control repository (`<org>/opencode-ci`
  by default) and any `--extra` repositories. `--topic` limits the inventory to
  one topic and, matching `scripts/repo-list.sh`, excludes the control
  repository unless `--control`/`--no-control` says otherwise.
- `network checks` lists the built-in checkers and their descriptions.
- `network status` runs the checkers. Pass `--repo OWNER/NAME` (repeatable) to
  bypass manifest resolution and check an explicit list instead.
- `network usage` reports per-repository model usage with timestamps, read
  from run artifacts — see [Per-repository usage](#per-repository-usage).

## Options for `network status`

| Flag | Default | Meaning |
|---|---|---|
| `--manifest` | `repo-connect.toml` or `$REPO_CONNECT_MANIFEST` | Manifest that supplies the org and subscribers. |
| `--topic`, `--extra`, `--control`, `--no-control`, `--repo` | — | Inventory selection, as above. |
| `--since` | `168h` | Metric window for run counts and ratios. |
| `--now` | current UTC time (whole seconds) | Freeze the reference instant for reproducible output and stale-PR calculations. |
| `--check` | all checkers | Repeatable checker id (`workflows`, `variables`, `issues`, `prs`, `environment`, `usage`, `runs`, `canary`). |
| `--usage-file` | — | Read an OpenCode Go usage snapshot JSON instead of the API (fully offline). Otherwise the normal key resolution and usage HTTP client from `usage`/`gate` apply (`--key`, `--key-file`, `--key-env`, `--api-url`, `--http-timeout`, `--offline`, `--cache`). |
| `--config` | discovered `.opencode-ci.json` | Supplies `gate` thresholds and `onUsageError` for the usage checker. |
| `--canary-max-age` | `192h` | Maximum age of a successful control-repository canary run. |
| `--expect-workflow` | — | Repeatable `name[:maxHours]` (default `26h`): a control-repository workflow that must have a recent successful run. |
| `--max-runs`, `--max-prs`, `--max-issues` | `1000`, `100`, `100` | Per-repository API listing caps. |
| `--no-context-checks` | off | Skip the per-context-file existence lookups. |
| `--json`, `--out FILE` | — | Machine report on stdout and/or to a file. |
| `--exit-on` | `fail` | `fail`: exit 20 on any fail; `warn`: exit 20 on fail and 10 on warn; `never`: always 0. |

`GH_TOKEN` or `GITHUB_TOKEN` is required for `network status` (exit 3 when
missing). The GitHub API base honours `OPENCODE_CI_GITHUB_API`, which is how
tests point the command at a local fixture server.

## Checkers

Each checker is a pure function of one collected snapshot. Checks are sorted by
(repository, id); an empty repository means the check is network-wide.

### `workflows`

| Check | Level rule |
|---|---|
| `workflow-active` | fail when `opencode-ci.yml` is unreadable, missing, or not `active`. |
| `caller-shape` | fail on caller drift: missing baseline inputs/markers, an `on.schedule` in the event caller, a `task` input not declared `type: string`, or retired schedule inputs (`daily-cron`, `watch-cron`, `sweep-cron`, `enable-watch`, `enable-sweep`). Same baseline as `scripts/health-check.sh`. |
| `context-files` | warn when a path listed in the caller's `context: \|` block does not exist. |
| `scheduled-workflow` | fail when `opencode-scheduled.yml` drifts (missing `on.schedule`, defaults workflow call, `schedule-group: day`, `mode: apply`, or the legacy `task: daily` alias). Missing file is a pass (schedules are optional). |

### `variables`

| Check | Level rule |
|---|---|
| `required-variables` | fail when a required variable is missing (`OPENCODE_ISSUE_AUTOFIX`, `OPENCODE_ISSUE_AUTOMERGE`, `OPENCODE_PR_AUTOMERGE`, `OPENCODE_UPSTREAM_ALLOW`, `OPENCODE_UPSTREAM_MODE`); warn when the token cannot read Actions variables (HTTP 403/404/410); fail on other API errors. |
| `paused` | fail when `OPENCODE_CI_PAUSED` is `true` or `1`. |
| `autofix-enabled` | warn when `OPENCODE_AUTOFIX_ENABLED` is `false` or `0`. |

### `issues`

| Check | Level rule |
|---|---|
| `ci-failure-issues` | fail while any open `ci-failure` issue remains, ignoring issues filed for `opencode-health.yml` itself (the loop guard from `health-check.sh`). |
| `needs-human-issues` | fail while any open `needs-human` issue remains. |

Metrics: `issues.ciFailure`, `issues.needsHuman` (count, per repository).

### `prs`

| Check | Level rule |
|---|---|
| `stale-automation-prs` | fail when an open `opencode/*` PR is older than 24h. |
| `pr-status-checks` | fail when an open PR has no check runs (e.g. a conflicting PR, where GitHub skips `pull_request` workflows) or its checks are unreadable; warn when checks are still pending; pass when every open PR has completed checks. |

Metrics (count, per repository): `prs.open`, `prs.stale`, `prs.zeroChecks`,
`prs.pendingChecks`, `prs.failingChecks`. Failing checks are reported as a
metric, not a plumbing check.

### `environment`

`production-environment`: pass when the `production` environment has protection
rules or a protected-branches policy; fail when unprotected; warn when the
environment is missing or unreadable.

### `usage`

Evaluates the OpenCode Go usage snapshot with `gate.Evaluate` (same thresholds
and pace cap as `opencode-ci gate`).

- Checks `usage-rolling`, `usage-weekly`, `usage-monthly`: fail at/above the
  window's hard cap, warn at/above its soft cap, pass otherwise. The detail
  shows percent, soft/hard caps, API status, reset time, and the gate reason.
- When usage is unavailable, one check `usage` is emitted with a level mapped
  from `gate.onUsageError` (`block` → fail, `warn` → warn, `allow` → pass).
- Metrics (unit `percent`, scope `network`): `usage.rolling.percent`,
  `usage.weekly.percent`, `usage.monthly.percent`.

### `runs`

Counts workflow runs whose name starts with `opencode ` inside the `--since`
window. Check `opencode-runs` fails when the listing failed, warns when the
listing was truncated, and passes otherwise (the counts are the signal).

Metrics (unit `count`, per repository and aggregated under scope `network`):
`runs.total`, `runs.success`, `runs.failure`, `runs.skipped`, `runs.cancelled`;
plus `runs.failureRatio` (unit `ratio`, rounded to 4 decimals).

### `canary`

Control-repository only. Check `canary` fails when no successful
`opencode-canary.yml` run is within `--canary-max-age`; each
`--expect-workflow` adds a `expected-<name>` check with the same rule.

## Per-repository usage

The OpenCode Go usage API reports account-level percentages only, so the
`usage` checker is network-wide. Per-repository attribution comes from the run
artifacts each opencode job uploads (`opencode-*` artifacts, for example
`opencode-ci-<runid>-<job>`, `opencode-pr-review-<runid>`,
`opencode-issue-<runid>`, `opencode-pr-sync-<runid>-<n>`):

- `run.json` — `startedAt`, `finishedAt`, `durationMs`, `exitCode`, `model`,
  `sessionId`, and (since the event parser reads `part` fields) `cost`/`tokens`.
- `usage-before.json` / `usage-after.json` in the same run directory —
  percentage-point deltas for the rolling, weekly, and monthly windows.
- `events.ndjson` — fallback source for `cost`/`tokens` when an artifact predates
  the parser fix (same directory, flattened keys such as `cache.read`).

```bash
opencode-ci network usage [options]
```

| Flag | Default | Meaning |
|---|---|---|
| inventory flags | — | Same `--manifest`/`--topic`/`--repo`/`--extra`/`--control`/`--no-control` as `status`. |
| `--since` | `168h` | Artifact window. |
| `--now` | current UTC time | Freeze the reference instant; artifacts and observations outside `[since, now]` are skipped. |
| `--max-artifacts` | `300` | Maximum artifacts listed per repository. |
| `--max-artifact-bytes` | `5 MiB` | Artifacts larger than this are skipped. |
| `--json`, `--out FILE` | — | Machine report on stdout and/or to a file. |
| `--exit-on` | `fail` | `fail`: exit 20 when any repository/artifact failed to collect; `never`: always 0. |

Non-opencode artifacts, expired artifacts, oversized artifacts, and artifacts
with no `run.json` are counted in `summary.skippedArtifacts` rather than
treated as errors.

The report lists, per repository: `runs`, summed `tokens` (input, output,
reasoning, cache.read, cache.write, ...), summed `cost`, window deltas in
percentage points (`windows.rolling|weekly|monthly`), `firstAt`/`lastAt`, a
`daily` array of UTC-day buckets, and the `observations` array — one entry per
run with `startedAt`, `finishedAt`, `task`, `runId`, `artifactId`, `artifact`,
`model`, `sessionId`, `exitCode`, `tokens`, `cost`, and `windows`. Everything
is sorted by (repository, `startedAt`, artifact id) so the same inputs give
identical bytes.

```json
{
  "schema": 1,
  "org": "Cairnstew-Projects",
  "generatedAt": "2026-12-24T13:00:00Z",
  "window": {"since": "2026-12-23T13:00:00Z", "until": "2026-12-24T13:00:00Z", "durationSeconds": 86400},
  "repos": [{
    "repo": "Cairnstew-Projects/opencode-ci",
    "runs": 12,
    "tokens": {"input": 750957, "output": 41563, "cache.read": 12686848},
    "windows": {"rolling": 3, "weekly": 0, "monthly": 0},
    "firstAt": "2026-12-23T13:36:30Z",
    "lastAt": "2026-12-24T12:39:54Z",
    "daily": [{"date": "2026-12-24", "runs": 5, "tokens": {"input": 174328}, "windows": {"monthly": 0}}],
    "observations": [{"repo": "Cairnstew-Projects/opencode-ci", "task": "pr-review",
      "runId": 51586679382, "artifactId": 17768901364, "artifact": "opencode-pr-review-51586679382",
      "startedAt": "2026-12-24T12:39:54Z", "exitCode": 0, "windows": {"rolling": 0, "weekly": 0, "monthly": 0}}]
  }],
  "summary": {"repos": 1, "runs": 12, "skippedArtifacts": 32},
  "errors": []
}
```

## Determinism and reproducibility

- **No wall clock except `--now`.** The default `--now` is truncated to whole
  seconds and recorded in the report; pass a fixed RFC3339 value to make two
  runs byte-identical for the same GitHub state and usage snapshot.
- **No mutation.** Every call is a GET; nothing is created, closed, labelled,
  or dispatched.
- **Stable ordering.** Repositories keep manifest order, PRs sort by number,
  check runs by name, checks by (repository, id), metrics by (scope, id). No
  map iteration reaches the output.
- **Offline usage.** `--usage-file PATH` removes the only non-GitHub network
  call, and `--check` limits the report to the checkers you need.
- **Hermetic tests.** `internal/network` tests use an in-memory `API` fake;
  `internal/cli/network_cmd_test.go` drives the full command against an
  `httptest` GitHub API and a usage fixture.

A report is reproducible relative to the inputs it read: GitHub state at the
moment of collection, the `--now`/`--since` window, the supplied usage snapshot,
and the effective `.opencode-ci.json` `gate` policy.

## JSON report

```json
{
  "schema": 1,
  "org": "Cairnstew-Projects",
  "generatedAt": "2026-12-24T12:00:00Z",
  "window": {"since": "2026-12-17T12:00:00Z", "until": "2026-12-24T12:00:00Z", "durationSeconds": 604800},
  "checks": [
    {"repo": "", "id": "usage-monthly", "level": "pass", "detail": "12.0% (soft 80%, hard 95%, status ok, resets 2027-01-20T00:00:00Z)"},
    {"repo": "Cairnstew-Projects/tickerkit", "id": "workflow-active", "level": "pass", "detail": "workflow active"}
  ],
  "metrics": [
    {"scope": "network", "id": "usage.monthly.percent", "value": 12, "unit": "percent", "detail": "status=ok resets=2027-01-20T00:00:00Z"}
  ],
  "summary": {"repos": 8, "checks": 64, "pass": 60, "warn": 2, "fail": 2, "metrics": 96}
}
```

`summary.fail`/`warn` drive the exit code under `--exit-on`.

## Exit codes

| Code | Meaning |
|---:|---|
| `0` | All selected checks pass (warn alone only fails with `--exit-on warn`). |
| `10` | Warnings present with `--exit-on warn`. |
| `20` | At least one failed check. |
| `2` | Usage error (bad flag, unknown checker, bad `--now`/`--since`). |
| `3` | Missing GitHub token. |
| `1` | Manifest, config, or output-file failure. |

`network usage` shares `2`/`3`/`1` and uses `20` for artifact collection errors
(a failed per-repository listing or download; the report still prints).

## Examples

```bash
# Resolve the org inventory
opencode-ci network repos

# Local status report (needs GH_TOKEN; live usage or --usage-file)
opencode-ci network status

# Byte-reproducible report from a pinned instant and usage snapshot
opencode-ci network status \
  --now 2026-12-24T12:00:00Z --since 168h \
  --usage-file usage.json --json --out network-status.json

# Only the OpenCode usage and PR status-check checkers
opencode-ci network status --check usage --check prs

# Treat warnings as failures in CI
opencode-ci network status --exit-on warn
```
