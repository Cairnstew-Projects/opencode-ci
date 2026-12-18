# Adopting repo-connect and trimming the cross-repo infrastructure

Status: **proposal** (2026-12-18). No behaviour is changed by this document.
Scope: `opencode-ci` and the workflows/config it owns across the
`Cairnstew-Projects` repositories. `repo-connect` itself is already implemented
and its `PLAN.md` item 20 explicitly reserves this integration as a separate
opencode-ci change.

## 1. Why

Today, cross-repository plumbing in opencode-ci is mostly hand-built:

- the same org repository list is hardcoded in `scripts/health-check.sh`,
  `scripts/janitor.sh`, `.github/workflows/opencode-health.yml`,
  `.github/workflows/opencode-reconcile.yml`, `.github/workflows/network.yml`,
  `.opencode-ci.json`, docs, and caller workflows;
- upstream notifications keep a reverse index in issue comments
  (`MarkerDependents` in `internal/upstream/store.go`), require a broad App
  token in the upstream repository, and write into downstream repositories;
- release broadcasts (`internal/upstream/broadcast.go`) need cross-repository
  `Issues: write` and a duplicated `upstream.subscriptions` mapping in
  `.opencode-ci.json`;
- `upstream-watch` polls, `upstream sweep` polls every 30 minutes,
  `opencode-reconcile.yml` runs weekly backfill/broadcast replay, and a whole
  `network` fan-out package/workflow exists even though defaults callers own
  scheduling now.

`repo-connect` provides declarative `repository_dispatch` pub/sub with one
manifest, typed event envelopes, dedupe/reporting, and a receiver action. The
goal is to let it own the *fan-out* part, shrink cross-repository permissions,
and delete infrastructure that repo-connect (or the per-repo defaults caller)
makes redundant.

## 2. What repo-connect can and cannot replace

Fits well:

- **One-to-many event fan-out** from a repository that owns the fact (issue
  closed/reopened, release published) to a fixed set of subscriber
  repositories.
- **Declarative subscriptions** in `repo-connect.toml` instead of
  `.opencode-ci.json`'s duplicated `upstream.subscriptions`.
- **A single delivery protocol** (`repository_dispatch` + validated envelope)
  with event ids, `publish --wait`/`verify`, `doctor --live`, `simulate`, and
  workflow drift checks.

Does **not** fit (keep opencode-ci / defaults for these):

- **Job execution**: repo-connect dispatches an event; it does not clone/run
  an agent/open a PR. Per-repository scheduling and PR generation stay in
  `opencode-defaults.yml` and the reusable action workflows.
- **Dynamic target routing**: a topic has a fixed `subscribers` list. It cannot
  route one event to an arbitrary repository named in the payload. Static
  fan-out (release digest, upstream issue changes) fits; per-proposal filing
  needs either a per-target topic convention or a broadcast topic filtered by
  the receiver (see Phase 4).
- **Persistence/replay**: `repository_dispatch` acceptance is not proof a
  receiver workflow ran or succeeded. Idempotent receivers, `verify`, and the
  existing sparse `upstream poll` fallback remain necessary for third-party
  upstreams and missed events.
- **Replacing the Go binary**: repo-connect is Python and runs at workflow
  time. opencode-ci stays a stdlib-only Go binary; workflows either call the
  pinned repo-connect CLI/action or invoke new small `opencode-ci` receiver
  subcommands. No Go dependency is added.

## 3. Target architecture

Central manifest (suggested `Cairnstew-Projects/opencode-ci` at
`repo-connect.toml`):

```toml
org = "Cairnstew-Projects"

[[topics]]
name = "repo.released"
subscribers = ["<current upstream.subscriptions downstream repos>"]
schema = { type = "object", required = ["tag", "url"], ... }

[[topics]]
name = "upstream.issue.changed"
subscribers = ["<repos that wait on opencode-ci upstream issues>"]
schema = { type = "object", required = ["upstream", "issue", "action"], ... }
```

Concrete flow:

```
publisher repo (owns the fact)
  issues: closed/reopened ──► repo-connect publish upstream.issue.changed
  release: published      ──► repo-connect publish repo.released
                                  │  (validated envelope, event id)
                                  ▼
subscriber repo (default branch receiver workflow)
  on: repository_dispatch
    ├─ repo-connect receiver action validates envelope + exposes data
    └─ local opencode-ci receiver command (uses local GITHUB_TOKEN only)
         ├─ update local source-issue tracking comments / labels
         ├─ dispatch local restart workflow when resolved
         └─ append deduped comment to local digest issue
```

This **flips the writes** that matter most:

- The publisher needs `Contents: write` on subscribers to call
  `POST /repos/{owner}/{repo}/dispatches`. `publish --wait`/`verify` also need
  `Actions: read` on subscribers to list runs, and `doctor --live` needs
  Contents/Metadata read (covered by Contents write). Repo-connect's own App
  token provider mints an installation-wide token; to narrow the credential to
  manifest subscribers, derive a `repositories:` list for
  `actions/create-github-app-token` from `repo-connect route`/`topics --json`
  (or accept installation-wide token scope and rely on the manifest for
  target selection).
- Subscribers write their own issues/labels/dispatches with the local
  `GITHUB_TOKEN` (`issues: write`, `actions: write`) — no cross-repository
  `Issues: write` token is needed in downstream repositories.
- `OPENCODE_UPSTREAM_REPOS` becomes unnecessary for the event paths; the
  manifest is the allowlist. (The sparse poll fallback may still need a read
  scope for private upstreams; keep that path explicit if it remains.)

## 4. Build / workflow prerequisites

1. **Manifest placement and remote reads.** A publisher running in, say,
   `tickerkit` can read `opencode-ci`'s public manifest with the local token
   (`--manifest-repo Cairnstew-Projects/opencode-ci --manifest-path repo-connect.toml`),
   or check out the manifest. Repo-connect's current composite action only
   accepts a local `manifest:` path, so either use the CLI directly with the
   remote-manifest flags or add remote-manifest inputs to the repo-connect
   action (small repo-connect change).
2. **Pin repo-connect.** Use its composite actions pinned to a 40-char commit
   SHA (satisfying `scripts/check-workflows.sh`), or its CLI installed from a
   pinned ref/Nix. Prefer our own pinned `actions/checkout`/`setup-python` over
   repo-connect's `publish.yml`, which currently uses unpinned `@v4`/`@v5`
   action refs, `actions/create-github-app-token@v2`, and
   `Cairnstew-Projects/repo-connect@main`.
3. **Receiver workflows on default branches.** Render each per-topic receiver
   workflow with `repo-connect render` (so `run-name` includes the event id) and
   commit it to every subscriber's default branch that listens for that topic.
   `repo-connect doctor --live` verifies trigger presence per topic/subscriber;
   `check-workflows` is a single-repo local check that requires **every** topic
   to be present in that repo's workflows, so use it only with a repo-scoped
   manifest (or where the repo handles all topics), not against the org-wide
   manifest from a publisher or a partial subscriber.
4. **Event ids and idempotency.** Give each topic an inline JSON schema. Use
   deterministic `--event-id` values where the event is stable
   (`release-<repo>-<tag>`, `issue-<repo>-<number>-<action>-<updated_at>` or
   `state_reason`) and rely on existing idempotent markers for retries or
   duplicate events. A timestamp is not deterministic across re-publishes.
5. **Pause switch and guards.** Receiver and publisher workflows keep the
   `OPENCODE_CI_PAUSED` guard; receivers use concurrency grouped per issue/event
   and preserve current caps (`maxRestarts`, allowlists, bot-only marker
   parsing). Repository-dispatch payloads are unauthenticated beyond the sender
   token: gate on an expected sender (`github.event.sender`) and bot-authored
   local markers, and treat issue `title`/body fields as untrusted input (pass
   through env/JSON tooling, not shell interpolation).

## 5. What to remove / simplify

| Area | Candidate | Action / rationale |
| --- | --- | --- |
| Central network fan-out | `internal/network/*`, `internal/cli/network_cmd*.go`, `.github/workflows/network.yml`, `.opencode-ci.json` `network`, config/schema/tests, `docs/network.md`, references in `docs/integration.md` (Level D), `docs/new-repository.md`, `docs/architecture.md`, `docs/configuration.md`, `docs/defaults.md`, `docs/runbook.md`, `README.md`, root `action.yml`, `bin/opencode-ci`, prompt/gitignore references, `AGENTS.md` | **Delete.** Already unscheduled; per-repo defaults own scheduling. Keep any unique onboarding notes in `new-repository.md`. |
| Reverse index / dependents comment | `MarkerDependents`, `Dependent`, `ParseDependentsTrusted`, `upstream backfill` (`internal/upstream/backfill.go`) and its workflow/CLI | **Delete.** Receivers in each subscriber scan their own tracking comments (including resolved/wontfix states so reopens work); no reverse index is needed. |
| Upstream notifier cross-repo logic | `internal/upstream/notify.go` cross-repo path, `upstream-notify.yml` cross-repo token, `OPENCODE_UPSTREAM_REPOS` | **Replace** with a local `upstream receive` command driven by the `upstream.issue.changed` event. Keep idempotent transitions/caps. |
| Broadcast cross-repo writes | `internal/upstream/broadcast.go` fan-out, `upstream.subscriptions` config/schema/docs, `upstream-broadcast.yml` cross-repo path | **Replace** with a tiny publisher workflow + local `upstream digest receive` command appending to the subscriber's own digest issue. |
| Reconciliation | `.github/workflows/opencode-reconcile.yml`, `scripts/reconcile-upstream.sh` | **Delete.** `backfill` disappears with the reverse index; release replay is a manual re-publish (receivers are idempotent). Optionally keep a tiny scheduled re-publish only if needed. |
| Central sweep | `upstream sweep` cron in `opencode-defaults.yml`, `internal/upstream/sweep.go` | **Phase 4 decision**: replace with a per-target proposal topic and local receiver, or keep as a documented exception. |
| Polling | `upstream-watch.yml` + `watch-cron` | Keep a sparse fallback for third-party upstream links and missed events; drop owned-upstream polling once event delivery is verified. |
| Defaults router | `opencode-defaults.yml` jobs/inputs: `notify`, `broadcast`, `backfill`, `sweep` (if adopted), and related manual tasks | Remove once replacements land; callers add a small `repository_dispatch` receiver workflow rather than growing the router again. Removing inputs (`enable-notify`/`enable-broadcast`/`enable-backfill`/`enable-sweep`) breaks callers that still pass them — update every caller `opencode-ci.yml` in lockstep or keep deprecated no-op inputs for one release. |
| Duplicate repo lists | Arrays in `scripts/health-check.sh`, `scripts/janitor.sh`, `repositories:` in `opencode-health.yml` (and `opencode-reconcile.yml`), `OPENCODE_NETWORK_REPOS` | Derive subscriber/token scopes from `repo-connect.toml` (`repo-connect route`/`topics --json`, or `tomllib` in the central repo) and feed the App-token `repositories:` input from a job output. The pub/sub manifest is **not** a full org inventory: add the control repo (and any non-subscriber repos) explicitly or keep a separate inventory for health/janitor. |
| Upstream action/examples | `upstream/action.yml` modes `notify`/`backfill`/`broadcast`, `examples/upstream-*.yml`, `examples/repo-defaults.yml` task lists | Reduce to the commands that remain; add receiver example. |
| Canary | `opencode-canary.yml`'s `upstream broadcast --dry-run` | Replace with `repo-connect validate`, `doctor --live`, `simulate`/`route` (spend-free), optionally `publish --dry-run`. |

Keep `.opencode-ci.json` compatibility in mind: `network` and
`upstream.subscriptions` may still exist in caller repos' committed configs.
The Go loader ignores unknown JSON fields, but the schema has
`additionalProperties: false`, so removing them from the schema will flag those
configs in editor/JSON-schema validation. Remove them in lockstep across the
org or deprecate them deliberately for one release. The same lockstep-or-
deprecate rule applies to `opencode-defaults.yml` inputs and `task` choices
removed in Phase 3 (`enable-sweep`, `enable-broadcast`, `enable-notify`,
`enable-backfill`, and the corresponding manual task options): callers passing
a removed input fail at workflow-call time.

## 6. Phased rollout

### Phase 0 — manifest, receivers, canary (no behaviour change)

- Add `repo-connect.toml` in `opencode-ci` seeded from the current
  `upstream.subscriptions` map (confirm whether `repo.released` should go to
  all six downstream repos or just the site; repo-connect's example manifest
  lists `repo.released -> Cairnstew-Projects.github.io` and
  `upstream.changed -> six repos`, while `.opencode-ci.json` currently
  subscribes all six to opencode-ci).
- Add inline schemas for both topics; add `repo-connect validate` and `doctor`
  (offline; `--live` requires a token) to central CI. Do not add
  `check-workflows` against the org-wide manifest there — it is a per-repo
  local check requiring every topic; use it only with a repo-scoped manifest.
- Render and commit the per-topic receiver workflow to each subscriber that
  listens for it (and to `opencode-ci` only if it is itself a subscriber); pin
  repo-connect references; update `opencode-canary.yml` and
  `opencode-health.yml` to use repo-connect checks (keep the dead-man health
  checks intact).
- Exit: `doctor --live` succeeds for every topic/subscriber; canary is
  spend-free and green; no existing paths changed.

### Phase 1 — event-driven upstream issue changes

- Add an `opencode-ci upstream receive` (or `notify --event`) command that
  accepts event data, scans local source issues and their tracking comments,
  applies resolved/wontfix/reopened transitions, updates local comments/labels,
  and dispatches local restarts. It must scan both `upstream:pending` and
  `upstream:resolved` (or all state-labelled issues with tracking comments):
  scanning only `upstream:pending` would miss resolved source issues that a
  reopened upstream must flip back to pending. No cross-repo reads or writes;
  use only local tokens and existing caps/idempotency.
- Publisher workflow in the upstream repository on `issues: [closed, reopened]`
  (only for issues carrying the upstream marker, to avoid unrelated fan-out)
  publishes `upstream.issue.changed` with `{upstream, issue, action,
  state_reason, title, url, updated_at}` — do not include the full issue body in
  the dispatch payload. Use `updated_at`/`state_reason` in `--event-id` rather
  than a wall-clock timestamp, and pass title/body fields via env/JSON tooling,
  not shell interpolation.
- Add receiver workflow path calling the local command (with sender/marker
  guards), plus a publisher manual-replay path (`workflow_dispatch` with
  issue/action inputs) for reconciling missed events; test a closed and a
  reopened scratch upstream issue; verify idempotent replay.
- Delete dependents-comment writes, `internal/upstream/notify.go` cross-repo
  path, `upstream-notify.yml` cross-repo token, and
  `OPENCODE_UPSTREAM_REPOS` from defaults where no longer used. Keep
  `upstream poll` sparse as the third-party/missed-event fallback; if owned-upstream
  polling is dropped, either handle upstream `transferred` events in the
  publisher/receiver or document that transfers remain the sparse poll's job.
- Update `docs/upstream.md`, `docs/defaults.md`, `docs/runbook.md`, and reconcile
  the outdated “Do not grant Contents” App guidance in `docs/upstream.md` with
  the repo-connect publisher's required permissions.

### Phase 2 — event-driven release/digest broadcasts

- Add local `upstream digest receive` (idempotent marker remains
  `<!-- opencode-upstream-update key=upstream@tag -->`) that appends to the
  subscriber's own `upstream:updates` issue.
- Publisher workflow on `release: published` publishes `repo.released` with
  tag/url/title/summary/sha. Give it `workflow_dispatch` replay inputs
  (tag/sha/url/title/summary) so missed releases can be re-published manually.
  Subscriber receiver calls the local digest command.
- Remove `upstream.subscriptions` from `.opencode-ci.json`/schema/config/tests
  (after migration), replace `internal/upstream/broadcast.go` cross-repo
  fan-out, and remove the old broadcast reusable workflow/cross-repo token.
- Remove `opencode-reconcile.yml`, `scripts/reconcile-upstream.sh`, `upstream
  backfill`, and their docs; document manual re-publish for missed events using
  the publisher workflow's dispatch inputs.

### Phase 3 — delete duplicate lists and retired infra

- Derive subscriber/token scopes from the manifest and point
  `scripts/health-check.sh`, `scripts/janitor.sh`, and central workflow token
  scopes at it; remove hardcoded subscriber arrays and the
  `OPENCODE_UPSTREAM_REPOS` check. Keep the control repo (and any non-subscriber
  repo) in an explicit inventory, not inferred from the pub/sub manifest.
- Delete `internal/network`, `network` CLI/config/schema/tests,
  `.github/workflows/network.yml`, `docs/network.md`, and stale references in
  `docs/configuration.md`, `docs/defaults.md`, `docs/runbook.md`, `README.md`,
  root `action.yml`, `bin/opencode-ci`, prompts, and `.gitignore`.
- Remove retired tasks (`upstream-notify`, `upstream-broadcast`,
  `upstream-backfill`, `upstream-sweep` if moved) and any obsolete inputs from
  `opencode-defaults.yml`, `examples/repo-defaults.yml`, and every caller
  `opencode-ci.yml` (or keep deprecated no-op inputs for one release).
- Simplify `upstream/action.yml` and examples; update `AGENTS.md`, `README.md`,
  `docs/architecture.md`, `docs/configuration.md`, `docs/defaults.md`,
  `docs/integration.md`, `docs/new-repository.md`, and `docs/runbook.md`.
- Exit: no duplicated org repo list in repo code; fewer workflows/secrets; all
  tests and CI checks pass.

### Phase 4 (optional) — replace central proposal sweep

- Introduce `upstream.proposal.<target>` topics (publisher derives the topic
  from the target repo, or use one broadcast topic with a receiver-side target
  filter), and have the target receiver file/adopt the issue locally with its
  own token. Return the filed reference with a follow-up event or let the
  source tracking comment reconcile.
- If the routing/ack complexity is not worth it, keep `upstream sweep` and list
  it as the one remaining cross-repo write, ideally narrowed to a topic-aware
  allowlist and a documented secret scope.

## 7. Risks and open questions

- **Reliability**: dispatch acceptance is not delivery proof. Keep the sparse
  poll fallback and verify path; use `repo-connect verify`/`publish --wait` in
  canary or for critical events; receivers remain idempotent.
- **Fan-out noise**: a generic `upstream.issue.changed` topic runs a receiver
  in every subscriber. Gate the publisher to opencode-ci-filed issues
  (marker/label), cheaply skip in receivers when no local tracking link matches,
  and use per-upstream topics if multiple upstream repos publish.
- **Dispatch authenticity**: repo-connect does not register publishers, so any
  token with `Contents: write` on a subscriber can dispatch an arbitrary
  envelope. Receivers that hold `issues: write`/`actions: write` should restrict
  `github.event.sender` to the expected publisher App/bot, act only on
  bot-authored local tracking markers, and treat payload `title`/text fields as
  untrusted input.
- **Secrets/runtime**: workflows gain a Python/pip dependency (pin repo-connect
  to a ref/SHA; cache/pin install; note Python ≥ 3.11 / setup-python). The Go
  binary keeps its zero-dependency invariant. Publishing repos need App
  credentials with `Contents: write` on subscribers plus `Actions: read` for
  `verify`/`publish --wait` (they already use the App for PR tokens via
  defaults; repo-connect's token provider itself mints installation-wide,
  so narrow via `create-github-app-token`'s `repositories:` if required);
  verify installation coverage with `doctor --live`.
- **Payload privacy**: keep issue bodies out of dispatch payloads where
  possible; dispatch events are stored in receiver repositories' event data.
- **Rollout compatibility**: coordinate removal of `.opencode-ci.json`
  `network`/`upstream.subscriptions`, removed `opencode-defaults.yml`
  inputs/`task` choices, and pinned reusable-workflow refs with other org
  repositories' callers; update docs and `schema` together. Remember the
  manifest is not an org repo inventory for health/janitor token scopes.
- **Historical plans**: mark `docs/upstream-issues-plan.md` and
  `docs/upstream-notify-plan.md` as superseded by this plan where their
  polling/reverse-index details no longer apply.
