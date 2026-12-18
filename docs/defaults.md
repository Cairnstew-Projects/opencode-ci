# Default builtins setup

One reusable workflow, `.github/workflows/opencode-defaults.yml`, wires every
opencode-ci builtin and watcher. A repository calls it once from its own
workflow:

```yaml
on:
  issues: { types: [opened, reopened, labeled, closed] }
  pull_request: { types: [opened, synchronize, reopened, ready_for_review] }
  push: { branches: [main] }
  release: { types: [published] }
  schedule:
    - cron: "23 19 * * *"   # daily
    - cron: "29 19 * * *"   # sparse reconciliation poll
  workflow_dispatch:
    inputs: { task: { type: choice, options: [gate, issue-fix, triage, pr-review, review, implement, harden, docs, failures, ci-review, fix-ci, upstream-watch, upstream-notify, upstream-backfill, upstream-broadcast, upstream-sweep], default: gate }, upstream-tag: { type: string, default: "" } }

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
      daily-cron: "23 19 * * *"
      watch-cron: "29 19 * * *"
      # sweep-cron: "3,33 * * * *"   # control repository only, with enable-sweep: true
      enable-implement: true
      enable-sweep: false
      implement-template: feature
      oidc-client-id: sk_...
      setup: |
        uv sync --locked --group dev
      checks: |
        uv run ruff check src/ tests/
        uv run python -m pytest -m "not live"
      docs-day: Tuesday
      task: ${{ inputs.task }}
      upstream-tag: ${{ inputs.upstream-tag }}
```

A complete caller is [`examples/repo-defaults.yml`](../examples/repo-defaults.yml).
The caller declares the events because GitHub requires it; every action's steps
live in opencode-ci.

## What runs when

| Trigger | Builtin / action |
|---|---|
| `issues` opened/reopened | `issue-fix` in `review` mode (read-only triage); `OPENCODE_ISSUE_AUTOFIX=true` selects `fix` |
| `issues` labeled `opencode-fix` | `issue-fix` in `fix` mode |
| `issues` closed | upstream notifier (`upstream-notify`): apply the closed upstream issue's outcome to downstream dependents; never `issue-fix` |
| `issues` reopened | `upstream-notify` flips resolved dependents back to pending (and `issue-fix` runs as before) |
| `release` published | `upstream-broadcast`: append a deduped release note to subscriber digest issues when `enable-broadcast: true` |
| `pull_request` | `pr-review-fix` (same-repo, non-draft PRs; reviews, fixes, merges when clean) |
| `schedule` = `daily-cron` | `implement` (if enabled), `harden`→`verify` (every other day or per cadence), `docs` (weekly, `docs-day`), `failures` sweep + `ci-review` (budget-gated) |
| `schedule` = `watch-cron` | sparse reconciliation poll (`upstream-watch`); owned closes/reopens are event-driven |
| `schedule` = `sweep-cron` | `upstream sweep` only when `enable-sweep: true` (control repository only; requires the App token) |
| `push` to main | `gate` when `enable-gate-on-push: true` (budget check, no model spend) |
| `workflow_dispatch` | any task: `issue-fix`, `triage`, `pr-review`, `review`, `implement`, `harden`, `docs`, `failures`, `ci-review`, `fix-ci`, `upstream-watch`, `upstream-notify`, `upstream-backfill`, `upstream-broadcast`, `upstream-sweep`, `gate` |

The plan job reads `github.event.schedule` and compares it with the
`daily-cron`/`watch-cron`/`sweep-cron` inputs, so the crons are routed
deterministically. A repository without `sweep-cron` (and `enable-sweep: false`)
does not run sweep even if the watch cron fires. `harden` keeps its own anchored
every-other-day cadence; `docs` runs on `docs-day` (weekly by default).

## Customising

- **Enable/disable a feature**: the `enable-*` inputs (`enable-issue`,
  `enable-pr-review`, `enable-implement`, `enable-harden`, `enable-docs`,
  `enable-failures`, `enable-watch`, `enable-notify`, `enable-broadcast`,
  `enable-backfill`, `enable-sweep`, `enable-gate-on-push`).
  `enable-sweep` requires the control repository's App token and is off by
  default; callers without it leave it `false` and omit `sweep-cron`.
- **Override a template**: pass a name to `*-template` (for example
  `implement-template: feature` uses the repo's `prompts/feature.md`), or add
  `prompts/<name>.md` locally — local templates shadow builtins automatically.
- **Override a whole action**: set its `enable-*` flag to `false` and add a
  local workflow. Only that action is replaced.
- **Repo setup and checks**: `setup-python`, `setup-uv`, `setup`, `checks` are
  run around every model job. `context` feeds `implement`/`harden`/`docs`.
- **PR paths**: `add-paths` lists the paths a generated PR may include;
  protected paths (`.github/`, `.opencode-ci.json`, `prompts/`,
  `opencode.json`) are always restored before a commit.
- **Credentials**: `oidc-client-id` and `pr-oidc-client-id` (plus
  `pr-environment`) match each repository's Console credentials.
- **Emergency pause**: set repository variable `OPENCODE_CI_PAUSED=true` to
  stop every defaults-routed job without editing workflows. The central
  `opencode-health.yml` workflow in `opencode-ci` reports paused repos, open
  failure/needs-human issues, stale automation PRs, and missing variables, and
  runs a PR janitor that closes stale/conflicting automation PRs and merges
  green Dependabot updates.
- **Pin the version**: the reusable workflows reference `@main` while the
  feature is unreleased; change to a release tag once published.
- **Operations**: see [`runbook.md`](runbook.md) for the kill switch, App/OIDC
  rotation, rollback, canary, and protection checks.

## Spread schedules

The seven repositories use distinct minute/hour slots so scheduled model work
and watchers do not collide:

| Repo | Daily cron (UTC) | Watch cron (UTC, sparse reconcile) | Sweep cron (UTC) | Docs day | Harden anchor |
|---|---|---|---|---|---|
| `Cairnstew-Projects/opencode-ci` | `11 18 * * *` | `17 18 * * *` | `3,33 * * * *` | Monday | 2026-12-11 |
| `Cairnstew-Projects/tickerkit` | `23 19 * * *` | `29 19 * * *` | — | Tuesday | 2026-12-11 |
| `Cairnstew-Projects/ticker-ml` | `37 20 * * *` | `43 20 * * *` | — | Wednesday | 2026-12-12 |
| `Cairnstew-Projects/ticker-news-signals` | `49 21 * * *` | `55 21 * * *` | — | Thursday | 2026-12-13 |
| `Cairnstew-Projects/researcher-python` | `3 23 * * *` | `9 23 * * *` | — | Friday | 2026-12-14 |
| `Cairnstew-Projects/Cairnstew-Projects.github.io` | `17 22 * * *` | `23 22 * * *` | — | Saturday | 2026-12-15 |
| `Cairnstew-Projects/paper-handler` | `7 0 * * *` | `13 0 * * *` | — | Sunday | 2026-12-16 |

`opencode-ci` has `enable-implement: false` (no feature/implement runs); the
other six enable it. Only `opencode-ci` sets `enable-sweep: true` because it
holds the App installation token.

The central `network.yml` fan-out and `upstream-watch.yml` schedule are no
longer scheduled in `opencode-ci`: per-repository defaults own the schedules,
and the central network remains available as a manual dispatch tool. That
removes the duplicate implement/harden runs the network and the per-repo
workflows were both doing.

## Dispatch-only builtins

`triage`, `review`, and `fix-ci` are not event- or schedule-driven:

```bash
gh workflow run opencode-ci.yml -f task=triage -f issue-number=42
gh workflow run opencode-ci.yml -f task=review -f pr-base=main
gh workflow run opencode-ci.yml -f task=fix-ci -f run-id=123456789
```

`triage` comments the read-only classification on the issue; `review` diffs the
current branch against `pr-base`; `fix-ci` fetches the failed run's logs with
`gh run view --log-failed`.

## Loop safety

The defaults call the same loop-safe primitives as before: the failure sweep
never dispatches, the sweep's own workflow is excluded, comment caps escalate to
`needs-human`, and the issue workflow still pauses on open upstream links. The
caller's `concurrency` group serialises overlapping runs, and the failure sweep
keeps its own concurrency guard.
