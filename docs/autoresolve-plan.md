# Auto-resolve and close sweep issues and automation PRs

Status: **implemented** (2026-12-31). Phases 1–6 landed as separate commits.
Scope: `internal/failures`, `internal/repair`, `internal/config`,
`internal/github`, `schema/opencode-ci.schema.json`, `.github/workflows`,
`scripts/janitor.sh`, `docs`.

## 1. Gap

Sweep-filed `ci-failure` issues pile up open across the org and every
`opencode/issue-*` PR that loses its race sits conflicting until a human closes
it. Live state on 2026-12-31:

| Repo | Open issue | Failed workflow | Latest failed run |
|---|---|---|---|
| `ticker-ml` | #50 | `opencode ci` (push) | 2026-12-31T01:32:53Z |
| `ticker-ml` | #51 | `opencode ci` (workflow_dispatch) | 2026-12-30T17:04:00Z |
| `nixos-config` | #286 | `opencode ci` (workflow_dispatch) | 2026-12-30T17:04:02Z |
| `spotify-toolkit` | #13 | `opencode ci` (workflow_dispatch) | 2026-12-30T17:03:57Z |

`OPENCODE_FAILURE_REPAIR=true` is set in all three repositories, so this is not
a kill switch. In `ticker-ml`, PR #47 (`opencode/issue-44`, `Fixes #44`) became
`CONFLICTING` after #43 merged, its checks went `SKIPPED`, and it had to be
closed by hand as superseded.

## 2. Root causes

| # | Cause | Evidence |
|---|---|---|
| R1 | Repair never selects an issue whose failed workflow is `opencode-ci.yml`. | `internal/repair/repair.go:44-53` (`DefaultSkipWorkflows`), `:176-179`. Live log: `failures repair: open=3 selected=49 dispatched=true escalated=false attempt=1 issue=49 skipped=2` — #50/#51 skipped. |
| R2 | Repair dispatches at most **one** issue per repo per day. | `internal/repair/repair.go:32` (`DefaultMaxPerDay = 1`), `:190-193`. |
| R3 | Sweep-created issues never fire `issues: opened`, so `opencode-issue.yml` only ever runs via `failures repair`. | `opencode-failures.yml:71-85` files with `GITHUB_TOKEN`; GitHub suppresses events from that token. |
| R4 | A sweep issue is closed only when the failed run **ages out of the 24 h window**, not when the workflow passes again. | `internal/failures/issue.go:397-433` (`closeRecovered` checks window membership, not a newer green run). |
| R5 | Manual early close makes the sweep **re-file a duplicate**, because dedupe only lists *open* issues. | `internal/failures/issue.go:142` (`ListOpenIssues`). #48/#45 closed 02:01/01:55; #50/#51 created 13:30 for the same failed runs. |
| R6 | `opencode/issue-*` PRs are excluded from both `pr-review` and `pr-sync`, leaving conflicts with no owner. | `opencode-pr-review.yml:93,194`, `opencode-pr-sync.yml:143`. PR #47 `mergeable: CONFLICTING`, checks `SKIPPED`. |
| R7 | Nothing closes a duplicate/superseded PR when its issue closes or another fix lands. | PR #47 closed by hand with "Superseded by merged PR #43". Janitor only closes after 24 h stale or retired branch names (`scripts/janitor.sh:80-140`). |

## 3. Goals and non-goals

**Goals**

- Close a sweep issue as soon as a newer **green** run proves the workflow
  passes again, instead of waiting for the rolling window to age out (R4).
- Respect a human/automation close: a closed issue whose recorded `latest` run
  still covers the failure is not re-filed (R5).
- Make `opencode-ci.yml` failures eligible for repair and allow more than one
  dispatch per day within a configurable bound (R1, R2).
- Give `opencode/issue-*` PRs an owner for conflicts and a merge path after a
  sync (R6).
- Close superseded/duplicate `Fixes #<n>` PRs when the issue settles (R7).
- Keep the loop-safety invariants: sweep never dispatches, repair stays bounded
  by attempts + per-day cap + guardrails, protected paths untouched, no
  force-push, every automatic write explains itself in a comment.

**Non-goals**

- No new cron; reuse the existing `opencode-failures.yml` /
  `opencode-failure-review.yml` schedules and `workflow_run` triggers.
- No change to usage-gate, autofix day cap, or breaker semantics.
- No auto-resolution of protected-file conflicts (`.github/`, `.opencode-ci.json`,
  `prompts/`, `opencode.json`) — those still become `needs-human`.
- No auto-merge of arbitrary human PRs; `opencode-pr-review.yml` ownership is
  unchanged except for the conflict-sync path.

## 4. Design

### 4.1 Fast recovery detection (`failures`)

Add a recovery pass to the sweep collection, computed from green runs in the
same window:

- New `github.Client.ListWorkflowRuns` usage with `status=success`, bounded by
  `failures.maxRuns` and capped at `failures.maxRunDetails` (one query, same
  shape as the existing `completed` startup-failure query).
- For each failure group `g` with latest failed run `f := g.Latest()`:
  - `g` is **recovered** if there is a successful run `r` with
    `r.Name == g.Workflow` (case-insensitive), `r.HeadBranch == g.Branch`,
    `r.CreatedAt >= f.CreatedAt` and either `r.Event == g.Event` or
    `r.Event` is `push`/`schedule` (a healthy push/schedule run on the same
    branch proves the workflow works; this lets the `workflow_dispatch` group
    #51/#286/#13 recover after the fix merges).
  - `workflow_dispatch` successes never recover a *different* event's failure
    (too easy to fake by an unrelated manual dispatch).
- Carry `Recovered bool` + `RecoveredRun Run` on `failures.Failure`,
  `CollectOptions` unchanged; a new pure helper `MarkRecovered(groups, successRuns)`
  keeps the logic unit-testable.
- `failures.File`: a recovered group is **not** in `current` and is not
  updated; `closeRecovered` closes it with the existing
  `<!-- opencode-ci:ci-failure-recovered -->` comment and reason `completed`,
  additionally naming the green run URL. Respect `--no-close` /
  `failures.closeResolved=false` as today.
- Keep the 24 h age-out close as the backstop for a group that stops failing
  without any green run (e.g. workflow deleted).

### 4.2 No respawn after close (`failures`)

Make the dedupe lookup consider closed issues carrying the same marker:

- Add `ListIssues(ctx, repo, label, state, max)` for `state=all` (keep
  `ListOpenIssues` as a thin wrapper so other callers stay unchanged).
  `github.Issue` already carries `State` and `StateReason`.
- `File` loads open issues for updates (unchanged) **plus** closed issues for
  duplicate suppression:
  - closed issue with same marker `key` and recorded `latest >= g.Latest().ID`:
    skip creating/updating and count it `Skipped` with a warning
    `"closed issue #n already covers latest run"` — a human closing during the
    24 h window is honoured (fixes R5);
  - closed issue with `latest < g.Latest().ID`:
    - `state_reason == "completed"` (sweep recovered it, then it regressed):
      reopen it and update (reuse the number, keep history);
    - `state_reason == "not_planned"` (human or issue-fix declared it invalid):
      open a fresh issue only for the **new** failed run, with a body link to
      the closed predecessor.
- Mirror the decision in `FileResult` (`Reopened int`, `IssueRef.Action =
  "reopened"`).

### 4.3 Repair eligibility and caps (`repair`)

- Remove `opencode-ci.yml` from `DefaultSkipWorkflows()` — a repair cannot edit
  automation workflows anyway (`opencode-issue.yml:204-224` protects
  `opencode-*`/`upstream-*`), and skipping the dispatcher target is what made
  every open issue in the org permanently ineligible. Keep
  `opencode-failures.yml`, `opencode-failure-review.yml`, `opencode-health.yml`,
  `opencode-janitor.yml`, `opencode-upstream-sweep.yml` skipped (the sweep and
  maintenance loops stay self-referential-safe).
- Add `failures.repair` config (`maxPerDay`, `maxAttempts`), default
  `maxPerDay: 2`, `maxAttempts: 2`; wire into `cmdFailuresRepair` defaults
  (flags still override), schema, config validation, `docs/configuration.md`.
- Keep selection deterministic (lowest issue number, skip `needs-human`, skip
  already-attempted run, escalate at the attempt cap). One issue may be
  dispatched per pass; the cap only bounds the daily total.
- Optionally add `--max-per-day`/`--max-attempts` inputs to
  `opencode-failures.yml` so a repo can override from the caller.

### 4.4 Own `opencode/issue-*` conflicts (`pr-sync`)

- Remove the `opencode/issue-*` exclusion from `opencode-pr-sync.yml:142-144`
  (it stays excluded from `opencode-pr-review.yml` event review; the issue
  workflow still owns the merge).
- After a successful sync push on an `opencode/issue-*` PR, dispatch the
  existing merge path: `gh workflow run opencode-ci.yml -f task=pr-review
  -f pr-number=<n>` (the same fallback `opencode-issue.yml:592-601` uses). The
  `workflow_dispatch` path bypasses the PR-event eligibility filter, so
  `opencode-pr-review.yml` reviews/merges the synced branch once checks are
  green. Protected-file conflicts still abort before model spend and label
  `needs-human`.
- Update `docs/autofix.md:52-55` eligibility text and the janitor comment
  wording.

### 4.5 Close superseded/duplicate PRs

- New step in `opencode-issue.yml` after "Settle the issue state" (and in the
  issue workflow's `invalid` + post-merge paths): when an issue is closed or
  resolved, find open PRs in the repo whose body matches
  `(close[sd]?|fix(e[sd])?|resolve[sd]?)\s+#<issue>` or whose head is
  `opencode/issue-<issue>`; close any that are not the PR that just merged,
  with a comment `Superseded: #<issue> is already resolved.` Do **not** close
  PRs labelled `needs-human` unless the issue itself was declared `invalid`
  (then it is a human-visible duplicate).
- New step in `opencode-pr-review.yml` after a successful merge: same scan,
  excluding the just-merged PR, so two fixes for the same issue cannot both
  linger.
- Add a `github.ListOpenPullRequests` + `ClosePullRequest` helper if the shell
  scan gets unwieldy; prefer `gh pr list --search` in the workflow step to
  match the existing style.

## 5. Phased implementation

Status: **all phases implemented**.

One logical commit per phase; every phase keeps `go test ./...` green and
adds regression tests named for the failure mode.

### Phase 1 — Fast recovery close (`failures`) — done
Files: `internal/failures/{failures.go,issue.go}`, `internal/failures/*_test.go`,
`internal/cli/failures_cmd.go`, `internal/github/workflows.go`,
`docs/failures.md`.
- Add `MarkRecovered` + success-run fetch; carry `Recovered`.
- `File` excludes recovered groups from `current`; `closeRecovered` comments
  the green run.
- Tests: recovered closes with recovered comment; a green `workflow_dispatch`
  success does **not** recover a `push` failure; a green `push` succeeds after
  a failed `workflow_dispatch`; truncated success listing falls back to age-out
  only.
- Validate: `go test ./internal/failures/... ./internal/cli/...`.

### Phase 2 — Closed-issue dedupe (`failures`) — done
Files: `internal/github/issues.go` (+test),
`internal/failures/{issue.go,issue_test.go}`, `internal/cli/failures_cmd.go`.
- `ListIssues(state=all)`; closed-marker lookup; reopen on `completed` regression;
  fresh issue on newer run after `not_planned`; skip when latest run covered.
- Tests: closed `completed` with same latest → no create; closed `not_planned`
  same latest → no create; newer run after close → new issue/reopen; existing
  open-issue behaviour unchanged.
- Validate: replay ticker-ml state (#48/#45 closed; 13:30 sweep must not create
  #50/#51).

### Phase 3 — Repair eligibility and config (`repair`, `config`) — done
Files: `internal/repair/{repair.go,repair_test.go}`,
`internal/config/{config.go,config_test.go}`,
`schema/opencode-ci.schema.json`, `internal/cli/failures_repair.go`,
`docs/{failures.md,configuration.md}`.
- Drop `opencode-ci.yml` from skip list; keep maintenance workflows skipped.
- Add `failures.repair.{maxPerDay,maxAttempts}` with defaults and validation;
  CLI flags override config.
- Tests: `opencode-ci.yml` selected; `opencode-failures.yml` skipped;
  per-day cap honoured with two eligible issues; config default 2.
- Validate: `./bin/opencode-ci failures repair --dry-run` against a repo with
  two `opencode ci` issues.

### Phase 4 — `opencode/issue-*` conflict ownership (`pr-sync`) — done
Files: `.github/workflows/opencode-pr-sync.yml`, `scripts/janitor.sh`,
`docs/autofix.md`, `docs/defaults.md`.
- Allow `opencode/issue-*` in pr-sync eligibility; dispatch `task=pr-review`
  after a successful sync push on those branches.
- Tests: `.github/workflows/opencode-selftest.yml` / `scripts/check-workflows.sh`
  if covered; add an example assertion in the workflow selftest if present.
- Validate: `nix flake check --no-build`, `./bin/opencode-ci prompt lint --strict prompts/`,
  and a dry-run of the eligibility script against a mocked PR payload.

### Phase 5 — Superseded PR cleanup (`opencode-issue.yml`, `opencode-pr-review.yml`) — done
Files: `.github/workflows/opencode-issue.yml`,
`.github/workflows/opencode-pr-review.yml`, `docs/autofix.md`.
- Close duplicate `Fixes #<n>` PRs on issue settle and on merge; preserve
  `needs-human` unless the issue was `invalid`.
- Validate with `actionlint`/shellcheck and `scripts/check-workflows.sh`.

### Phase 6 — Docs and runbook — done
Files: `docs/failures.md`, `docs/autofix.md`, `docs/configuration.md`,
`README.md` (if it describes issue lifecycle).
- Document the lifecycle table rows: recovered → closed on green run; closed
  issue respected; `not_planned` + new run behavior; repair eligibility;
  conflict ownership for `opencode/issue-*`.

## 6. Config and schema additions

```json
{
  "failures": {
    "repair": {
      "maxPerDay": 2,
      "maxAttempts": 2
    }
  }
}
```

- `config.Failures.Repair` struct with `MaxPerDay`, `MaxAttempts` default `2`.
- Validation: `> 0`, `maxAttempts <= 10`, `maxPerDay <= 20` (bounded).
- Update `schema/opencode-ci.schema.json` (`failures.repair`) and
  `docs/configuration.md`; keep `additionalProperties: false`.

## 7. Validation matrix

| Action | Command |
|---|---|
| Unit + race | `just test` (`go test ./... -race -count=1`) |
| Build | `just build`, `go build ./...`, `go vet ./...` |
| Workflows | `scripts/check-workflows.sh`, `nix flake check --no-build` |
| Prompts | `./bin/opencode-ci prompt lint --strict prompts/` |
| Replay sweep | `./bin/opencode-ci failures list --since 24h --json` on `ticker-ml` |
| Replay filing | `./bin/opencode-ci failures file --dry-run --json` on `ticker-ml` |
| Replay repair | `./bin/opencode-ci failures repair --dry-run --json` on each repo |
| Live smoke | same three on one repo, then confirm no duplicate, fast close, and one eligible dispatch |

## 8. Acceptance

- `ticker-ml` #50/#51 close without a new duplicate once the workflow is green;
  closing #48/#45 at 02:01 would no longer spawn #50/#51.
- `nixos-config` #286 and `spotify-toolkit` #13 close on the next sweep after
  their green run, not after 24 h.
- `failures repair` selects `opencode-ci.yml` issues (within the daily cap)
  instead of skipping all of them.
- A conflicting `opencode/issue-*` PR is synced and dispatched for review;
  a superseded one is closed automatically when the issue settles.
- Existing loop-safety tests stay green; sweep still never dispatches, repair
  still bounded by attempts/day cap/breaker.

## 9. Risks and rollback

- **Recovery false positive** (green run unrelated to the failure): mitigated
  by workflow+branch match, `created_at >= failed`, and excluding
  cross-event `workflow_dispatch` success. Backstop: issue still re-files only
  on a newer failed run.
- **Repair loop on `opencode ci` failures**: bounded by maxAttempts (2),
  per-day cap (2), rolling day cap, red-merge breaker, protected workflows, and
  `issue-fix`'s own verdict/close rules.
- **Closed-issue dedupe hiding a real regression**: only skipped when the
  closed issue's recorded run id is >= the failing run; any newer failure
  re-files or reopens.
- Rollback is per phase: revert the phase commit; each is independent, and the
  config defaults preserve current behaviour except where a phase explicitly
  changes it.

## 10. Open questions

- Should `failures.repair.maxPerDay` stay `1` for low-traffic repos and be
  raised per-repo via `.opencode-ci.json` (recommended) or default to `2`?
- For `not_planned` issues with a newer failed run, do we prefer a fresh issue
  or reopening? Plan says fresh issue so the human's "not planned" decision is
  not silently reversed.
- Should unified PR cleanup live in a small CLI command
  (`opencode-ci pr close-duplicates --issue <n>`) instead of inline shell in
  two workflows? Plan keeps shell first and extracts if a third caller appears.
