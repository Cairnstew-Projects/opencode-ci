# Configuration

The policy lives in `.opencode-ci.json`. Every field is optional; omitted fields
keep the built-in default. The JSON schema is
[`schema/opencode-ci.schema.json`](../schema/opencode-ci.schema.json).

`opencode-ci schedule plan --group <name> [--at <RFC3339|YYYY-MM-DD>]` prints
the deterministic due plan and writes the schedule GitHub outputs; `schedule
lint` validates the `schedules` config. See [`schedules`](#schedules) below.

## Discovery

Highest precedence first:

1. `--config <path>`
2. `$OPENCODE_CI_CONFIG`
3. `./.opencode-ci.json`
4. `./.github/opencode-ci.json`
5. `$XDG_CONFIG_HOME/opencode-ci/config.json`
6. built-in defaults

Environment overrides (applied after the file):

| Variable | Field |
|---|---|
| `OPENCODE_CI_API_URL` | `apiUrl` |
| `OPENCODE_CI_KEY_ENV` | `keyEnv` (comma-separated) |
| `OPENCODE_CI_ARTIFACTS_DIR` | `artifactsDir` |
| `OPENCODE_CI_TIMEOUT` | `run.timeout` |
| `OPENCODE_CI_MODEL` | `run.model` |
| `OPENCODE_CI_AGENT` | `run.agent` |
| `OPENCODE_CI_OPENCODE_BIN` | `opencode.binary` |
| `OPENCODE_CI_LOG_LEVEL` | log level (`debug`, `info`, `warn`, `error`) |
| `OPENCODE_CI_LOG_FORMAT` | `json` for JSON logs |

## Key resolution

Entitlement and scope requirements are in
[`credentials.md`](credentials.md).

The API key is resolved in this order:

1. `--key`
2. `--key-file`
3. the first non-empty variable in `keyEnv` (default
   `OPENCODE_API_KEY`, `OPENCODE_GO_API_KEY`, `OPENCODE_ZEN_API_KEY`)
4. `$XDG_DATA_HOME/opencode/auth.json`, trying `opencode-go`, then
   `opencode-zen`, then `opencode`

`run` reuses the resolved key to write `auth.json` for opencode itself (unless
`--no-auth`). Existing entries are preserved; the file is written atomically
with mode `0600`. In the GitHub Action the file lives under an ephemeral
`XDG_DATA_HOME` in `$RUNNER_TEMP` and is deleted when the run step exits.

In GitHub Actions, the recommended path is OIDC: the action exchanges a
short-lived GitHub OIDC token for an OpenCode access token and exports it as
`OPENCODE_API_KEY`, so the CLI's normal env lookup finds it and no long-lived
secret is stored. The Console credential is environment-scoped, so the job must
declare the matching `environment:`; otherwise the exchange returns
`invalid_grant`. See the README's authentication section.

## Full reference

### Top level

| Field | Type | Default | Meaning |
|---|---|---|---|
| `apiUrl` | string | `https://opencode.ai/zen/go/v1/usage` | Usage endpoint. |
| `keyEnv` | string[] | `["OPENCODE_API_KEY", "OPENCODE_GO_API_KEY", "OPENCODE_ZEN_API_KEY"]` | Key env fallbacks. |
| `artifactsDir` | string | `.opencode-ci` | Base artifact directory. |
| `opencode.binary` | string | `opencode` | Binary to execute. |
| `opencode.args` | string[] | `[]` | Reserved for future default args. |
| `gate` | object | see below | Gate policy. |
| `chains` | object | see below | Named model chains. |
| `run` | object | see below | Headless run defaults. |
| `upstream` | object | see below | Cross-repository issue reporting. |
| `failures` | object | see below | Scheduled failed-run sweep. |
| `schedules` | object | `{}` | Named schedule groups: built-in action overrides and repository extensions. |
| `smartci` | object | see below | Auto-selected test suite overrides. |

### `gate`

| Field | Type | Default | Meaning |
|---|---|---|---|
| `onUsageError` | `block`\|`warn`\|`allow` | `block` | Action when usage is unavailable. |
| `windows.rolling` | `{soft,hard}` | `{70,85}` | 5-hour rolling window. |
| `windows.weekly` | `{soft,hard}` | `{75,90}` | Weekly window. |
| `windows.monthly` | `{soft,hard}` | `{80,95}` | Monthly window. |
| `pace.enable` | bool | `true` | Enable the elapsed-time cap. |
| `pace.window` | `monthly`\|`weekly` | `monthly` | Window the pace term applies to. |
| `pace.floor` | number | `5` | Pace is inert below this elapsed percent. |
| `pace.buffer` | number | `10` | Allowed lead over elapsed percent. |
| `daily.enable` | bool | `false` | Enforce a per-UTC-day ledger cap. |
| `daily.ledger` | string | `.opencode-ci/ledger.jsonl` | Ledger path. |
| `daily.window` | `monthly`\|`weekly` | `monthly` | Which window's deltas are summed. |
| `daily.soft` / `daily.hard` | number | `3` / `5` | Daily percentage-point thresholds. |
| `runDelta.maxMonthlyPercent` | number | `0` (off) | Flag a single run above this monthly delta. |
| `runDelta.action` | `warn`\|`block` | `warn` | What to do when the delta is exceeded. |

Percent thresholds must be `0..100`; `soft <= hard` is enforced. `0` is a valid
threshold (block immediately), so use `null`/omit to disable a threshold.

### `chains`

A map of chain name to an ordered array of entries. `default` is used when the
requested agent has no chain of its own.

Entry fields:

| Field | Type | Meaning |
|---|---|---|
| `model` | string | Model id (`provider/model-id`). |
| `blockedTerminal` | bool | Last-entry marker: exhaustion is a hard block. Must not set `model`. |
| `maxRollingPercent` | number | Static cap for the rolling window. |
| `maxWeeklyPercent` | number | Static cap for the weekly window. |
| `maxMonthlyPercent` | number | Static cap for the monthly window. |
| `pacing.enable` | bool | Apply a time-scaled cap. Requires a weekly or monthly cap. |
| `pacing.mode` | `elapsed`\|`budget` | `elapsed` grows with calendar time; `budget` divides remaining usage over remaining slices. |
| `pacing.floor` | number | Inert below this elapsed percent (default 5). A zero value means the default; use a small positive number for an explicit near-zero floor. |
| `pacing.buffer` | number | Lead over elapsed percent (default 10). A zero value means the default; use a small positive number for an explicit near-zero buffer. |
| `pacing.budget.windows` | string[] | Windows using budget math (default `["monthly"]`). |
| `pacing.budget.sliceHours` | number | Slice length (default 24). |

Validation rules:

- The last entry must be cap-free **or** `blockedTerminal`.
- `pacing.enable` requires `maxWeeklyPercent` or `maxMonthlyPercent`.
- `blockedTerminal` and `model` are mutually exclusive.

### `run`

| Field | Type | Default | Meaning |
|---|---|---|---|
| `timeout` | duration | `45m` | Wall-clock limit; the process group is killed. |
| `agent` | string | `build` | OpenCode agent. |
| `model` | string | `""` | Force a model, skipping chain resolution. |
| `format` | `json`\|`default` | `json` | `opencode run --format`. |
| `archived` | bool | `true` | Pass `--archived` (keep CI sessions out of lists). |
| `auto` | bool | `true` | Pass `--auto` (auto-approve non-denied permissions). |
| `maxContextBytes` | number (> 0) | `262144` | Per-file context truncation and read limit. |
| `authProvider` | string | `opencode-go` | `auth.json` entry written by `run`. |
| `decisionLog` | string | `.opencode-ci/model-select.log` | JSONL chain decision log. |
| `sliceFile` | string | `.opencode-ci/slices.json` | Budget-pacing slice snapshot. |

### `upstream`

Cross-repository issue reporting. Writes are limited to repositories covered by
the App installation and matching `owners`/`repos`; everything else is recorded
as a proposal on the source issue.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `false` | Enables the feature. `mode=file` requires it. |
| `mode` | `propose`\|`file` | `propose` | `propose` only comments on the source issue; `file` creates/updates upstream issues. |
| `owners` | array | `[]` | Bare owner (`Cairnstew-Projects`) or owner patterns (`Cairnstew-Projects/*`). If empty, the CLI defaults to the source repository owner. |
| `repos` | array | `[]` | Extra exact repositories (`owner/name`). |
| `deny` | array | `[]` | Always wins over `owners`/`repos`. |
| `maxPerRun` | int | `3` | Maximum issue creates/updates per filing pass. |
| `maxPerDay` | int | `5` | Maximum new filings per UTC day, counted from tracking comments. |
| `maxLinksPerIssue` | int | `5` | Model entries accepted from one run. |
| `maxRestarts` | int | `3` | Restart dispatches allowed for one source issue. |
| `sensitive` | `propose` | `propose` | Vulnerability/credential findings are never filed automatically. |
| `fixUpstream` | bool | `false` | Reserved; `true` is rejected until upstream fix PRs exist. |
| `poll.workflow` | string | `opencode-ci.yml` | Workflow dispatched when an upstream issue resolves. |
| `poll.ref` | string | `""` | Ref for the dispatch (empty = default branch). |
| `poll.mode` | `review`\|`fix` | `fix` | Mode passed to the restarted run. |
| `poll.maxLinks` | int | `50` | Links checked per watcher run. |

Labels on the source repository: `upstream:pending`, `upstream:resolved`,
`upstream:wontfix`, `upstream:needs-human`, `upstream:proposal`; subscriber
repositories also get `upstream:updates` for their digest issue. Create them with
`opencode-ci upstream init`. Event fan-out subscriptions live in
`repo-connect.toml` (control repository), not `.opencode-ci.json`.

See [`docs/upstream.md`](upstream.md) for setup and operation.

### `failures`

The scheduled sweep over failed Actions runs. It reads runs and jobs and writes
issues only; it never dispatches a workflow. See
[`docs/failures.md`](failures.md) for the loop-safety model.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `since` | duration | `24h` | Rolling window. A daily schedule may overlap; the issue marker makes it idempotent. |
| `label` | string | `ci-failure` | Marks sweep-owned issues and is how the next pass finds them. |
| `needsHumanLabel` | string | `needs-human` | Added at the comment cap and by the circuit breaker. |
| `maxRuns` | int | `300` | Runs fetched per failure conclusion (maximum 2000). |
| `maxIssues` | int | `5` | Creates/updates per pass. |
| `maxComments` | int | `5` | Comments on one issue before `needs-human`. |
| `maxWorkflows` | int | `10` | Failing groups above which one digest issue replaces per-workflow issues. |
| `maxRunDetails` | int | `10` | Runs whose failed jobs are fetched (one API call each). |
| `events` | string[] | `push`, `schedule`, `workflow_dispatch`, `workflow_run`, `repository_dispatch`, `release` | Trigger events to include. `pull_request` is opt-in. `["*"]` means all. |
| `excludeWorkflows` | string[] | `[]` | Names, paths, or basenames to ignore. The sweep's own workflow is always ignored. |
| `closeResolved` | bool | `true` | Close an issue when its workflow passes again. |
| `repair.maxPerDay` | int | `2` | Repair dispatches per repository per UTC day (1..20). |
| `repair.maxAttempts` | int | `2` | Repair dispatches per issue before `needs-human` (1..10). |

Labels on the repository: `ci-failure`, `needs-human`. The first `file` run
creates both when absent (idempotent), so no init step is required.

### `smartci`

Overrides for the deterministic, model-free test suite. Zero configuration is
required: stacks and probes are auto-selected from the project. See
[`docs/smartci.md`](smartci.md) for the stacks and probes.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `disable` | string[] | `[]` | Stacks or probe ids to exclude from selection. |
| `only` | string[] | `[]` | Restrict selection to these stacks or probe ids. |
| `timeout` | duration | `10m` | Per-probe command timeout. |
| `failOnMissingTools` | bool | `false` | Count a selected probe whose tool is unavailable as a failure instead of a skip. |

`disable` wins over `only`; entries must name a known stack or probe id.
Example:

```json
{
  "smartci": {
    "disable": ["docker", "nix-flake-check"],
    "timeout": "5m"
  }
}
```

### `schedules`

Named schedule groups. A repository-owned workflow still declares the visible
`on.schedule` cron and calls `opencode-defaults.yml` with
`schedule-group: <name>` (normally `day`). The group resolves which built-in
actions and extensions are due from the UTC date; it never routes on cron
strings or `github.event.schedule`.

| Field | Type | Default | Meaning |
|---|---|---|---|
| `schedules.<group>.actions` | object | `{}` | Overrides for built-in `implement`, `harden`, and `docs`. Unknown action ids are rejected; use `extend` for custom actions. |
| `schedules.<group>.extend` | object | `{}` | Repository extension actions. Each id must match `[a-z][a-z0-9-]*` and must not collide with a built-in id. |

Built-in action override fields:

| Field | Type | Meaning |
|---|---|---|
| `enabled` | bool | Disable the built-in action. A workflow `enable-*: false` also disables it; disabling wins. |
| `template` | string | Prompt template name. A non-empty workflow `*-template` input wins. |
| `cadence` | `always`\|`daily`\|`weekly`\|`every-other-day` | Due rule. Defaults: `implement` → `always`, `harden` → `every-other-day` anchored `2026-12-11`, `docs` → `weekly` on `Monday`. |
| `day` | weekday | Required for `weekly` unless a built-in default already supplies it. |
| `anchor` | `YYYY-MM-DD` | Required for `every-other-day` unless a built-in default already supplies it. |

Built-in defaults:

| Action | Default cadence | Default template |
|---|---|---|
| `implement` | `always` (every group invocation) | `implement` |
| `harden` | `every-other-day`, anchor `2026-12-11` | `harden` |
| `docs` | `weekly`, `Monday` | `docs` |
| `slop` | `weekly`, `Wednesday` | `deslop` |

Extension fields:

| Field | Type | Default | Meaning |
|---|---|---|---|
| `enabled` | bool | `true` | Whether the extension is considered. |
| `cadence` | `always`\|`daily`\|`weekly`\|`every-other-day` | `always` | Due rule; `weekly` requires `day`, `every-other-day` requires `anchor`. |
| `day` / `anchor` | string | — | Weekly weekday or parity anchor. |
| `run` | string | required | Shell command run from the caller checkout with `bash -euo pipefail -c`. |
| `timeoutMinutes` | int | `15` | Per-extension step timeout, 1–240. |

Precedence for built-in actions: explicit workflow inputs (for templates,
cadence, anchor, day, enable flags) > `schedules.<group>.actions` > built-in
defaults. Config can always disable an action; a workflow input cannot re-enable
an action disabled in config.

Extensions run in a `fail-fast: false` matrix job with the caller's checkout,
`GH_TOKEN`/`GITHUB_TOKEN` in the environment, and the scheduled caller's
permissions. They are not model actions; a script that invokes `opencode` must
still gate budget itself. For arbitrary reusable workflows, add a sibling job
next to the scheduled caller instead of an extension.

Example:

```json
{
  "schedules": {
    "day": {
      "actions": {
        "implement": { "enabled": false },
        "harden": { "cadence": "every-other-day", "anchor": "2026-12-11" },
        "docs": { "cadence": "weekly", "day": "Tuesday", "template": "docs-local" }
      },
      "extend": {
        "deps-audit": {
          "cadence": "weekly",
          "day": "Friday",
          "run": "scripts/deps-audit.sh",
          "timeoutMinutes": 15
        }
      }
    }
  }
}
```

The repository's explicit scheduled caller then passes only the group:

```yaml
with:
  schedule-group: day
  mode: apply
```

Run `opencode-ci schedule plan --group day --at 2026-12-21` locally to inspect a
plan, and `opencode-ci schedule lint` to validate the config without running
anything. `task: daily` remains an alias for `schedule-group: day` for one
release.

## Example

See [`examples/opencode-ci.json`](../examples/opencode-ci.json). A minimal
file that changes only the monthly hard cap:

```json
{
  "$schema": "https://raw.githubusercontent.com/Cairnstew-Projects/opencode-ci/main/schema/opencode-ci.schema.json",
  "gate": {
    "windows": {
      "monthly": { "soft": 70, "hard": 88 }
    }
  }
}
```

Nested objects merge with defaults, so the rolling and weekly thresholds above
remain at `70/85` and `75/90`. A provided `windows.monthly` object replaces that
window's value wholesale; include both `soft` and `hard` if you set it.
