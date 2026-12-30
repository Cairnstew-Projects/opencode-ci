# Default builtins setup

One reusable workflow, `.github/workflows/opencode-defaults.yml`, wires every
opencode-ci builtin. A repository calls it for GitHub events and explicit
manual dispatch from its own event caller:

```yaml
on:
  issues: { types: [opened, reopened, labeled, closed] }
  pull_request: { types: [opened, synchronize, reopened, ready_for_review] }
  push: { branches: [main] }
  workflow_dispatch:
    inputs:
      task: { type: string, description: "Task to run (see defaults.md)", default: gate }
      mode: { type: choice, options: [plan, apply, review, fix], default: plan }

permissions:
  contents: write
  pull-requests: write
  issues: write
  actions: write
  id-token: write

jobs:
  opencode:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@main
    secrets: inherit
    with:
      enable-implement: true
      enable-gate-on-push: true
      implement-template: feature
      oidc-client-id: sk_...
      setup: |
        uv sync --locked --group dev
      checks: |
        uv run ruff check src/ tests/
        uv run python -m pytest -m "not live"
      task: ${{ inputs.task }}
      mode: ${{ inputs.mode }}
```

A complete event caller is [`examples/repo-defaults.yml`](../examples/repo-defaults.yml).
The caller declares the events because GitHub requires it; every action's steps
live in opencode-ci. Keep `workflow_dispatch.inputs.task` a plain `string`
(not a fixed `choice` list): the router validates the task name against the
central list in `opencode-defaults.yml`, so adding a task in opencode-ci does
not require editing every repository's caller. An unknown task fails the
`plan` job with an error annotation instead of running no jobs silently.

## Explicit scheduled work

`opencode-defaults.yml` never accepts cron strings, matches
`github.event.schedule`, or derives behaviour from a schedule event. Productive
model work on a timer lives in a separate, purpose-named workflow file with a
visible `on.schedule`. That file calls the same router with an explicit
`schedule-group` and `mode: apply` inputs. The router's `plan` job runs
`opencode-ci schedule plan --group <name>`, which resolves built-in cadence
(`implement`/`harden`/`docs`) plus any repository overrides and extensions from
`.opencode-ci.json` (`schedules.<group>`). `task: daily` remains a compatibility
alias for `schedule-group: day`.

```yaml
name: opencode scheduled

on:
  schedule:
    - cron: "23 19 * * *"
  workflow_dispatch:

permissions:
  contents: write
  pull-requests: write
  issues: write
  actions: write
  id-token: write

concurrency:
  group: opencode-scheduled
  cancel-in-progress: false

jobs:
  opencode:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@main
    secrets: inherit
    with:
      schedule-group: day
      mode: apply
      enable-implement: true
      implement-template: feature
      oidc-client-id: sk_...
      setup: |
        uv sync --locked --group dev
      checks: |
        uv run ruff check src/ tests/
        uv run python -m pytest -m "not live"
```

[`examples/repo-scheduled.yml`](../examples/repo-scheduled.yml) is the complete
example. Add it only if the repository wants scheduled model work; an event-only
repository omits it. The schedule is owned and visible in the repository that
wants it and must be listed in the runbook allowlist. Cadence overrides and
extensions (`schedules.<group>`) live in `.opencode-ci.json`; see
[`configuration.md`](configuration.md#schedules) for the full reference. The
default `day` group runs `implement` (every invocation), `harden` (anchored
every other day), `docs` (weekly on Monday unless overridden), and `slop`
(weekly on Wednesday unless overridden; see [`slop.md`](slop.md)).

## What runs when

| Trigger | Builtin / action |
|---|---|
| `issues` opened/reopened/labeled | `issue-fix` in `fix` mode for trusted human authors and bot authors (`issue.user.type == "Bot"`); `OPENCODE_ISSUE_AUTOFIX=false` selects read-only `review`; `opencode-fix` label selects `fix`; guarded by per-failure attempt cap, 24h cap, red-merge breaker and `OPENCODE_AUTOFIX_ENABLED`/`OPENCODE_CI_PAUSED` (`autofix.md`) |
| `issues` closed/reopened | the publisher workflow (`opencode-upstream-publish.yml`) dispatches `upstream.issue.changed` via repo-connect; subscriber receiver workflows apply the outcome locally (the defaults caller itself only runs `issue-fix` on reopened) |
| `release` published | the publisher workflow (`opencode-release-publish.yml`) dispatches `repo.released` via repo-connect; subscriber digest receivers append locally |
| `pull_request` | `pr-review-fix` (same-repo, non-draft PRs by trusted authors or third-party bots; autofix-guarded with per-PR attempts/daily cap/breaker, `needs-human` skip; merges only when PR checks are green, then verifies post-merge CI) |
| `push` to default branch | `pr-sync` when `enable-pr-sync: true` (the default): finds eligible conflicting open PRs, merges the base into the PR branch deterministically, and only on a real conflict runs one guarded `resolve-conflicts` model pass after the caller's checks; skipped for protected-path conflicts, `needs-human`/breaker PRs, and kill switches (`autofix.md`) |
| `push` to main | `gate` when `enable-gate-on-push: true` (budget check, no model spend) |
| `push` / `pull_request` | `smartci` when `enable-smartci: true` (the default): deterministic, model-free, auto-selected test probes for the detected stacks; see [`smartci.md`](smartci.md) |
| explicit `schedule-group: <group>` (or legacy `task: daily`) | `schedule plan` resolves `implement` (if enabled), `harden`→`verify` (anchored every-other-day cadence), `docs` (weekly on the configured `day`), `slop` (deterministic scan → `slop-review` or `deslop`→`verify`, weekly on the configured `day`), and any due extensions from `.opencode-ci.json`. The scheduled caller passes `mode: apply`; no mode is inferred from the event name |
| explicit `workflow_dispatch` task | `issue-fix`, `triage`, `pr-review`, `pr-sync`, `review`, `implement`, `harden`, `docs`, `slop`, `smartci`, `failures`, `ci-review`, `fix-ci`, `gate` |
| `repository_dispatch` | subscriber receiver workflows (`upstream-receive.yml`, `release-digest.yml`) call `upstream receive` / `upstream digest receive` locally |

`triage`, `review`, and `fix-ci` are explicit manual tasks:

```bash
gh workflow run opencode-ci.yml -f task=triage -f issue-number=42
gh workflow run opencode-ci.yml -f task=review -f pr-base=main
gh workflow run opencode-ci.yml -f task=fix-ci -f run-id=123456789
```

`triage` comments the read-only classification on the issue; `review` diffs the
current branch against `pr-base`; `fix-ci` fetches the failed run's logs with
`gh run view --log-failed`.

## Customising

- **Enable/disable a feature**: the `enable-*` inputs (`enable-issue`,
  `enable-pr-review`, `enable-pr-sync`, `enable-implement`, `enable-harden`,
  `enable-docs`, `enable-slop`, `enable-smartci`, `enable-failures`,
  `enable-gate-on-push`). For scheduled groups,
  `schedules.<group>.actions.<name>.enabled` can also disable a built-in (and a
  workflow `enable-*: false` always wins). `enable-notify`,
  `enable-broadcast`, `enable-backfill`, `enable-watch`, `enable-sweep`,
  `daily-cron`, `watch-cron`, `sweep-cron`, and `upstream-tag` are accepted as
  deprecated no-op inputs for one release so existing callers do not fail at
  workflow-call time; new callers must omit them.
- **Override a template**: pass a name to `*-template` (for example
  `implement-template: feature` uses the repo's `prompts/feature.md`), or add
  `prompts/<name>.md` locally — local templates shadow builtins automatically.
  `slop-template` overrides the fixer (`deslop`) and `slop-review-template`
  overrides the read-only review (`slop-review`); `pr-sync-template` overrides
  the conflict resolver (`resolve-conflicts`). Scheduled groups can also set
  `template` under `schedules.<group>.actions.<name>`; an explicit workflow
  input wins.
- **Override a whole action**: set its `enable-*` flag to `false` (or disable it
  in `schedules.<group>.actions`) and add a local workflow. Only that action is
  replaced.
- **Extend a schedule group**: add entries to `schedules.<group>.extend` in
  `.opencode-ci.json`. Each entry has `run` (a shell command in the caller
  checkout), an optional `cadence`/`day`/`anchor`, `enabled`, and
  `timeoutMinutes`. The plan emits them as a matrix job in the same scheduled
  run. Use a sibling job in the explicit scheduled workflow if you need an
  arbitrary reusable workflow rather than a shell command.
- **Repo setup and checks**: `setup-python`, `setup-uv`, `setup`, `checks` are
  run around every model job. `context` feeds `implement`/`harden`/`docs`/`slop`
  (the slop workflow appends its deterministic scan digest to `context`). A
  listed context file that does not exist is skipped with a warning instead of
  failing the run, so a shared caller context list is safe when one repo does
  not have every file; the central health report warns about missing entries so
  callers can still be cleaned up.
- **PR paths**: `add-paths` lists the paths a generated PR may include;
  protected paths (`.github/`, `.opencode-ci.json`, `prompts/`,
  `opencode.json`) are always restored before a commit. A sweep-filed
  ci-failure may patch the single non-automation workflow file it names;
  `opencode-*.yml` and `upstream-*.yml` automation workflows stay protected.
- **Credentials**: `oidc-client-id` and `pr-oidc-client-id` (plus
  `pr-environment`) match each repository's Console credentials.
- **Emergency pause**: set repository variable `OPENCODE_CI_PAUSED=true` to
  stop every defaults-routed job without editing workflows; set
  `OPENCODE_AUTOFIX_ENABLED=false` to stop automatic issue/PR/scheduled
  generator paths (manual `workflow_dispatch` remains available unless paused).
  The control
  repository's explicit `opencode-health.yml` reports paused repos, open
  failure/needs-human issues, stale automation PRs, and missing variables;
  `opencode-janitor.yml` separately closes stale/conflicting automation PRs and
  merges green Dependabot updates.
- **Version pin**: the reusable workflows reference `@main` while the feature
  is unreleased; change to a tested tag on rollout.
- **Operations**: see [`runbook.md`](runbook.md) for the kill switch, App/OIDC
  rotation, rollback, canary, allowed explicit schedules, and protection checks.

## Watchers and upstream events

`upstream-watch.yml` is a manual fallback poller; it is not a defaults job and
declares no schedule of its own (it accepts manual `workflow_dispatch` or an
explicit repository-owned scheduled caller). Event-driven receiver workflows
(`examples/upstream-receive.yml` and `examples/release-digest.yml`) are the
primary path for owner-controlled upstreams and releases. If a repository needs
a scheduled poll fallback for a third-party upstream, it must add a clearly
named workflow with its own `on.schedule`, documented as an explicit exception.
Central proposal filing is a manual `opencode-upstream-sweep.yml` maintenance
workflow in the control repository, not a 30-minute poller. See
[`upstream.md`](upstream.md).

## Loop safety

The defaults call the same loop-safe primitives as before: the failure sweep
never dispatches, the sweep's own workflow is excluded, comment caps escalate to
`needs-human`, and the issue workflow still pauses on open upstream links. The
caller's `concurrency` group serialises overlapping runs, and an explicitly
scheduled failure workflow keeps its own concurrency guard. `failures` and
`ci-review` are no longer part of any hidden daily route; each repository opts
into a failure workflow explicitly ([`failures.md`](failures.md)).
