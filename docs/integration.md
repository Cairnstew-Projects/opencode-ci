# Using opencode-ci in another project

This is the end-to-end setup for a repository that is **not** `opencode-ci`
itself. There are three integration levels; pick the smallest one that solves
your problem.

| Level | Use when | What you add |
|---|---|---|
| **A. Gate only** | You already run an agent some other way and only want the budget check. | One action step. |
| **B. Action directly** | You need a diff, custom context, a PR comment, or a commit. | The action plus ordinary workflow steps around it. |
| **C. Reusable workflow** | You want the least YAML and no extra steps. | One `uses:` job. |
| **C+. Default builtins** | You want every opencode-ci builtin and watcher, customised through inputs. | One `uses:` call to `opencode-defaults.yml` in `opencode-ci.yml` (add explicit `opencode-scheduled.yml` if scheduled work is wanted). See [`defaults.md`](defaults.md). |

> **Scope:** the gate reads the **OpenCode Go** usage endpoint
> (`https://opencode.ai/zen/go/v1/usage`). It protects an OpenCode Go
> subscription. If the target project uses a different provider, the model
> chain's caps have no usage data; run with `--no-gate` and an explicit
> `model`, or do not use the gate there.

---

## 1. Prerequisites

- A project with a GitHub Actions workflow.
- An OpenCode Go credential, one of:
  - **OIDC** (recommended): a Console credential scoped to a GitHub
    environment (for example `production`). The job must declare that
    environment and request `id-token: write`.
  - **API key**: a repository or environment secret, for example
    `OPENCODE_API_KEY`.
- For `run`, nothing else: the action builds the CLI and installs
  `@opencode/cli` itself.

---

## 2. Gate only (cheapest)

Add this to `.github/workflows/opencode-budget.yml`:

```yaml
name: opencode gate

on:
  push:
    branches: [main]
  workflow_dispatch:

permissions:
  contents: read
  id-token: write          # OIDC; omit and use a secret instead

jobs:
  gate:
    environment: production # must match the OIDC credential
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7

      - uses: Cairnstew-Projects/opencode-ci@v0.3.0
        id: gate
        with:
          command: gate
          oidc: true
          exit-on: never   # report, do not fail; branch on should_run

      - name: Skip paid work when the budget is tight
        if: steps.gate.outputs.should_run != 'true'
        run: echo "Skipping: ${{ steps.gate.outputs.reason }}"
```

`exit-on: never` turns the gate into a data step. The outputs are:

| Output | Meaning |
|---|---|
| `decision` | `allow`, `warn`, or `block` |
| `should_run` | `true` unless blocked |
| `reason` | first warning/block reason |
| `rolling_percent`, `weekly_percent`, `monthly_percent` | current usage |
| `monthly_pace_cap`, `monthly_pace_elapsed` | pace guard, when active |
| `daily_spent`, `daily_cap` | only when the ledger is enabled |

If you want a blocked gate to fail the required check directly, use
`exit-on: block` and drop the `if:` step.

**PRs cannot use the `production` environment credential.** Restrict the
environment to `main` and `v*` tags, and use a repo-scoped key for PR jobs (or a
separate low-budget environment/credential). On a PR, swap the auth block for:

```yaml
permissions:
  contents: read

jobs:
  gate:
    runs-on: ubuntu-latest
    steps:
      # ...
      - uses: Cairnstew-Projects/opencode-ci@v0.3.0
        with:
          command: gate
          oidc: false
          opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}
          exit-on: never
```

---

## 3. Action directly (run an agent)

The action is a normal composite action; put ordinary steps around it.

```yaml
name: opencode review

on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]

permissions:
  contents: read
  pull-requests: write

jobs:
  review:
    if: >-
      github.event.pull_request.draft == false &&
      github.event.pull_request.head.repo.full_name == github.repository
    runs-on: ubuntu-latest
    timeout-minutes: 45
    steps:
      - uses: actions/checkout@v7
        with:
          fetch-depth: 0

      - name: Gate
        id: gate
        uses: Cairnstew-Projects/opencode-ci@v0.3.0
        with:
          command: gate
          oidc: false
          opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}
          exit-on: never

      - name: Build diff
        if: steps.gate.outputs.should_run == 'true'
        run: git diff --no-color "origin/${{ github.base_ref }}...HEAD" > pr.diff

      - name: Review
        id: review
        if: steps.gate.outputs.should_run == 'true'
        uses: Cairnstew-Projects/opencode-ci@v0.3.0
        with:
          command: run
          prompt-template: review      # built-in; no prompts/ needed
          diff: pr.diff
          model: opencode-go/deepseek-v4.1-flash
          artifacts-dir: .opencode-ci/review
          timeout: 30m
          oidc: false
          opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}

      - name: Post comment
        if: steps.review.outputs.response_file != ''
        env:
          GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
        run: |
          gh pr comment "${{ github.event.pull_request.number }}" \
            --body-file "${{ steps.review.outputs.response_file }}"
```

Key points:

- The gate runs in its own step. If it blocks, the run step is skipped.
- `diff:` injects a diff without sending the whole repository.
- `response_file` is the captured assistant text (`response.md` inside
  `run_dir`).
- The action uploads `.opencode-ci` automatically. Set
  `upload-artifacts: false` if the artifacts are sensitive.
- `install-opencode: false` if the runner already has `opencode`;
  `setup-go: false` if Go is already installed.

### Review a PR and fix blockers

`pr-review-fix` folds review and repair into one run. It reports findings by
severity, fixes `blocker`/`major` issues in place with the smallest change, and
returns `## Verdict`, `## Findings`, `## Changes`, and `## Verification`. It
makes no edits when the diff is sound, so the same template works for a
read-only `mode=review` job.

[`examples/pr-review-fix.yml`](../examples/pr-review-fix.yml) is the complete
wiring: gate, diff, run in `fix` mode, commit any changes back to the PR head
branch, and update a single review comment in place. Two constraints matter:

- Same-repository, non-draft PRs only. A fork PR gets neither secrets nor a
  writable token, so the example excludes it.
- The push uses `GITHUB_TOKEN`, which does not start another workflow. There is
  no review loop, but CI does not re-run on the fix commit. Push with a GitHub
  App token or a fine-grained PAT when that commit must be checked.

### Triage an issue, fix it, and settle it

`issue-fix` reads one issue, classifies it `actionable`/`needs-info`/`invalid`,
and in `fix` mode implements only the actionable case. The first output line is a
machine-readable `VERDICT:` so a workflow can branch on it, and the prompt
treats the issue body as untrusted data rather than instructions.

[`examples/issue-fix.yml`](../examples/issue-fix.yml) drives the issue to a final
state without a human in the loop:

| Verdict | What the workflow does |
|---|---|
| `actionable` | push `opencode/issue-<n>`, open a pull request with `Fixes #<n>`, merge it, close the issue as `completed` |
| `invalid` | close as `not planned` |
| `needs-info` | comment with what is missing; leave the issue open |

Triggers: `issues: opened|reopened` for full `fix` mode on trusted human and
bot-authored issues, the `opencode-fix` label for `fix` mode, and the
repository variable `OPENCODE_ISSUE_AUTOFIX=false` to restore read-only
`review`. Automatic runs are bounded by per-failure attempt caps, a rolling 24h
cap, a consecutive-red-merge breaker, CI-green merge/close gates, and the
`OPENCODE_AUTOFIX_ENABLED` kill switch; see [`autofix.md`](autofix.md).

Opening a pull request is not enough to close an issue: GitHub applies
`Fixes #<n>` only when the pull request is merged into the default branch, so the
workflow merges it itself. That merge uses `GITHUB_TOKEN`, which starts no
workflow for the fix branch or the bot-created pull request, so required status
checks cannot gate it. Set `OPENCODE_ISSUE_AUTOMERGE=false` on a protected
`main`, or push and merge with a GitHub App token or fine-grained PAT so the
normal checks run first.

The issue body is passed with `context`, not `vars`: the `vars` input is
newline-separated, so a multi-line value would be split into invalid
`--var` arguments.

PR review and the PR-generating workflows use the same autofix guard state and
circuit breaker as issues. Review runs guard on `pr-<number>` before the paid
step, skip PRs labelled `needs-human` or `opencode-autofix-breaker`, wait for
green PR checks before merging, verify post-merge CI, and record green/red merge
outcomes; see [`autofix.md`](autofix.md).

### Report and track upstream issues

`issue-fix` can report a defect whose root cause lives in another repository.
The model writes `upstream.json`; deterministic Go code validates it and files
an issue only in repositories covered by the GitHub App and the
`upstream.owners`/`repos` allowlist. Everything else is recorded as a proposal
on the source issue.

- Setup and the fresh-project checklist: [`upstream.md`](upstream.md).
- Filing and linking: `examples/issue-fix.yml` (the "Publish upstream findings"
  step, pinned to `Cairnstew-Projects/opencode-ci/upstream@vX`).
- Event-driven tracking and restarting: the publisher workflow in the upstream
  repository dispatches `upstream.issue.changed` via repo-connect, and each
  subscriber copies `examples/upstream-receive.yml` (calling `opencode-ci
  upstream receive`) to handle closes/reopens locally. `examples/release-digest.yml`
  appends `repo.released` updates to the local digest. The reusable
  `examples/upstream-watch.yml` manual poll remains the third-party/missed
  event fallback (no schedule). Plus `examples/upstream-setup.yml` for labels
  and diagnostics.
- Commands: `opencode-ci upstream file|poll|receive|digest receive|status|init|doctor`.

Cross-repository writes require `Issues: Read and write` on the App installation
and two values in the consumer repository: `OPENCODE_CI_APP_PRIVATE_KEY` (secret)
and `OPENCODE_CI_APP_ID` (variable). The App token is step-scoped; it is never
written to `GITHUB_ENV`. The source issue keeps one tracking comment and one
`upstream:*` label; there is no committed ledger.

### Full action inputs

See [`action.yml`](../action.yml). The most useful ones:

| Input | Default | Notes |
|---|---|---|
| `command` | `run` | `run`, `gate`, or `usage`. |
| `prompt` / `prompt-file` / `prompt-template` | — | Use exactly one. |
| `prompt-dir` | `prompts` | Local template directory. |
| `vars` | — | Newline-separated `key=value` template variables. |
| `context` | — | Newline-separated files to inject. Missing files are skipped with a warning. |
| `diff` | — | Path to a diff file. |
| `max-context-bytes` | config | Per-file truncation. |
| `model` / `agent` | chain / `build` | Explicit overrides. |
| `config` | discovered | `.opencode-ci.json` path. |
| `timeout` | config (`45m`) | Wall-clock limit. |
| `exit-on` | `block` | `block`, `warn`, or `never`. |
| `fail-on-warn` | `false` | Exit 10 on a warning. |
| `oidc` | `false` | Exchange OIDC for a 1-hour token. |
| `oidc-client-id` | built-in | The Console credential id. |
| `opencode-api-key` | — | Stored-key alternative. |
| `install-opencode` | `true` | `npm install -g @opencode/cli`. |
| `opencode-version` | `2.5.1` | Pinned for reproducibility; set `latest` to opt out. |
| `upload-artifacts` | `true` | Upload `.opencode-ci`. |

---

## 4. Reusable workflow (least YAML)

For the complete built-in set — issue triage/fix, PR review, implement, harden,
docs, explicit failures/ci-review, gate — call
`Cairnstew-Projects/opencode-ci/.github/workflows/opencode-defaults.yml@<tag>`
once from an event caller. Scheduled productive work, if wanted, is a separate
explicit repository-owned workflow with a visible `on.schedule` calling the
router with `schedule-group: day` and `mode: apply`; group overrides and
extensions live in `.opencode-ci.json`. See
[`defaults.md`](defaults.md), [`configuration.md`](configuration.md#schedules),
[`examples/repo-defaults.yml`](../examples/repo-defaults.yml), and
[`examples/repo-scheduled.yml`](../examples/repo-scheduled.yml).

Use the single-purpose `opencode.yml` reusable below when you do **not** need
extra steps (no diff generation, no comment) and only want one ad-hoc run.

```yaml
name: opencode

on:
  workflow_dispatch:
    inputs:
      prompt:
        type: string
        default: "Summarise the open TODOs in this repository."

permissions:
  contents: read
  id-token: write

jobs:
  opencode:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode.yml@v0.2.4
    with:
      command: run
      prompt: ${{ inputs.prompt }}
      prompt-template: ""
      environment: production
      timeout: 30m
      # oidc: true is the default
    # secrets: inherit   # only when using opencode-api-key
```

Inputs include `command`, `prompt*`, `vars`, `context`, `diff`, `model`,
`agent`, `config`, `artifacts-dir`, `timeout`, `exit-on`, `fail-on-warn`,
`oidc`, `oidc-client-id`, `oidc-audience`, `environment`, `runs-on`,
`timeout-minutes`, `install-opencode`, `opencode-version`, `setup-go`,
`go-version`, `extra-args`, `upload-artifacts`, `artifact-name`.

For diff-based review, use the action directly (§3): a reusable-workflow call
cannot add a "build diff" step before the called workflow.

Event fan-out across repositories is now repo-connect pub/sub driven
(`repo-connect.toml`) with local receivers; see [`upstream.md`](upstream.md)
and [`new-repository.md`](new-repository.md).

---

## 5. Auth: OIDC vs secret

Entitlement and scope requirements are in
[`credentials.md`](credentials.md). Read that first if you are unsure whether a
key can read usage or use a model.

### OIDC (recommended)

```yaml
permissions:
  id-token: write
  contents: read

jobs:
  job:
    environment: production   # must match the credential's environment
```

The Console credential is environment-scoped. The action exchanges a GitHub
OIDC token for a one-hour OpenCode access token, masks it, and exports it as
`OPENCODE_API_KEY`. Nothing long-lived is stored.

If you create a credential with a different id, pass `oidc-client-id`. If your
credential uses a different environment name, set `environment:` (and the
reusable workflow's `environment` input) to it.

> Runs longer than one hour outlive the token. The default run timeout is 45m;
> for longer jobs use a stored key instead.

### Protect the environment

An environment-scoped credential is only as strong as the environment's
deployment branch policy. Restrict `production` to `main` and release tags so a
PR branch or fork cannot use it:

```bash
gh api --method PUT repos/OWNER/REPO/environments/production --input - <<'JSON'
{
  "can_admins_bypass": false,
  "deployment_branch_policy": {
    "protected_branches": false,
    "custom_branch_policies": true
  }
}
JSON

gh api --method POST repos/OWNER/REPO/environments/production/deployment-branch-policies \
  --input - <<'JSON'
{ "name": "main", "type": "branch" }
JSON

gh api --method POST repos/OWNER/REPO/environments/production/deployment-branch-policies \
  --input - <<'JSON'
{ "name": "v*", "type": "tag" }
JSON
```

The same restriction applies to environment secrets: a PR job cannot read them.
That is the point. Use a repo-scoped key (with a fork guard) or a separate
low-budget environment for PR work.

### Stored key

```bash
# repository scope: every ref can use it (except fork PRs)
gh secret set OPENCODE_API_KEY --repo OWNER/REPO

# environment scope: only jobs with `environment: production`
gh secret set OPENCODE_API_KEY --repo OWNER/REPO --env production
```

```yaml
- uses: Cairnstew-Projects/opencode-ci@v0.3.0
  with:
    command: gate
    oidc: false
    opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}
```

If both OIDC and a key are supplied, OIDC is tried first; a failed exchange
falls back to the key.

### Fork PRs

Fork pull requests do not receive repository secrets or environment secrets, and
OIDC is restricted the same way. Gate on `push`/tags, on same-repo PRs
(`github.event.pull_request.head.repo.full_name == github.repository`), or use
`pull_request_target` only with a carefully reviewed checkout.

---

## 6. Configure the budget policy

Commit `.opencode-ci.json` at the repo root (or `.github/opencode-ci.json`).
Everything is optional; omitted fields keep the defaults.

Minimal, conservative setup:

```json
{
  "$schema": "https://raw.githubusercontent.com/Cairnstew-Projects/opencode-ci/main/schema/opencode-ci.schema.json",
  "gate": {
    "onUsageError": "block",
    "windows": {
      "rolling": { "soft": 70, "hard": 85 },
      "weekly": { "soft": 75, "hard": 90 },
      "monthly": { "soft": 80, "hard": 95 }
    },
    "pace": { "enable": true, "window": "monthly", "floor": 5, "buffer": 10 }
  },
  "chains": {
    "default": [
      {
        "model": "opencode-go/deepseek-v4.1-flash",
        "maxWeeklyPercent": 80,
        "maxMonthlyPercent": 90,
        "pacing": { "enable": true, "mode": "budget" }
      },
      { "model": "opencode-go/longcat-2.5-preview-free" }
    ]
  },
  "run": { "timeout": "45m", "agent": "build" },
  "artifactsDir": ".opencode-ci"
}
```

To make the pace cap behave like a daily limit, set `gate.pace.buffer` to the
daily allowance in percentage points (for example `2`). Usage then cannot lead
the pro-rata monthly budget by more than 2pp.

See [`configuration.md`](configuration.md) for every field and
[`gate.md`](gate.md) for the decision procedure.

### Daily ledger (optional)

`opencode-ci run` records the monthly percentage points it consumed in
`.opencode-ci/ledger.jsonl`. `gate` can enforce a per-UTC-day cap from it:

```json
{ "gate": { "daily": { "enable": true, "soft": 3, "hard": 5 } } }
```

The ledger is ephemeral on GitHub-hosted runners unless you persist it:

```yaml
- uses: actions/cache/restore@v6
  with:
    path: .opencode-ci/ledger.jsonl
    key: opencode-ledger-${{ github.ref_name }}-${{ github.run_id }}
    restore-keys: opencode-ledger-${{ github.ref_name }}-

# ... gate + run ...

- uses: actions/cache/save@v6
  if: always()
  with:
    path: .opencode-ci/ledger.jsonl
    key: opencode-ledger-${{ github.ref_name }}-${{ github.run_id }}
```

Treat this as best-effort; the static caps and pace cap remain authoritative.

---

## 7. Prompt templates

Built-in templates work without adding files: `implement`, `review`,
`pr-review-fix`, `issue-fix`, `fix-ci`, `ci-review`, `triage`, `docs`, `harden`,
`verify`.

```yaml
with:
  prompt-template: implement
  vars: |
    request=${{ inputs.request }}
    acceptance=${{ inputs.acceptance }}
```

`harden` and `verify` chain: `harden` returns a handoff, then `verify` reads it
from the response artifact and runs the project's checkers.

```yaml
- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  with:
    command: run
    prompt-template: harden
    vars: |
      mode=apply
    artifacts-dir: .opencode-ci

- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  if: steps.harden.outputs.exit_code == '0'
  with:
    command: run
    prompt-template: verify
    vars: |
      mode=fix
    context: ${{ steps.harden.outputs.response_file }}
```

The explicit scheduled caller runs `harden` (`mode: apply`) on an anchored
every-other-day cadence and passes its response to `verify`, opening a PR for
review; manual dispatch still defaults to `plan`. See
[`examples/repo-scheduled.yml`](../examples/repo-scheduled.yml),
[`examples/harden-project.yml`](../examples/harden-project.yml), and
[`harden.md`](harden.md).

To customise, commit `prompts/<name>.md` in the target project and set
`prompt-dir` (default `prompts`). The action's `prompt-template` prefers a local
file, then the built-in. Scaffold one with `opencode-ci prompt new <name>`, and
see [`prompts.md`](prompts.md) for the authoring guide. Lint them locally:

```bash
nix run github:Cairnstew-Projects/opencode-ci -- prompt lint --strict prompts/
```

The built-ins use OpenCode's `build` and `plan` agents, which exist in every
project. If the target repo defines its own reviewer/planner agents, pass
`agent:` or `--agent`.

---

## 8. Local CLI and Nix

### Run without installing

```bash
nix run github:Cairnstew-Projects/opencode-ci -- usage
nix run github:Cairnstew-Projects/opencode-ci -- gate
nix run github:Cairnstew-Projects/opencode-ci -- run --prompt-template review --diff pr.diff
```

### Install

```bash
go install github.com/Cairnstew-Projects/opencode-ci/cmd/opencode-ci@latest
# or download a release archive
# https://github.com/Cairnstew-Projects/opencode-ci/releases
```

The CLI uses the same key resolution as the action: `--key`, `--key-file`,
`keyEnv`, then `~/.local/share/opencode/auth.json` (`opencode-go`). Local use
needs no extra setup if you already use OpenCode Go.

### Nix flake input

```nix
{
  inputs.opencode-ci.url = "github:Cairnstew-Projects/opencode-ci";

  outputs = { self, nixpkgs, opencode-ci, ... }:
    let system = "x86_64-linux";
    in {
      devShells.${system}.default = nixpkgs.legacyPackages.${system}.mkShell {
        packages = [ opencode-ci.packages.${system}.default ];
      };
    };
}
```

The package is also an overlay: `opencode-ci.overlays.default`.

---

## 9. Budget recipes

**Report but never fail:** `exit-on: never`, branch on `should_run`.

**Fail the required check on a hard cap:** `exit-on: block`.

**Warn only:** `exit-on: warn` (soft thresholds produce exit 10).

**Tight daily allowance:** `gate.pace.buffer = 2`.

**Pause unattended jobs:** run the gate first; if `should_run != 'true'`, exit 0
before the agent step. Scheduled jobs are where budgets silently disappear.

**Catch a runaway single run:** `gate.runDelta = { maxMonthlyPercent = 3,
action = "block" }` (exit 21).

---

## 10. Artifacts and outputs

Each run writes `.opencode-ci/runs/<UTC timestamp>/`:

| File | Contents |
|---|---|
| `prompt.md` | Fully rendered input. |
| `events.ndjson` | Raw `opencode run --format json` stream. |
| `response.md` | Assistant text, best-effort. |
| `gate.json` | Gate decision and reasons. |
| `usage-before.json` / `usage-after.json` | Usage snapshots. |
| `run.json` | Exit code, duration, session, tokens, cost. |
| `summary.md` | Markdown summary. |

Action outputs include `decision`, `should_run`, `exit_code`, `model`,
`session_id`, `monthly_percent`, `monthly_delta`, `run_dir`, and
`response_file`. Use `response_file` for PR comments; use `run_dir` for custom
artifact steps.

The `failures` command adds `found`, `truncated`, `created`, `updated`,
`escalated`, `closed`, and `skipped`, so a caller can branch on
`steps.collect.outputs.found != '0'` before spending on triage.

---

## 11. Troubleshooting

| Symptom | Cause / fix |
|---|---|
| `invalid_grant` from `/console/auth/oauth/token` | The job's `environment:` does not match the credential, `oidc-client-id` is wrong, or the GitHub identity is not linked at opencode.ai/console. The action prints the response body. |
| `usage: no API key found` | OIDC failed and no `opencode-api-key` was set, or the secret is environment-scoped and the job lacks `environment:`. |
| `decision: block` | A hard cap, pace cap, daily cap, or chain terminal blocked the run. Read `reason` / `gate.json`. |
| Gate passes but the run fails with 401/403 | The key is not an OpenCode Go key, the subscription is inactive, or the model id is not in the provider catalog. |
| `opencode: not found` | `install-opencode: false` but the runner has no `opencode`. |
| `go: command not found` | `setup-go: false` but the runner has no Go. |
| Scheduled jobs stop running | Check the gate summary; the monthly/weekly caps are likely exhausted. |
| Fork PR has no credentials | Expected. Secrets/OIDC are not available to fork PRs. |
| PR job fails with "environment not allowed" | The environment's branch policy restricts it to `main`/tags. Use a repo-scoped key for PRs or a separate environment. |
| Token expires mid-run | OIDC tokens last one hour; keep `timeout` under 60m or use a stored key. |

Exit codes: `0` allow, `10` warn (with fail-on-warn), `20` blocked, `21`
post-run delta exceeded, `30` usage unavailable with `onUsageError: block`,
`124` timeout.

---

## 12. Pin and upgrade

- Pin the action to a tag (`@v0.2.4`) or a commit SHA.
- Pin `opencode-version` if you need reproducible model-runner behavior.
- Updating the action is a normal dependency bump; the CLI and action version
  always match because the action builds the CLI from its own ref.

---

## Checklist

- [ ] `.opencode-ci.json` committed with thresholds and a chain.
- [ ] `permissions: contents: read` (+ `id-token: write` for OIDC).
- [ ] `environment: production` when using an environment-scoped credential.
- [ ] Environment restricted to `main` and release tags.
- [ ] PR jobs use a repo-scoped key or a separate environment, never the production credential.
- [ ] Gate step added; `should_run` guards the paid step.
- [ ] Prompt source chosen (built-in or `prompts/`); lint passes.
- [ ] Artifacts reviewed or `upload-artifacts: false`.
- [ ] Fork-PR policy decided.
- [ ] Action pinned to a tag/commit.
