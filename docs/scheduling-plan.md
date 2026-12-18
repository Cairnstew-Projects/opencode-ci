# Explicit schedules and events-only automation plan

Status: **implemented** (2026-12-18). Deprecated no-op caller inputs are
retained for one release; see the rollout notes in this document.
Scope: `.github/workflows`, `examples`, `scripts`, docs, and the scheduling
surface of `opencode-defaults.yml` in `opencode-ci`.

## 1. Goal

Remove scheduled **status checkers, pollers, and watchers** from opencode-ci.
Facts should arrive as GitHub events (issues, releases, `workflow_run`,
`repository_dispatch`) or be requested explicitly. Any work that is genuinely
time-based must be an **explicit, named schedule** declared in a workflow file
in the repository that owns that schedule.

Target rules:

1. **Event first.** State changes drive transitions: repo-connect delivers
   `upstream.issue.changed` and `repo.released`; issue/release/PR/workflow
   events trigger their handlers.
2. **No implicit schedule routing.** `opencode-defaults.yml` must not accept
   cron strings, match `github.event.schedule`, or derive behaviour from
   "this happened to be a schedule event". A caller declares `on.schedule` in
   a workflow whose job names the task explicitly.
3. **No scheduled watchers in defaults.** Pollers (`upstream-watch`) and
   cross-repository sweeps (`upstream sweep`) are not scheduled jobs in the
   reusable router. Manual recovery commands remain available.
4. **Explicit schedule allowlist.** Scheduled workflows that remain are
   repository-owned files with a visible `on.schedule`, a single clear purpose,
   and an entry in the runbook allowlist. They must not hide timers inside
   reusable workflows.
5. **No schedule assumptions in health checks.** Health/janitor logic must not
   require every caller to carry crons or a recent scheduled `opencode-ci.yml`
   run; it checks the explicit workflows that are actually expected to exist.

Recommended policy for the control repository: keep only clearly named,
explicit maintenance schedules (`opencode-health.yml`, `opencode-canary.yml`,
`security.yml`) as the allowlist while this plan is implemented. If a strict
zero-status-checker policy is chosen later, convert those in a follow-up; this
plan removes every implicit/hidden scheduled watcher first.

## 2. Current scheduled inventory

| Surface | Location | Behaviour | Target |
| --- | --- | --- | --- |
| Cron-string routing | `.github/workflows/opencode-defaults.yml` (`daily-cron`, `watch-cron`, `sweep-cron`, `github.event.schedule` matching; plan step lines ~193-290) | Caller passes cron strings; defaults compares them to the event to choose jobs | Remove cron inputs and matching; explicit scheduled caller workflow names its task |
| Three control-repo crons | `.github/workflows/opencode-ci.yml:14-17`, `:71-75` (`daily-cron`, `watch-cron`, `sweep-cron: "3,33 * * * *"`, `enable-sweep: true`) | Daily productive work, sparse watch poll, and 30-minute sweep all ride one caller workflow | Split event caller from explicit scheduled workflow(s); delete watch/sweep crons |
| Upstream poll watcher | defaults `watch` job / `enable-watch`, `.github/workflows/upstream-watch.yml` (schedule comment `:7-12`, schedule-only job guard `:96`), `examples/upstream-watch.yml:20-22` | Polls local `upstream:pending` issues and dispatches restarts | Retire from defaults/examples; keep `upstream poll` CLI/action as manual or clearly named opt-in fallback |
| Proposal sweep | defaults `sweep` job, `.github/workflows/opencode-ci.yml` `sweep-cron`/`enable-sweep`, `examples/repo-defaults.yml:83-86` | Runs `opencode-ci upstream sweep` across repositories every 30 minutes | Remove schedule; make it manual `workflow_dispatch` or a future event-driven proposal topic |
| Failure status sweep | defaults `daily-cron` routes `failures`; `examples/ci-failures.yml:19-20` daily cron; docs `docs/failures.md` | Scans failed Actions runs daily and files/updates `ci-failure` issues | Remove from hidden daily route; prefer `workflow_run` event or manual/explicit schedule only if retained |
| Health + janitor | `.github/workflows/opencode-health.yml:11-12` daily cron | Status checks across repos plus scheduled PR cleanup | Keep as explicit allowlisted schedule; split janitor from health; remove health schedule assumptions |
| Canary | `.github/workflows/opencode-canary.yml:15-16` weekly cron | Spend-free credential/App/repo-connect checks | Keep explicit allowlisted schedule (or manual in a later zero-schedule pass) |
| Security | `.github/workflows/security.yml:7-8` weekly cron | Secrets/workflow security scan | Keep explicit allowlisted schedule |
| Productive daily work | defaults `daily-cron` routes `implement`, `harden`, `docs`, `ci-review`; `opencode-feature.yml:98` and `opencode-harden.yml:139` infer `apply` from `github.event_name == 'schedule'` | Model work on a timer | Move to explicit scheduled workflow/task; pass `mode` explicitly rather than inferring from event name |
| Examples/docs | `examples/repo-defaults.yml`, `examples/ci-failures.yml`, `examples/nightly-docs.yml`, `examples/upstream-watch.yml`, `docs/defaults.md:104-125`, `docs/upstream.md:192`, `docs/new-repository.md:74,102,110`, `docs/architecture.md`, `docs/runbook.md` | Document and demonstrate implicit watch/sweep/health schedules | Update in lockstep; examples must show only explicit schedules |

### Coupling that blocks removal today

- `scripts/health-check.sh` treats schedules as mandatory: it requires a recent
  scheduled `opencode-ci.yml` run (`-e schedule`, lines ~31-36), requires at
  least two `- cron:` entries in every caller workflow (lines ~81-82), and
  checks `opencode-canary.yml` runs within 8 days. Removing schedules without
  fixing this creates self-inflicted alerts.
- `docs/defaults.md` and `docs/runbook.md` describe the spread cron table,
  watch/sweep crons, and scheduled health as the operating model.
- Caller workflows (six org repositories) pass `daily-cron`, `watch-cron`,
  `sweep-cron`, and `enable-sweep`; removing inputs from
  `opencode-defaults.yml` without a deprecation window fails workflow calls.

## 3. Target architecture

### 3.1 Events and explicit tasks in defaults

`opencode-defaults.yml` becomes an **event and explicit-task router only**:

- Triggers it handles through the caller: `issues`, `pull_request`, `push`, and
  `workflow_dispatch` with an explicit `task`.
- Remove inputs `daily-cron`, `watch-cron`, `sweep-cron`; remove
  `github.event.schedule` parsing and the `daily`/`watch`/`sweep` booleans.
- Remove jobs `watch` and `sweep`, inputs `enable-watch`/`enable-sweep`, and
  the `upstream-watch`/`upstream-sweep` choices from the documented dispatch
  task list (keep deprecated no-op inputs only for one release if callers still
  pass them).
- Add one explicit task for scheduled productive work, for example
  `task: daily` (or a dedicated `opencode-daily.yml` reusable workflow), which
  runs the eligible productive jobs (`implement`/`harden`/`docs`, with
  `ci-review` only if explicitly chosen). It must not be inferred from
  `github.event_name == 'schedule'`.
- `opencode-feature.yml` and `opencode-harden.yml` must take their mode from an
  explicit input; the explicit scheduled caller passes `mode: apply`. Remove
  the `github.event_name == 'schedule' && 'apply' || ...` fallback so a manual
  schedule can never accidentally run in apply mode.

### 3.2 Explicit scheduled workflows only

Replace the control-repo `on.schedule` block in `opencode-ci.yml` with
purpose-named workflow files:

- `opencode-ci.yml` retains only event and `workflow_dispatch` triggers; no
  `schedule:` and no cron inputs.
- A separate, explicit scheduled workflow (for example
  `.github/workflows/opencode-scheduled.yml`) owns the productive daily
  `on.schedule` and calls the router with fixed explicit `task`/`mode` inputs.
  Each repository that wants scheduled model work gets this file explicitly;
  there is no cron-string routing in the reusable workflow.
- Existing control-repo schedules are explicitly allowlisted in the runbook:
  `opencode-health.yml` (daily), `opencode-canary.yml` (weekly), and
  `security.yml` (weekly). Each is a top-level file with its own `on.schedule`,
  `workflow_dispatch`, and `permissions`; no reusable workflow receives a
  schedule implicitly.
- Split the janitor out of `opencode-health.yml` into its own explicitly
  scheduled workflow (or run it only on an explicit maintenance schedule), so
  read-only health reporting and mutating PR cleanup are independently
  schedulable and auditable.

### 3.3 Upstream polling and sweep

- Remove the `watch` job, `enable-watch`, `watch-cron` input, and schedule
  examples. Event-driven `upstream receive` is the primary path for
  owner-controlled upstream issues.
- Keep `opencode-ci upstream poll` / `upstream-watch.yml` only as a manual
  fallback (`workflow_dispatch`) for third-party or missed events. If a
  scheduled fallback is still wanted, it must be a separately named workflow
  with `on.schedule` owned by the repository that wants it, documented as an
  explicit exception — never a hidden defaults job.
- Remove `upstream sweep` from the control repo's schedule and from defaults.
  Provide an explicit `workflow_dispatch` maintenance workflow for proposals.
  Design the event-driven replacement separately: a subscriber that creates an
  `upstream:proposal` label would need to publish an `upstream.proposal` event
  (repo-connect token scope) to the control repo, or the control repo must
  receive it another way; do not keep a 30-minute poller while that is designed.
- Update `docs/upstream.md` sections that promise "control repository runs
  `upstream sweep` every 30 minutes" and `docs/new-repository.md` onboarding
  steps to describe proposal handling as an explicit maintenance action.

### 3.4 Failures and health checks

- Remove `failures` (and `ci-review`) from the daily hidden route. Prefer a
  `workflow_run`-triggered handler for failed runs where loop-safe filters
  exclude the sweep itself, or an explicit manual/explicitly scheduled workflow
  if the repository chooses to keep a periodic sweep. Update
  `examples/ci-failures.yml` and `docs/failures.md` accordingly.
- Refactor `scripts/health-check.sh` so it does not assume schedules:
  - remove the `-e schedule` run lookup and 30-hour scheduled-run alert;
  - remove the `cron_count < 2` caller drift assertion;
  - check caller workflow shape against the new explicit-schedule contract and
    check the control-repo allowlisted explicit workflows for heartbeat only if
    configured (for example, a documented `HEALTH_EXPECTED_WORKFLOWS` list);
  - keep `opencode-canary.yml` heartbeat only while canary remains explicitly
    scheduled, and make its freshness window configurable.
- Health/janitor must report missing allowlisted scheduled workflows as drift
  only when a repo is opted into that schedule, not treat every repo as having
  the same timers.

### 3.5 Documentation, examples, and local checks

Update together with the workflow changes:

- `docs/defaults.md`: remove the spread cron table and cron-routing semantics;
  document events + explicit dispatch tasks and the explicit schedule workflow.
- `docs/architecture.md`, `docs/upstream.md`, `docs/new-repository.md`,
  `docs/failures.md`, `docs/runbook.md`, `docs/integration.md`, `docs/harden.md`
  where they describe scheduled watchers/sweeps; add the explicit-schedule
  allowlist to `docs/runbook.md`.
- `examples/repo-defaults.yml`: remove `watch-cron`/`sweep-cron`/
  `enable-sweep` examples and split scheduled work into a named scheduled
  workflow example. `examples/ci-failures.yml`, `examples/nightly-docs.yml`, and
  `examples/upstream-watch.yml`: either show explicitly named schedules with a
  clear purpose or convert to `workflow_dispatch`; delete the 30-minute
  upstream-watch example.
- Add a CI guard (script or workflow lint) that fails if
  `opencode-defaults.yml` reintroduces `github.event.schedule`/cron inputs or
  if an `on.schedule` appears in a workflow not on the explicit allowlist.
  Update `scripts/check-workflows.sh` (or CI) and `AGENTS.md` where-to-change
  table to point at the new schedule files.

## 4. Rollout phases

### Phase 0 — compatibility and explicit task seam

- Add the explicit `task: daily` path (or `opencode-daily.yml`) to defaults and
  make feature/harden accept explicit mode inputs.
- Add the allowlisted explicit scheduled workflow(s) in `opencode-ci`, and
  switch `opencode-ci.yml` off the three-cron block while keeping old cron
  inputs accepted as deprecated no-ops for callers not yet migrated.
- Move the daily productive work to the explicit workflow; leave watch/sweep
  jobs temporarily routed only for callers that still opt in, but remove them
  from the control repo.
- Exit: control repo runs daily productive work from an explicitly named
  `on.schedule`; no watch/sweep cron fires from `opencode-ci.yml`.

### Phase 1 — remove implicit schedule routing and watchers

- Delete `daily-cron`/`watch-cron`/`sweep-cron` inputs, `github.event.schedule`
  matching, and the `daily`/`watch`/`sweep` routing flags from
  `opencode-defaults.yml`; remove `watch`/`sweep` jobs and `enable-watch`/
  `enable-sweep` after a one-release deprecation if needed.
- Delete the schedule comment/condition from `upstream-watch.yml`, convert
  `examples/upstream-watch.yml` to manual or remove it, and update
  `docs/upstream.md` to describe manual poll recovery and event-driven receive.
- Add the explicit manual `upstream sweep` maintenance workflow in the control
  repo; remove the 30-minute cron and `enable-sweep: true` from
  `opencode-ci.yml`.
- Exit: `rg 'github\.event\.schedule|watch-cron|sweep-cron|daily-cron'` has no
  hits in reusable workflows; no scheduled upstream poll/sweep exists.

### Phase 2 — failures, health, and janitor decoupling

- Remove `failures`/`ci-review` from any daily route; switch failures to
  `workflow_run` or an explicit manual workflow chosen by each repo, and update
  `examples/ci-failures.yml` and `docs/failures.md`.
- Split janitor out of `opencode-health.yml`; update `scripts/health-check.sh`
  to remove `-e schedule` and `cron_count` assumptions and check the explicit
  allowlist instead.
- Update `examples/nightly-docs.yml`, `examples/repo-defaults.yml`, and all
  caller docs for the explicit scheduled workflow shape.
- Exit: health reports pass with no scheduled `opencode-ci.yml` runs; janitor
  and health can each be disabled/enabled independently; `examples/*.yml`
  contain no hidden watcher schedules.

### Phase 3 — cleanup, guard, and caller migration

- Remove deprecated no-op inputs (`daily-cron`, `watch-cron`, `sweep-cron`,
  `enable-watch`, `enable-sweep`, and the already-deprecated
  `enable-notify`/`enable-broadcast`/`enable-backfill`/`upstream-tag` reminder)
  once all six caller repositories stop passing them.
- Update `docs/defaults.md`, `docs/runbook.md`, `docs/architecture.md`,
  `docs/new-repository.md`, `docs/integration.md`, `README.md`, and historical
  plan notes where they describe removed schedules.
- Add the explicit-schedule allowlist check to CI/`scripts/check-workflows.sh`;
  record the allowlist in `docs/runbook.md`.
- Exit: only allowlisted explicit `on.schedule` workflows exist; CI guard
  rejects new implicit schedules; all callers run the new explicit shape.

## 5. Risks and open questions

- **Caller input breakage:** removing reusable-workflow inputs fails callers
  that still pass them. Keep deprecated no-op inputs for one release or update
  all org callers in lockstep (the same compatibility pattern used for the
  repo-connect migration).
- **Loss of third-party upstream coverage:** event-driven receivers only cover
  owner-controlled publishers. Keep a manual poll path and document how to add
  an explicitly scheduled fallback per repository if needed.
- **Health/dead-man semantics:** a dead-man switch intrinsically needs a timer;
  decide whether `opencode-health.yml` remains the explicit allowlisted timer.
  Until then, do not remove health's ability to report stale or disabled
  workflows, only its assumption that callers carry two crons.
- **Loop safety for `workflow_run` failure handlers:** exclude the handler's
  own workflow and cap comments/attempts before replacing the daily failures
  sweep; the existing loop-safety rules in `docs/failures.md` remain normative.
- **Explicit schedule visibility:** prefer separate workflow files per cadence
  over a generic cron input; if an input is unavoidable, name its purpose and
  document it in the allowlist.
- **Proposal filing gap:** moving `upstream sweep` off a schedule requires
  either a manual maintenance step or a new event path/token scope. Design and
  test the event path separately rather than retaining a hidden poller.

## 6. Related improvements noticed during this investigation

These are adjacent to schedule removal and worth folding into the same or a
follow-up change:

- `scripts/repo-list.sh` derives the health scope from `repo-connect.toml`
  subscribers plus `opencode-ci`; non-subscriber org repositories are
  invisible. Make the inventory explicit (for example `EXTRA_REPOS`/an
  inventory input) and document it.
- Pin drift: `upstream-watch.yml` still calls
  `Cairnstew-Projects/opencode-ci/upstream@v0.7.2`; receiver examples call
  `upstream@main`. Pin all workflow actions/reusables consistently (SHA or
  release tag) and document `OPENCODE_REPO_CONNECT_SENDER` for receiver
  workflows.
- The two repo-connect publisher workflows duplicate payload/event-id/install
  logic; extract a small shared helper or composite step to keep validation and
  event ids identical.
- Remove deprecated no-op inputs and stale comments in
  `opencode-defaults.yml`/`upstream/action.yml` as part of the cleanup; ensure
  `upstream/action.yml`'s mode description matches every supported CLI mode.


