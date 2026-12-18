# Unattended-operation hardening plan

Status: P0 implementation in progress. Goal: leave the seven repositories running
for long periods without silent stops, stuck PRs, or unbounded blast radius.
Each section lists the gap, the hardening, and the acceptance check.

## 1. Health, heartbeat, and dead-man switch

**Gap:** budget-gate blocks export `Skipped (budget)` as a warning and exit 0;
`failures` never reports its own absence; no cross-repo health rollup or
external alert.

**Plan**
- [x] Central scheduled `opencode-health.yml` in the control repo checks every
  managed repo: workflow enabled, last successful scheduled run age, open
  `ci-failure`/`needs-human` counts, stale automation PRs, required variables,
  production environment protection, and dispatches an alert issue plus
  optional webhook.
- [ ] Make a green budget skip visible in the health report (gate.json/reason
  persisted or emitted as an issue comment in the repo).
- [ ] External monitor/watchdog on the heartbeat (issue/check) so a broken
  health workflow itself alerts.

**Acceptance:** one scheduled run reports PASS/FAIL for all seven repos; a stale
or disabled workflow, open failure issue, and missing variable each produce a
red run and an alert issue; optional webhook receives the summary.

## 2. Bounded auto-repair loop

**Gap:** failure sweep is observe-only; failure issues are bot-authored and
never enter `issue-fix`; `ci-review` output is only an artifact.

**Plan**
- [x] Post the `ci-review` response as an issue comment (not just artifact).
- [x] Add an opt-in bounded repair dispatcher: select at most one open
  `ci-failure` issue per repo per day, skip `needs-human` and the sweep/CI
  workflow itself, dedupe by latest run id, dispatch `issue-fix` in `fix` mode,
  and record the attempt in a comment marker.
- [x] Escalate after `maxAttempts` (label `needs-human`) and recover when the
  workflow passes again.
- [x] Never allow repair to edit `.github/` or `.opencode-ci.json` (existing
  protected-path restore remains authoritative).

**Acceptance:** a synthetic failure issue dispatches once per latest run id,
stops at the attempt cap, and never dispatches for `needs-human`.

## 3. PR pipeline: no dead ends or pile-up

**Gap:** docs PRs use `GITHUB_TOKEN` and never dispatch review; issue-fix and
pr-review merge retry only ~25s and can strand approved PRs; scheduled
generators create a new `*-<run_id>` branch/PR every run.

**Plan**
- [x] Docs workflow mints the App PR token and dispatches `task=pr-review`
  (matching feature/harden); add `actions: write` to docs job permissions.
- [x] Extend issue-fix and pr-review merge waits to ~10 minutes for required
  checks; issue-fix dispatches `pr-review` as a fallback when it cannot merge.
- [x] pr-review fix pushes use the repo-scoped App token (with fallback
  warning), so the follow-up commit's checks run without approval.
- [x] Reuse stable generator branches (`opencode/feature`, `opencode/harden`,
  `opencode/docs`).
- [x] Add a scheduled janitor for stale/conflicting automation PRs.
- [x] Auto-merge green Dependabot updates or surface them in the janitor.

**Acceptance:** docs and issue-fix PRs enter the review/merge path; protected
branch PRs merge once checks complete; repeated daily runs update one PR per
generator instead of accumulating.

## 4. Trust, credentials, and environment protection

**Gap:** production/pr-review environments have no protection rules; App is
personally owned/public with broad grants; tokens are inconsistently scoped;
caller variables drift across repos.

**Plan**
- [ ] Create/provision an org-owned App for org repos (all seven, including the
  site).
- [x] Request explicit `permission-*` scopes and `repositories:` on every
  `create-github-app-token`; derive subscriber scopes from `repo-connect.toml`.
- [x] Protect `production` environment to `main`/`v*`; keep `pr-review`
  branch-appropriate; document OIDC/App rotation and break-glass in
  `docs/runbook.md`.
- [x] Add a caller/config drift check (vars + workflow inputs) to CI and the
  central health report (static token-scope guard + caller workflow audit;
  variable audit uses optional `OPENCODE_HEALTH_VARS_TOKEN`).

**Acceptance:** no workflow can mint a wider token than it uses; production
environment rejects non-main refs; drift check fails on missing/mismatched vars.

## 5. Supply chain and rollout control

**Gap:** org allows all actions and does not require SHA pinning; reusable
workflows/action are pinned `@main`; `opencode` CLI defaults to `latest`.

**Plan**
- [x] Enforce SHA pinning (org setting) or pin all actions by SHA; restrict
  allowed actions to an allow-list (external actions SHA-pinned by CI guard;
  internal reusable refs are allow-listed until release-tag pinning).
- [x] Kill switch: `OPENCODE_CI_PAUSED=true` (repo/org variable) disables all
  defaults-routed jobs with a notice, without editing workflows.
- [ ] Release + pin reusable workflows to a version tag with staged rollout
  (canary repo first); pin `opencode-version` explicitly.
- [x] Add `actionlint`/`zizmor` coverage for all workflow files and a schema
  check for caller configs.

**Acceptance:** a bad reusable change is rollbackable by tag; paused variable
stops every defaults job; CLI/action versions are reproducible.

## 6. Branch protection baseline

**Gap:** only `opencode-ci` requires PR+checks; `ticker-news-signals` has no
required checks; `tickerkit`/`ticker-ml` have no protection.

**Plan**
- [x] Apply a baseline ruleset to every repo: require PR, required checks
  matching that repo's CI, linear history, block force pushes/deletions.
- [x] Verify `researcher-python` (`master`) required checks match its CI name
  (`ci`).

**Acceptance:** direct push to protected branches fails; automation merges only
after required checks.

## 7. Runtime resilience and state

**Gap:** GitHub client retries only 429/5xx (not 403 rate limits); usage fetch
has no retry/cache fallback; `ListComments` caps at 100 and can miss tracking/
dependents comments on long issues; `poll` treats any upstream 403 as permanent
`unavailable`; concurrent jobs race the budget snapshot; cache ledger is
best-effort.

**Plan**
- [x] Retry GitHub 403 rate-limit/Retry-After responses; retry transient usage
  fetch errors with backoff/Retry-After.
- [x] Paginate issue comments up to a high cap (1000) for tracking, dependents,
  digest dedupe, and failure comments.
- [x] Distinguish upstream `403` (error/retry) from `404/410` (unavailable) in
  `upstream poll`.
- [ ] Durable budget ledger/lock and serialized model jobs across repos.
- [x] Scheduled weekly `upstream backfill` + broadcast release reconciliation. (Retired 2026-12-18 by repo-connect fan-out and receiver idempotency; manual publisher replay replaces it.)

**Acceptance:** regression tests cover 403 rate-limit retry, usage retry,
multi-page comments, and poll 403; budget lock prevents concurrent overspend.

## 8. Operations and runbooks

**Plan**
- [x] Document kill switch, OIDC/App key rotation, App ownership recovery,
  bad-reusable rollback, and branch/environment protection checks
  (`docs/runbook.md`).
- [x] Periodic game-day/canary: OIDC exchange, App mint, upstream doctor and
  repo-connect validate/doctor/simulate in the weekly spend-free
  `opencode-canary.yml`; publisher replay and PR review smoke tests documented
  as manual game-day steps in `docs/runbook.md`.
- [x] Refresh stale docs (architecture credential claims, example pins, App
  permission comments).

**Acceptance:** runbook links verified from README/docs; scheduled canary
reports pass/fail in the health issue.
