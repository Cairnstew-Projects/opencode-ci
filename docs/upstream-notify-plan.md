> **Superseded (2026-12-18):** the reverse-index dependents comment, `upstream notify`, and `upstream broadcast` are retired in favour of repo-connect fan-out and local receivers (`upstream receive`, `upstream digest receive`). See [`upstream.md`](upstream.md) and [`repo-connect-plan.md`](repo-connect-plan.md).

# Event-driven upstream notifications — plan

Status: all three phases implemented (Phase 1 verified live). `docs/upstream.md`
is the user guide.

## Why

Today a scheduled `upstream poll` runs every 30 minutes (per-repo `watch-cron`)
and checks every open source issue labelled `upstream:pending`. Two problems:

1. **GitHub's scheduler is best-effort.** Observed delivery is often 1–2 runs a
   day, delayed by up to ~1.5 h, so a resolved upstream issue can take a long
   time to unblock the downstream work.
2. **Polling is wasted work.** Most passes check pending links that have not
   changed. The state only changes when the upstream issue is closed, reopened
   or transferred — events GitHub already emits in the repository that owns the
   issue.

## Shape

Flip the trigger for owner-controlled upstream repositories from "every
downstream polls every 30 min" to "the upstream repository notifies on issue
close":

```
upstream issue closed (issues: closed event, owner-controlled repo)
   └─ upstream-notify.yml (reusable, called by opencode-defaults.yml)
        └─ opencode-ci upstream notify
             ├─ reads the dependents comment on the closed issue
             ├─ for each downstream source issue: update tracking comment,
             │  labels; when resolved (and under maxRestarts) dispatch restart
             └─ comment on the source issue with the upstream outcome
```

No webhook receiver is required: this is a GitHub Actions event in the repo
that owns the issue. The existing `upstream-watch.yml` poller stays as:

- the fallback for **third-party** upstream issues (their repos do not run this
  workflow), and
- a low-frequency reconciliation safety net for owned upstreams (an event can
  be missed; all transitions remain idempotent).

## Reverse index: the dependents comment

Today the link lives only on the source issue (`<!-- opencode-upstream-links -->`
tracking comment). The upstream issue must know who is waiting on it. When
`upstream file` / `upstream sweep` files or adopts an upstream issue, it also
upserts one hidden machine comment on that issue:

~~~markdown
<!-- opencode-upstream-dependents -->
### Downstream dependents
| Repository | Issue | Key |
...
```json
{"v":1,"dependents":[{"repo":"o/src","issue":1,"key":"...","workflow":"opencode-ci.yml","ref":"","mode":"fix","filedAt":"2026-12-15"}]}
```
~~~

- Written and read **bot-only** (`ParseDependentsTrusted`), same trust rule as
  the tracking comment: anybody can comment on a public issue, so a forged
  marker must not drive cross-repository writes.
- Idempotent by `(repo, issue, key)`; updating/creating the comment is merged,
  not duplicated.
- The record also carries the source repo's `upstream.poll` dispatch defaults
  (`workflow`, `ref`, `mode`) so `notify` can restart the right workflow
  without reading the downstream repo's config.
- Kept in the issue comment rather than a committed ledger or database, matching
  the existing state model.

## Command and workflow

New CLI subcommand:

```
opencode-ci upstream notify [--repo OWNER/NAME] [--issue N]
  [--token-env UPSTREAM_TOKEN] [--dispatch-workflow W] [--dispatch-ref R]
  [--dispatch-mode M] [--dry-run] [--json]
```

`--repo`/`--issue` identify the **upstream** issue and default to
`GITHUB_REPOSITORY` and the issue number from `GITHUB_EVENT_PATH`. Tokens:

- local token (`GH_TOKEN`/`GITHUB_TOKEN`) reads the upstream issue and its
  dependents comment;
- `UPSTREAM_TOKEN` (the App installation token) is the cross-repository token
  used to read/update downstream tracking comments, labels and dispatch
  restarts. Without it, the local token is used (same-repo only).

Behaviour:

- issue still open (race) → no-op;
- closed completed → link state `resolved`, label/comment, dispatch restart;
- closed not planned → link state `wontfix`, label; no dispatch;
- missing dependents comment → no-op (third-party or not yet indexed);
- malformed/untrusted tracking comment or restart cap → `needs-human` label as
  in `poll`;
- attempts are persisted before dispatch and non-pending links are skipped, so
  replayed events are idempotent.

`upstream-notify.yml` is a reusable workflow (`workflow_call`, plus
`workflow_dispatch` for manual runs with inputs) that checks out the upstream
repo, mints the App token (optional; falls back to `GITHUB_TOKEN`), and calls
`Cairnstew-Projects/opencode-ci/upstream@main` with `mode: notify`. It never
requires an external receiver and never merges or closes anything.

`opencode-defaults.yml` gets `enable-notify` (default true): an `issues`
event with action `closed` routes to the `notify` job (and **not** to
`issue-fix`); `workflow_dispatch task=upstream-notify` is available for
manual verification. Caller workflows add `closed` to their `issues.types`.

## Security and invariants

- Deterministic Go performs every write; the model never calls GitHub.
- Upstream issues are still never edited by the notifier (only downstream
  source comments/labels and workflow dispatch).
- Bot-only parsing for both dependents and tracking comments where a
  cross-repository token acts.
- Per-issue `maxRestarts`, daily/per-run caps, and label priority are unchanged.
- `UPSTREAM_TOKEN` stays step-scoped; no artifacts or env leakage.

## Phases

### Phase 1 — this change (owned upstreams, no receiver)

- [x] Dependents store: marker, JSON, trusted parser, renderer, merge helpers.
- [x] `upstream file` / `upstream sweep`: record/update the dependents comment
  when an issue is filed or adopted (including dispatch defaults).
- [x] `upstream notify` command + Go tests for resolved, wontfix, restart cap,
  no-op/unknown, malformed/untrusted, duplicate replay, dry-run.
- [x] `upstream-notify.yml` reusable workflow; `upstream/action.yml` mode
  `notify`.
- [x] `opencode-defaults.yml` routing (`issues: closed`, `enable-notify`,
  `task=upstream-notify`); example/caller trigger update.
- [x] Docs: plan + `docs/upstream.md` command/flow notes.
- [x] Verification: unit tests; manual `workflow_dispatch` notify run against a
  test upstream issue; closed-event run on a real owned upstream issue.

### Phase 2 — reduce polling, harden the loop

- [ ] Backfill dependents comments for pre-existing `pending` links (the first
  poll pass or a one-shot `upstream init`/backfill action).
- [ ] Drop per-repo `watch-cron` frequency for owned upstreams; keep a sparse
  reconciliation poll for third-party links only (or a central poller in the
  control repo).
- [ ] Optional: notify on `issues: reopened` to flip resolved links back to
  pending (and include it in the docs table and tests if adopted).

### Phase 3 — general upstream update broadcasts

Separate from issue resolution: a central subscription registry
(`upstream.subscriptions`: downstream repo -> upstream repo, optional event
filter) and one digest issue per downstream repo (label `upstream:updates`) that
appends comments per release/event, deduped by tag/SHA. Delivered by
`opencode-ci upstream broadcast`, reusable `upstream-broadcast.yml`, and the
`release: published` trigger through `opencode-defaults.yml`. Not part of the
issue-close trigger.
