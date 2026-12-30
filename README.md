# opencode-ci

**Budget-aware headless [OpenCode](https://opencode.ai) for CI.**

`opencode-ci` is a small Go CLI and GitHub Action that answers one question
before an agent spends your subscription: *is there budget left, and which model
should run?* It then runs `opencode run` headlessly with deterministic prompts,
captures every artifact, and reports usage back to the workflow.

It is a production extraction of the usage-gating and model-fallback work in
[`Cairnstew/nixos-config`](https://github.com/Cairnstew/nixos-config)
(`opencode-go-usage`, `opencode-model-select`, `model-select.jq`), reshaped for
repositories that do not run Nix.

---

## Why

Autonomous CI jobs are the easiest way to burn a monthly AI budget by accident:

- A retry loop can run dozens of agent turns before anyone notices.
- Scheduled jobs keep spending while you sleep.
- Free tiers stop being free exactly when the paid windows are exhausted.
- Every job invents its own prompt, so quality and cost drift.

`opencode-ci` makes the budget a **precondition**, not a postmortem:

```
usage API ──▶ gate ──▶ model chain ──▶ opencode run ──▶ artifacts + accounting
              │             │
              ├─ hard caps  └─ static + pace caps
              ├─ pace cap
              └─ optional daily ledger
```

---

## Quick start

### As a GitHub Action

```yaml
permissions:
  contents: read
  id-token: write          # required for OIDC credential exchange

jobs:
  gate:
    environment: production      # must match the OIDC credential's environment
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@v7
      - uses: Cairnstew-Projects/opencode-ci@v0.3.0
        id: gate
        with:
          command: gate
          oidc: true
          exit-on: never

      - if: steps.gate.outputs.should_run != 'true'
        run: echo "Budget is tight: ${{ steps.gate.outputs.reason }}"
```

To actually run an agent:

```yaml
- uses: Cairnstew-Projects/opencode-ci@v0.3.0
  id: run
  with:
    command: run
    prompt-template: review          # built-in, no prompts/ directory required
    diff: pr.diff
    artifacts-dir: .opencode-ci
    exit-on: block
    oidc: true

- run: cat "${{ steps.run.outputs.response_file }}"
```

Pin the action to a tag or commit for reproducible CI. `@main` is convenient
while iterating.

**Importing into another repository?** See
[`docs/integration.md`](docs/integration.md) for the step-by-step setup
(gate-only, action-direct with diffs/comments, reusable workflow, OIDC/secret
auth, ledger caching, and troubleshooting). To report and track issues in
owner-controlled upstream repositories with repo-connect event fan-out, start
with [`docs/upstream.md`](docs/upstream.md).

### Authentication: OIDC (recommended) vs a stored key

**OIDC** — `id-token: write` plus `oidc: true` lets the action exchange a
short-lived GitHub OIDC token for an OpenCode access token. Nothing long-lived
is stored, and the token is masked in logs. This is the default in the reusable
workflow. It requires the job to have:

```yaml
permissions:
  id-token: write
  contents: read
```

The Console credential is **environment-scoped**, so the job must declare the
same environment:

```yaml
jobs:
  gate:
    environment: production
```

The OIDC token carries an `environment` claim; without the matching claim the
Console rejects the exchange with `invalid_grant`. If you create a new
credential with a different id, pass `oidc-client-id`. The reusable workflow
defaults its `environment` input to `production`; override it if your
credential uses another name.

Restrict the environment to `main` and release tags (deployment branch policy).
PR jobs cannot use it by design; use a repo-scoped key or a separate
low-budget environment for PR work.

Full entitlement, scope, and workspace-isolation requirements:
[`docs/credentials.md`](docs/credentials.md).

**Stored key** — set repository secret `OPENCODE_API_KEY` and pass
`opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}` (or `oidc: false` with that
input). GitHub repository secrets are visible to every branch and tag. An
**environment** secret (for example `production`) is narrower, but the job must
declare it:

```yaml
jobs:
  gate:
    environment: production       # required for an environment-scoped secret
```

Environment deployment branch/tag rules then decide which refs may use it.
If the self-test job cannot see a `production` secret, either add
`environment: production` to that job or use OIDC and skip the secret entirely.

Fork pull requests receive neither repository secrets nor OIDC by default; gate
on a trusted event (or check
`github.event.pull_request.head.repo.full_name == github.repository`).

If OIDC fails with `invalid_grant`, check in this order:

1. the job declares the **same environment** as the credential
   (`environment: production`);
2. the `oidc-client-id` matches the credential id;
3. the GitHub identity is linked to the Console workspace at
   [opencode.ai/console](https://opencode.ai/console).

Otherwise pass `oidc: false` with a stored key. The action treats OIDC as
fail-safe: when both OIDC and `opencode-api-key` are supplied, a failed exchange
falls back to the key and only fails if neither is available.

### As a CLI

```bash
# Try it without installing
nix run github:Cairnstew-Projects/opencode-ci -- usage

# Or build from source
go install github.com/Cairnstew-Projects/opencode-ci/cmd/opencode-ci@latest

# Gate against the live API
export OPENCODE_API_KEY="$(cat ~/.config/opencode/go-key)"
opencode-ci gate

# Run with a built-in template
opencode-ci run --prompt-template implement --var request="Add a --json flag"
```

The CLI also reads the key from an existing opencode `auth.json`
(`$XDG_DATA_HOME/opencode/auth.json`, key `opencode-go` then `opencode-zen`), so
local use needs no extra setup.

---

## What the gate does

Three independent guards, evaluated in order:

| Guard | What it catches | Default |
|---|---|---|
| **Static caps** | A window crossing a hard ceiling | rolling 85%, weekly 90%, monthly 95% |
| **Pace cap** | Front-loading the month in the first days | `min(100, elapsed% + 10)`, inert below 5% elapsed |
| **Daily ledger** | A single day consuming too much of the month | opt-in; 3pp soft / 5pp hard |

A **hard** breach produces `decision: block` and exit code `20`; a **soft**
breach produces `warn` and exit code `10` only when `--fail-on-warn` is set.
If the usage API is unreachable, the default is to **block** — a CI job should
not spend blind. That is configurable with `gate.onUsageError`.

The gate writes `GITHUB_OUTPUT`, a step summary table, and annotations:

```text
decision: BLOCK   should_run: false   usage_ok: true

WINDOW   USED          SOFT  HARD  LEVEL  RESETS
monthly  96.0% ███████████████████░  80    95    BLOCK  Sun 2026-12-20 09:25 UTC

pace (monthly): 53.3% of period elapsed, cap 63.3%, used 96.0% [BLOCK]
reasons:
  - [block] monthly usage 96.0% >= hard cap 95.0%
```

### Why a pace cap?

Monthly limits alone let a job spend 80% of the month on day two and then
starve every later job. The pace cap grows with calendar time:

```
cap = min(100, elapsedPercent + buffer)
```

At 50% through the month the cap is 60% (with the default buffer of 10). A job
that is already at 70% is blocked until usage catches up. Set
`gate.pace.enable = false` for pure static thresholds.

### The honest daily limit

OpenCode exposes **rolling (5h), weekly, and monthly** percentages — there is no
native "today" counter. `opencode-ci` offers two approaches:

1. **Pace cap** (always on by default): the pro-rata monthly allowance is the
   real anti-overrun guard. No state required. Set `gate.pace.buffer` to your
   desired daily allowance (for example `2`) to make it behave like a daily
   limit: usage may never lead the pro-rata budget by more than that many
   percentage points.
2. **Daily ledger** (`gate.daily.enable`): `opencode-ci run` records the monthly
   percentage points each run consumed; `gate` sums entries for the current UTC
   day. On GitHub-hosted runners the ledger is ephemeral unless you persist it —
   see [`examples/implement-issue.yml`](examples/implement-issue.yml) for an
   `actions/cache` recipe. Treat it as best-effort; the static caps and pace cap
   remain authoritative.

A post-run guard (`gate.runDelta`) also flags a single run that consumes more
than N monthly percentage points.

---

## Model chains

The gate says *whether* to run. A chain says *what* to run, with per-rung caps:

```json
{
  "chains": {
    "default": [
      {
        "model": "opencode-go/deepseek-v4.1-flash",
        "maxWeeklyPercent": 80,
        "maxMonthlyPercent": 90,
        "pacing": { "enable": true, "mode": "budget" }
      },
      {
        "model": "opencode-go/muse-spark-1.3-contributor",
        "maxWeeklyPercent": 95,
        "maxMonthlyPercent": 95
      },
      { "model": "opencode-go/longcat-2.5-preview-free" }
    ]
  }
}
```

Rules (ported from `model-select.jq`):

- The first entry whose caps all pass wins.
- The **last** entry must be cap-free (the safety net) or `blockedTerminal`.
- Pacing applies only to weekly/monthly; rolling is a trailing 5h sliding window.
- `mode: "budget"` divides the usage *left* in the month over the slices left
  (`cap = usageAtStart + (100 - usageAtStart) / slicesLeft`), and degrades
  silently to static caps when its slice snapshot is missing or stale.
- A `blockedTerminal` tail turns exhaustion into a hard `BLOCK` instead of
  running an uncapped paid model.

Every resolution is appended to `.opencode-ci/model-select.log` as one JSON line
with the skipped rungs and whether a static or pace cap bound them.

---

## Efficiency and consistency

The project treats prompts as code:

- **Built-in templates**: `implement`, `review`, `pr-review-fix`, `issue-fix`,
  `resolve-conflicts`, `fix-ci`, `ci-review`, `triage`, `docs`, `harden`,
  `verify`.
- **Upstream issue reporting**: an `issue-fix` run can file a validated report in
  an owner-controlled repository, track it from a single comment, and restart the
  source issue when it resolves. Owner-only writes, no webhooks. See
  [`docs/upstream.md`](docs/upstream.md).
- **CI failure sweep**: `failures list` collects a rolling window of failed
  Actions runs into a digest; `failures file` maintains one deduplicated issue
  per failing workflow, escalates after a comment cap, and closes on recovery.
  It never dispatches a workflow, so it cannot feed itself. See
  [`docs/failures.md`](docs/failures.md).
- **Default builtins setup**: a repository enables every builtin with one
  `uses:` call to `opencode-defaults.yml` for GitHub events and explicit
  dispatches. Scheduled model work, when wanted, is a separate purpose-named
  workflow with a visible `on.schedule` and explicit `schedule-group: day` /
  `mode: apply`; the group resolves built-in cadence plus per-repo overrides and
  extensions from `.opencode-ci.json`. No cron strings are routed through the
  reusable workflow. See [`docs/defaults.md`](docs/defaults.md) and
  [`docs/configuration.md`](docs/configuration.md#schedules).
- **Smart auto-selected tests**: `opencode-ci smartci` detects a project's
  infrastructure (Python, Nix, Go, Node, Rust, shell, Terraform, Docker,
  GitHub Actions) and runs only the matching modular probes — ruff/pylint,
  pytest, `nix flake check`, `go test`, package scripts, and more — with no
  config, no model spend, and no credentials. Add the reusable workflow to any
  repository on `push` with one `uses:` line. See
  [`docs/smartci.md`](docs/smartci.md).
- **Scaffold a new one** with `opencode-ci prompt new <name>`; it writes a
  lint-clean skeleton. See [`docs/prompts.md`](docs/prompts.md).
- **A hardening runner**: `harden` surveys a project, hardens and modularizes
  it in verified phases, and hands off to `verify`, which runs the project's own
  checkers. Manual dispatch defaults to plan; an explicit scheduled caller
  runs the pair on its anchored every-other-day cadence with `mode: apply`. See
  [`docs/harden.md`](docs/harden.md).
- **A CI preamble** that forbids questions, unrelated edits and gratuitous
  refactors, and requires verification commands.
- **`opencode-ci prompt lint`** flags missing task/output/constraint sections,
  placeholders, secrets, vague language, whole-repo reads, and oversized
  prompts. The repository's own templates are linted in CI.
- **Deterministic invocation**: `--format json`, `--archived`, `--auto`, a
  resolved model, a wall-clock timeout, and a process-group kill on timeout.
- **Context budgeting**: inject only named files or a diff, with explicit
  truncation markers, instead of "read the whole repository".

See [`docs/efficiency.md`](docs/efficiency.md).

---

## Commands

| Command | Purpose |
|---|---|
| `opencode-ci usage` | Print the three usage windows (table or JSON). |
| `opencode-ci gate` | Evaluate policy, emit outputs/summary, set exit code. |
| `opencode-ci run` | Gate → select model → run opencode → record artifacts. |
| `opencode-ci report` | Summarise an NDJSON event stream. |
| `opencode-ci prompt list/new/render/lint` | List, scaffold, render, or lint prompt templates. |
| `opencode-ci upstream file/init/status/poll/receive/digest/sweep/doctor` | Validate, file, track, and locally receive upstream issue/release events. |
| `opencode-ci smartci list/plan/run` | Detect project infrastructure and run auto-selected, model-free test probes. |
| `opencode-ci network status/usage/repos/checks` | Deterministic, read-only status checks, metrics, and per-repository usage (with timestamps) across every repository on the network; see [`docs/network.md`](docs/network.md). |
| `opencode-ci failures list/file` | Digest recent failed Actions runs; file deduplicated issues. |
| `opencode-ci schedule plan/lint` | Resolve due built-ins/extensions for an explicit schedule group; validate schedule config. |
| `opencode-ci autofix guard/record` | Record per-failure attempts with a rolling cap and circuit breaker on the bot-only state branch; see [`docs/autofix.md`](docs/autofix.md). |
| `opencode-ci config` | Print the effective configuration. |

Shared flags: `--config`, `--key`, `--key-file`, `--key-env`, `--api-url`,
`--http-timeout`, `--usage-file`, `--offline`, `--cache`. `run` also has
`--timeout` for its wall-clock limit.

---

## Artifacts

Each run writes `.opencode-ci/runs/<UTC timestamp>/`:

| File | Contents |
|---|---|
| `prompt.md` | The fully rendered prompt (reproducible input). |
| `events.ndjson` | Raw `opencode run --format json` stream. |
| `stderr.log` | opencode stderr. |
| `response.md` | Best-effort concatenated assistant text. |
| `gate.json` | Gate decision and reasons. |
| `usage-before.json` / `usage-after.json` | Usage snapshots. |
| `run.json` | Exit code, duration, session id, tokens, cost. |
| `summary.md` | Markdown summary (also a step summary). |

The action uploads the base artifact directory automatically
(`upload-artifacts: true`).

---

## Exit codes

| Code | Meaning |
|---:|---|
| `0` | Allow (a warning alone does not fail unless requested). |
| `10` | Warning and `--fail-on-warn`/`--exit-on warn`. |
| `20` | Blocked by the gate, daily cap, or model chain. |
| `21` | Post-run delta exceeded `gate.runDelta` with `action: block`. |
| `30` | Usage unavailable and `gate.onUsageError: block`. |
| `124` | `opencode` timed out (process group killed). |

---

## Security

- **OIDC first.** A job with `id-token: write` and `environment: production`
  exchanges a short-lived GitHub OIDC token for a one-hour OpenCode token. No
  long-lived key is stored. The environment's deployment branch policy restricts
  it to `main` and `v*`; PR jobs use a repo-scoped key or a separate environment.
- **The credential is step-scoped.** The action does not write the key to
  `GITHUB_ENV`. It is passed only to the `Run opencode-ci` step, so later steps
  (artifact upload, caller steps) never inherit it. `auth.json` lives under an
  ephemeral `XDG_DATA_HOME` in `$RUNNER_TEMP` and is deleted when the step exits.
- **Artifacts are scrubbed.** Before upload, the CLI replaces the credential
  with `[REDACTED]` in `prompt.md`, `events.ndjson`, `stderr.log`,
  `response.md`, `run.json`, and the summary. The logger and GitHub integration
  also mask it.
- **Repository guardrails.** `main` and release tags are protected by rulesets
  (PR required, linear history, required `Test`/`Nix`/`Secrets`/`Actions`
  checks). Secret scanning and push protection are on, the default workflow
  token is read-only, and `CODEOWNERS` marks workflows/action/key-handling code.
- **Supply chain.** Pin the action (`@<tag>` or a commit) and
  `opencode-version`. The action builds the CLI from its ref and installs
  `@opencode/cli` from npm.
- **Artifacts may contain repository code and model output.** Do not upload
  them from private repos to destinations you do not control; set
  `upload-artifacts: false` if that is not acceptable.
- `usage`/`gate` need only the usage endpoint; `run` also needs the model API.
  Both use the same credential.

---

## Development

```bash
nix develop            # Go, gopls, golangci-lint, just, jq
just test              # go test ./... -race
just build             # ./bin/opencode-ci
nix build .#opencode-ci
nix flake check --no-build
```

Layout and design notes: [`docs/architecture.md`](docs/architecture.md).
Configuration reference: [`docs/configuration.md`](docs/configuration.md).
Authoring prompts and actions: [`docs/prompts.md`](docs/prompts.md).
Onboarding a repository and the repo-connect pub/sub model:
[`docs/new-repository.md`](docs/new-repository.md) and
[`docs/upstream.md`](docs/upstream.md).
Watching scheduled CI drift: [`docs/failures.md`](docs/failures.md).
Automatic issue/PR fixing and guardrails: [`docs/autofix.md`](docs/autofix.md).
Auto-selected, model-free test probes in any repository:
[`docs/smartci.md`](docs/smartci.md).
Enabling everything in one call: [`docs/defaults.md`](docs/defaults.md).
Operating the automation org (kill switch, rotation, rollback, canary):
[`docs/runbook.md`](docs/runbook.md).

## License

MIT — see [`LICENSE`](LICENSE).
