# Architecture

`opencode-ci` is a single Go binary with no third-party dependencies, packaged
in a Nix flake and shipped as a composite GitHub Action.

## Layout

```
cmd/opencode-ci/          main: os.Exit(cli.Run(...))
internal/
  cli/                    command dispatch, flag parsing, rendering
  config/                 .opencode-ci.json discovery, defaults, validation
  usage/                  usage API client, key resolution, auth.json
  gate/                   threshold/pace/ledger evaluation, ledger I/O
  chain/                  model fallback resolution, slice snapshots, decision log
  runner/                 opencode process execution, artifacts, NDJSON parsing
  prompt/                 frontmatter + text/template, built-ins, scaffold, lint rules
  github/                 REST client (issues, Contents API), GITHUB_OUTPUT, step summary, annotations, masks
  network/                deterministic network inventory, status checks, metrics, and artifact-based per-repo usage (no model, no writes)
  upstream/               upstream proposal validation, filing, tracking, local event receivers
  failures/               failed-run digest, issue dedupe, loop-safe filing
  smartci/                infrastructure detection and auto-selected test probes (no model)
  autofix/                per-failure attempt caps, daily cap, red-merge breaker, state store
  backoff/                context-aware retry waits
  repair/                 bounded failure-repair dispatcher
  schedule/               explicit schedule-group planning and cadence rules
  logx/                   structured, redacting logger
  procgroup/              child process-group isolation for cancellation
  safeio/                 bounded local file reads
  version/                build identity
prompts -> internal/prompt/builtin
schema/                   JSON Schema for the config
action.yml                composite GitHub Action
flake.nix                 package, devShell, checks, overlay
```

Each package has one reason to exist and depends only on the packages to its
right in this list. There are no cycles.

## Workflow layer

The GitHub Actions side is layered so a consuming repository declares its events
once and inherits every action:

```
.github/workflows/
  opencode-defaults.yml   one-call router: events + explicit tasks -> per-action jobs
  opencode-issue.yml      reusable: issue triage/fix, upstream filing
  opencode-pr-review.yml  reusable: PR review/fix/merge
  opencode-pr-sync.yml    reusable: PR conflict sync (base merge; guarded resolver)
  opencode-feature.yml    reusable: implement / feature PR
  opencode-harden.yml     reusable: harden -> verify PR
  opencode-docs.yml       reusable: docs drift PR
  opencode-failures.yml   reusable: failed-run sweep + review + bounded repair
  opencode-manual.yml     reusable: dispatch-only triage/review/fix-ci
  opencode-gate.yml       reusable: budget gate only
  opencode-smartci.yml    reusable: deterministic auto-selected test suite (plan + run)
  upstream-watch.yml      reusable: manual upstream issue poller fallback
  opencode-upstream-publish.yml  repo-connect publisher for upstream.issue.changed
  opencode-release-publish.yml   repo-connect publisher for repo.released
  opencode-ci.yml         this repository's event/dispatch caller (control settings)
  opencode-scheduled.yml  this repository's explicit scheduled caller (schedule-group: day)
  opencode-failure-review.yml  this repository's automatic failure reviewer (workflow_run + daily)
  opencode-health.yml     explicit scheduled health/dead-man report
  opencode-janitor.yml    explicit scheduled PR janitor
  opencode-canary.yml     explicit scheduled spend-free canary
  opencode-upstream-sweep.yml  manual proposal-filing maintenance workflow
```

`repo-connect.toml` at the repository root is the org pub/sub manifest. It maps
each topic (`upstream.issue.changed`, `repo.released`) to subscriber
repositories and declares its inline event schema. `scripts/repo-list.sh`
derives token scopes and the org repository inventory from it (plus the
explicit control repository); the manifest is not inferred from a hardcoded
list. Subscriber repositories carry the small receiver workflows from
`examples/upstream-receive.yml` and `examples/release-digest.yml`; receivers use
only their local `GITHUB_TOKEN` and the local `upstream receive` / `upstream
digest receive` commands. The manual `opencode-upstream-sweep.yml` maintenance
workflow remains as the single documented cross-repository issue write.

`opencode-defaults.yml` has a `plan` job that maps the trigger (GitHub events
such as `issues`, `pull_request`, or `push`, plus an explicit `task`) and the
`enable-*` inputs onto per-action jobs. The `task` input is a free string
validated centrally against the router's supported task list (an unknown value
fails `plan`) rather than a choice list copied into every caller, so new tasks
do not require caller edits. For an explicit `schedule-group` (or
legacy `task: daily`) it invokes `internal/schedule` via
`opencode-ci schedule plan`, which resolves built-in cadence, `.opencode-ci.json`
overrides and extension actions for that group without accepting cron strings,
matching `github.event.schedule`, or inferring behaviour from a schedule event.
`examples/repo-defaults.yml` is the canonical event/dispatch caller and
`examples/repo-scheduled.yml` is the explicit scheduled caller
(`schedule-group: day`, `mode: apply`); [`defaults.md`](defaults.md) documents
every input and [`configuration.md`](configuration.md#schedules) documents the
`schedules` config block. The per-action workflows are thin wrappers over the
composite action and the built-in templates; they contain no Go logic of their
own.

## Data flow

```
config.Load ──▶ cli.run
                  │
                  ├─ usage.ResolveKey ──▶ usage.Client.Fetch ──▶ Snapshot
                  │
                  ├─ gate.Evaluate(Snapshot, Policy, ledger) ──▶ Result
                  │        └─ writes GITHUB_OUTPUT / summary / annotations
                  │
                  ├─ chain.Resolve(Snapshot, chain, slice) ──▶ model
                  │        └─ appends model-select.log
                  │
                  ├─ usage.EnsureAuth(auth.json, key)      (ephemeral XDG_DATA_HOME)
                  │
                  ├─ prompt.Render(template, vars, context, diff)
                  │
                  ├─ runner.Run(opencode, prompt, model, timeout)
                  │        └─ events.ndjson, prompt.md, response.md, stderr.log
                  │
                  ├─ redactArtifacts(runDir, credential)
                  │
                  └─ post-run snapshot ──▶ deltas ──▶ ledger + runDelta guard
```

A second, model-free path handles scheduled CI drift:

```
github.ListWorkflowRuns ──▶ failures.Collect ──▶ failures.Digest ──▶ ci-review prompt (opt-in)
                                      │
                                      └─▶ failures.File ──▶ Create/Update/Comment/Close issue
```

`gate` and `run` share the evaluation path. `run` additionally resolves a model
and executes; `gate` stops at the decision.

## Credential handling

The action treats the credential as a per-step secret:

1. OIDC exchanges a GitHub token for a one-hour OpenCode token and exposes it as
   a masked **step output**; a supplied `opencode-api-key` is used as a fallback.
2. The `Run opencode-ci` step receives it in its own `env` only. Nothing writes
   `OPENCODE_API_KEY` to `GITHUB_ENV`, so artifact upload and later caller steps
   never see it.
3. The CLI writes `auth.json` under an ephemeral `XDG_DATA_HOME` in
   `$RUNNER_TEMP` (mode `0600`), and the step removes that directory on exit.
4. Before upload, `redactArtifacts` replaces the credential in every run file.
5. The logger redacts registered secrets; the GitHub integration emits
   `::add-mask::`.

The repository also enforces this at the edges: environment deployment branch
policies restrict the `production` credential to `main`/`v*`, a branch ruleset
requires PRs and the `Test`/`Nix`/`Secrets`/`Actions` checks, secret scanning
and push protection are enabled, and every checkout uses
`persist-credentials: false`.

## Design decisions

**Go, standard library only.** The tool runs on a bare GitHub runner and in a
Nix build. Zero dependencies means no `vendorHash` churn, no supply-chain
surface for the CLI itself, and trivial cross-compilation. Parsing, templating,
HTTP, JSON and process control are all stdlib.

**Percent thresholds, not dollars.** The OpenCode usage endpoint exposes only
percentages. Inventing a dollar conversion would be a guess that silently drifts
when pricing changes. The gate is honest about its unit; the docs say so.

**Gate before model selection.** A model chain cannot save budget on its own: if
every rung is over its cap, the correct action is not to run. The gate is the
outer guard; the chain is the inner quality/cost dial.

**The chain's last entry is the safety net.** Validation enforces that it is
either cap-free (degrade and keep working) or `blockedTerminal` (stop rather
than run uncapped). This mirrors the nixos-config selector, where the same rule
prevented "exhausted chain silently runs a paid model with no enforcement".

**Pace, not a fake daily counter.** OpenCode has no daily window. The elapsed
pace cap is stateless, correct for a fixed 30-day window, and prevents
front-loading. The optional ledger adds a real daily cap when it can be
persisted, with explicit documentation that ephemeral runners make it
best-effort.

**Auth via `auth.json`, not a bespoke provider config.** opencode already knows
how to read `opencode-go` credentials. `run` merges one entry atomically and
preserves everything else, so it behaves the same as a developer's machine. In
CI the file is written under an ephemeral `XDG_DATA_HOME` and deleted with the
run step, so it cannot leak into artifacts or later steps.

**The failure sweep cannot feed itself.** A scheduled workflow that files issues
about CI failures risks observing its own output: the filing step breaks, the
run fails, the next sweep files an issue about the sweep. The sweep is therefore
read-plus-issue-writes only. It never dispatches or re-runs a workflow, it always
excludes the workflow it runs inside (`GITHUB_WORKFLOW_REF`), it caps comments
per issue and labels `needs-human`, collapses a mass failure to one digest issue,
and never closes an issue from a truncated run listing. Repair dispatch is a
separate opt-in command (`failures repair`, variable `OPENCODE_FAILURE_REPAIR`)
with one attempt per repo per day, latest-run dedupe, automation-workflow skip,
bot-only markers, and a `needs-human` cap. The same reasoning is why `ci-review`
reports a self-referential failure instead of editing the sweep.

**Artifacts are first-class.** The prompt, raw events, stderr, response, gate
decision and usage snapshots are written per run. Debugging an autonomous run
without its exact input is guesswork.

**The prompt is stdin, not argv.** A single argv entry is limited by Linux
`MAX_ARG_STRLEN` (128 KiB), which is smaller than an ordinary PR diff. Piping
the prompt keeps large reviews working; the OS limit no longer bounds
`maxContextBytes`.

**Logs to stderr, machine output to stdout.** `--json` output and artifacts can
be piped; human diagnostics never contaminate them. Secrets are redacted in the
logger and masked in Actions.

**The action builds from its own ref.** No release is required to use the
action, and the CLI version always matches the action version. Users who want a
faster start can build once in a prior step or pin a release; the composite
action's `setup-go` input makes the build explicit.

## Relationship to nixos-config

The following behaviour is a direct port:

| nixos-config | opencode-ci |
|---|---|
| `opencode-go-usage` (`usage.nix`) | `internal/usage` |
| `model-select.jq` + `model-select.sh` | `internal/chain` |
| `fallback.nix` validation rules | `chain.Validate` |
| elapsed/budget pacing semantics | `chain.paceFor`, `gate.evaluatePace` |
| `blockedTerminal` and cap-free safety net | `chain.degradeOrBlock` |
| decision log | `chain.AppendDecisionLog` |

Differences:

- The nixos-config selector consumes a 5-minute-refreshed cache; the CI tool
  fetches on demand (and can read a cache with `--offline`).
- nixos-config wires model injection into the opencode wrapper; CI passes
  `--model` explicitly to `opencode run`.
- The CI tool adds the outer gate, GitHub integration, artifacts, prompt
  templates, and the optional daily ledger.
- Budget pacing degrades to static caps when its slice snapshot is absent, which
  is the common case on a fresh non-Nix runner.

## Testing

Three levels, all runnable with `go test ./...`:

1. **Unit**: table tests for gate thresholds, pace math, budget slices, chain
   degradation, JSON output formatting, prompt lint rules, auth merging.
2. **Process**: `runner` tests execute a fake `opencode` shell script to verify
   argument order, NDJSON parsing, response extraction, and that a timeout kills
   the process group.
3. **CLI integration**: `cli_test.go` drives `cli.Run` with real flags and
   fixtures, asserting exit codes and outputs.

The Nix package runs the same suite in its `checkPhase`, so `nix build` is also
a test run.

## Extension points

- New gate guard: add a field to `gate.Policy`, evaluate it in `gate.Evaluate`,
  add a table test, and surface it in `gateOutputs`.
- New chain rule: extend `chain.Entry`, `chain.Validate`, and
  `chain.entryEligible`.
- New command: add a file in `internal/cli`, dispatch in `cli.Run`, document it
  in the README command table.
- New failure guard: add a field to `failures.FileOptions`, enforce it in
  `failures.File`, add a table test in `issue_test.go`, and surface it in the
  config schema. Do not add a guard that writes to a workflow trigger.
- New prompt rule: add it to `prompt.Lint` and to the table in
  `docs/efficiency.md`.
- New schedule cadence or built-in action: extend `internal/schedule` with a
  table test and update `docs/configuration.md#schedules`; never reintroduce
  cron routing in `opencode-defaults.yml`.
- New smart-ci probe: add a file in `internal/smartci` with a `Probe` whose
  `Select` reads only `Facts` and `ToolLookup`, register it in `AllProbes`,
  extend the stack detector if needed, add table tests, and document the
  stack/probe in `docs/smartci.md`. Never execute a tool inside `Select`.
