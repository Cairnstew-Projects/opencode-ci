# Operations runbook

Day-to-day operations for the `Cairnstew-Projects` automation network. The
central control repository is `Cairnstew-Projects/opencode-ci`; the explicit
health/dead-man workflow and PR janitor live there so a broken caller can still
be detected.

## Health and alerts

- Explicit scheduled health workflow: `.github/workflows/opencode-health.yml`
  (daily 04:47 UTC; read-only reporting only).
- Explicit scheduled PR janitor: `.github/workflows/opencode-janitor.yml` (daily
  04:53 UTC). It is split from health so mutating cleanup can be independently
  enabled, disabled, and audited.
- Explicit scheduled productive work: `.github/workflows/opencode-scheduled.yml`
  (daily 18:11 UTC; calls the defaults router with fixed `schedule-group: day`
  and `mode: apply`; `.opencode-ci.json` `schedules.day` disables `implement`,
  sets harden's anchored every-other-day cadence, and runs docs weekly Monday).
- Explicit automatic failure reviewer: `.github/workflows/opencode-failure-review.yml`
  (daily 05:41 UTC plus failed `workflow_run`s; files/dedupes `ci-failure`
  issues, runs `ci-review`, files upstream defects, and dispatches bounded
  `issue-fix` repairs when `OPENCODE_FAILURE_REPAIR=true`).
- Alert issue: open issues labelled `ops:alert` in `opencode-ci`. A single
  issue is updated while alerts persist and closed when the next run is clean.
- Optional webhook: repository secret `OPENCODE_HEALTH_WEBHOOK` receives the
  same Markdown report.
- Variable audit: the App token cannot read Actions variables. Set repository
  secret `OPENCODE_HEALTH_VARS_TOKEN` to a fine-grained token with repository
  `Variables: Read` (or an equivalent token) to enable missing-variable and
  pause-variable checks. Without it the report warns rather than alerts.
- Self-referential guard: the health workflow is excluded from the failure
  sweep (`failures.excludeWorkflows`), and the report ignores its own
  `ci-failure` issue, so an alert cannot latch health red forever. The report's
  App token requests `Pull requests: Read` so the stale-PR check is real.
- Manual run: `gh workflow run opencode-health.yml -R Cairnstew-Projects/opencode-ci`.

The health report covers the org repositories resolved from `repo-connect.toml`
plus the explicit control repository (`opencode-ci`, `tickerkit`, `ticker-ml`,
`ticker-news-signals`, `researcher-python`, `Cairnstew-Projects.github.io`,
`paper-handler`, `spotify-toolkit`): workflow enabled, event-caller shape and retired-schedule
drift, task-input shape, missing context files, optional explicit
`opencode-scheduled.yml` shape when present, open
`ci-failure`/`needs-human` issues, stale `opencode/*` PRs, production
environment protection, and the weekly canary. It does not assume every
repository has crons or a recent scheduled `opencode-ci.yml` run. The separate
`opencode-janitor.yml` workflow runs `scripts/janitor.sh`, which dispatches
`task=pr-sync` for non-stale conflicting stable automation PRs, closes stale
conflicting automation PRs, closes stale per-run automation branches, updates
behind Dependabot branches, and squash-merges green Dependabot PRs.

### Deterministic status CLI

For a machine-readable, read-only status of the same inventory — plus
deterministic metrics such as OpenCode Go usage percentages, opencode run
success/failure ratios, open PR status-check coverage, and stale-PR counts — use
the Go CLI instead of the shell report:

```bash
opencode-ci network status --json --now 2026-12-24T12:00:00Z --usage-file usage.json
opencode-ci network usage --since 24h --json   # per-repository usage from run artifacts
opencode-ci network repos
opencode-ci network checks
```

`network status` derives the repository list from `repo-connect.toml`, sorts
all checks and metrics, never mutates GitHub, and reuses `gate` thresholds for
usage. `network usage` reads the per-run artifacts (`run.json`,
`usage-before/after.json`, `events.ndjson`) to attribute usage to each
repository with timestamps and daily buckets. See [`network.md`](network.md)
for the checker list, metric names, JSON schema, determinism rules, and exit
codes.

### Explicit schedule allowlist

Only the following repository-owned workflows may declare `on.schedule`;
`scripts/check-workflows.sh` fails if another workflow or example adds one, or
if `opencode-defaults.yml` reintroduces cron inputs or `github.event.schedule`
matching:

- `.github/workflows/opencode-scheduled.yml` — explicit productive daily work
- `.github/workflows/opencode-failure-review.yml` — automatic failure review + bounded repair
- `.github/workflows/opencode-health.yml` — read-only health/dead-man report
- `.github/workflows/opencode-janitor.yml` — PR janitor maintenance
- `.github/workflows/opencode-canary.yml` — spend-free weekly canary
- `.github/workflows/security.yml` — weekly secrets/action lint scan

Example templates with a documented explicit schedule:
`examples/repo-scheduled.yml`, `examples/ci-failures.yml`,
`examples/failure-review.yml`, `examples/nightly-docs.yml`. Examples are copied
into a repository only when that repository deliberately opts into the schedule.

Optional health heartbeat configuration: set repository variable
`HEALTH_EXPECTED_WORKFLOWS` to a comma/space-separated list of
`workflow.yml[:max_hours]` (for example
`opencode-scheduled.yml:26,opencode-health.yml:26,opencode-janitor.yml:26,opencode-canary.yml:192`)
to check those explicit schedules for a successful recent run. The canary
freshness window defaults to 192h and is configurable with
`HEALTH_CANARY_MAX_AGE_HOURS`.

## Emergency pause (kill switch)

Set `OPENCODE_CI_PAUSED=true` as a repository or organization variable. Every
defaults-routed job, the publisher workflows, and the subscriber receiver
workflows exit with a notice instead of running; no workflow edit is needed.

```bash
# One repository
gh variable set OPENCODE_CI_PAUSED --body true -R Cairnstew-Projects/ticker-ml

# Organization-wide (covers all org repos)
gh variable set OPENCODE_CI_PAUSED --org Cairnstew-Projects --body true
```

Resume by setting it to `false` or deleting it:

```bash
gh variable delete OPENCODE_CI_PAUSED -R Cairnstew-Projects/ticker-ml
gh variable delete OPENCODE_CI_PAUSED --org Cairnstew-Projects
```

The health report alerts while a repository is paused.

For a narrower stop of the automatic issue/PR/generator paths, set
`OPENCODE_AUTOFIX_ENABLED=false` (repository or organization variable). The
issue, PR-review, and scheduled feature/harden/docs model runs then skip, while
the failure sweep and manual `workflow_dispatch` paths remain available except
when `OPENCODE_CI_PAUSED` is set. Automatic fixes also keep their own circuit
breaker on the `opencode/autofix-state` branch; an open
`opencode-autofix-breaker` issue means an operator should inspect the state
branch and clear it before re-enabling. See [`autofix.md`](autofix.md).

## Weekly canary and game-day checks

`opencode-canary.yml` runs Monday 03:13 UTC (spend-free): OIDC exchange + usage
gate, App token mint + workflow read, `upstream doctor`, and repo-connect
`validate`, `route`, `doctor --live`, and offline `simulate` checks. The health
report alerts if no successful canary ran in 8 days. Manual run:

```bash
gh workflow run opencode-canary.yml -R Cairnstew-Projects/opencode-ci
```

Spend-incurring game-day checks are manual and budget-gated:

```bash
# ci-review dry run, manual upstream sweep, and replay missed upstream events
gh workflow run opencode-ci.yml -R Cairnstew-Projects/opencode-ci -f task=ci-review
gh workflow run opencode-upstream-sweep.yml -R Cairnstew-Projects/opencode-ci -f dry_run=true
gh workflow run opencode-upstream-publish.yml -R Cairnstew-Projects/opencode-ci \
  -f issue=<number> -f action=closed -f state_reason=completed
# Replay a missed release digest event
gh workflow run opencode-release-publish.yml -R Cairnstew-Projects/opencode-ci \
  -f tag=v1.2.3 -f url=<release-url> -f title="Release 1.2.3"

# PR review smoke test: open a scratch PR (or pick an open PR) and dispatch
gh workflow run opencode-ci.yml -R Cairnstew-Projects/ticker-ml \
  -f task=pr-review -f pr-number=<pr-number>
# Recover a conflicting PR (remove needs-human first if present)
gh workflow run opencode-ci.yml -R Cairnstew-Projects/ticker-ml \
  -f task=pr-sync -f pr-number=<pr-number>
```

Clean up scratch issues/PRs after the exercise. Do not run these from a fork or
on a workflow file that has not passed CI.

## Manual maintenance and fallback poll

- Upstream proposal filing is manual: `gh workflow run opencode-upstream-sweep.yml -R Cairnstew-Projects/opencode-ci -f dry_run=false` (run with `dry_run=true` first).
- Upstream polling for missed events or third-party repos is a manual fallback: copy `examples/upstream-watch.yml` and invoke it with `gh workflow run <watch-workflow>.yml -R <repo>`. Event-driven receivers are the primary path.
- Failure review is explicit per repository: copy `examples/failure-review.yml` (failed-`workflow_run` + daily schedule + bounded repair) and set `OPENCODE_FAILURE_REPAIR=true`, or use `examples/ci-failures.yml` / `gh workflow run opencode-ci.yml -f task=failures`. `failures`/`ci-review` are not part of a hidden daily route. Upstream findings recorded by the reviewer/repair are filed via `OPENCODE_UPSTREAM_MODE` (network repos use `file` with the scoped `OPENCODE_UPSTREAM_REPOS` allowlist so opencode-ci-related failures file into opencode-ci).

## OIDC credential rotation

The OpenCode Console credential is an OAuth client id (`sk_...`), not a secret;
the environment-scoped GitHub job exchanges its OIDC token for a one-hour key.

1. Link the new Console credential to the same GitHub identity/environment
   (production or `pr-review` as applicable).
2. Update `oidc-client-id` / `pr-oidc-client-id` in the caller workflow(s) via
   PR; the shared org client id is currently in each caller's `with:` block.
3. Run `opencode-canary.yml` (OIDC + usage gate) and a small `gate` run on a
   production caller to verify the exchange.
4. Revoke the old Console credential after the canary and an explicit scheduled run pass.

If exchange fails with `invalid_grant`, check the GitHub identity link, the
environment name, and the client id before rotating again.

## GitHub App key rotation

The App is currently `opencode-ci-network` (App id `6184380`). The App private
key is stored as `OPENCODE_CI_APP_PRIVATE_KEY` in the repositories that need
it; `OPENCODE_CI_APP_ID` is a repository variable (org variable if set).

1. As the App owner: **Settings → Developer settings → GitHub Apps →
   `opencode-ci-network` → Private keys → Generate a private key**. Keep the
   downloaded PEM `0600` and do not commit it.
2. Install the new key as a secret in every repository that runs App jobs:

   ```bash
   gh secret set OPENCODE_CI_APP_PRIVATE_KEY --repo OWNER/REPO < app.private-key.pem
   ```

3. Verify with `gh workflow run opencode-canary.yml -R Cairnstew-Projects/opencode-ci`,
   `gh workflow run opencode-health.yml -R Cairnstew-Projects/opencode-ci`, and
   `gh workflow run opencode-janitor.yml -R Cairnstew-Projects/opencode-ci`
   (health/janitor App mint).
4. Delete the old private key in the App settings after those pass. If a job
   reports 401/403, check that the installation has accepted the requested
   permissions (Settings → Applications → the App → Configure).

If a key is leaked, pause automation with the kill switch, rotate immediately,
and review the App's audit log/installation activity.

## App ownership recovery and org migration

`opencode-ci-network` is currently owned by the personal account `Cairnstew`
and installed on the org. The org-owned migration is a
manual GitHub UI step:

1. Create a new GitHub App owned by `Cairnstew-Projects` (or transfer ownership
   from the App's Advanced settings) with repository permissions: `Actions:
   Read and write`, `Contents: Read and write`, `Issues: Read and write`,
   `Pull requests: Read and write`, `Metadata: Read`, `Workflows: Read and
   write` (required for issue-fix to push fixes to workflow files).
2. Install it on the org repositories.
3. Update `OPENCODE_CI_APP_ID` and the `OPENCODE_CI_APP_PRIVATE_KEY` secret
   (and any other App secret name in callers) in every repository.
4. Run `opencode-canary.yml`, `opencode-health.yml`, and `opencode-janitor.yml`;
   then remove the old App installation and key.

Recovery if the personal owner account is unavailable: a GitHub organization
owner must create a replacement org-owned App following the steps above and
update the variables/secrets; the old App installation can be removed by an org
admin. Keep break-glass access to the organization owner account documented
outside this repository.

## Bad reusable-workflow rollback

1. Set `OPENCODE_CI_PAUSED=true` (organization or repository) to stop work.
2. Revert the bad commit through a PR on `main`:

   ```bash
   git checkout -b revert/<short-sha> origin/main
   git revert --no-edit <sha>
   git push -u origin revert/<short-sha>
   gh pr create -R Cairnstew-Projects/opencode-ci --base main \
     --head revert/<short-sha> --title "revert: <sha>"
   ```

   Merge after required checks pass. Callers reference the reusable workflows
   at `@main` today; once a release tag rollout is active, update the pinned
   tag/input in callers instead.
3. Emergency bypass only if `main` cannot be repaired through CI: an org owner
   temporarily changes the `main-protection` ruleset in **Settings → Rules**
   (or the API), lands the revert, re-enables the ruleset, and verifies
   branch/environment protection immediately afterwards.

## Branch and environment protection checks

```bash
for r in opencode-ci tickerkit ticker-ml ticker-news-signals researcher-python Cairnstew-Projects.github.io paper-handler spotify-toolkit; do
  echo "== $r =="
  gh api "repos/Cairnstew-Projects/$r/rulesets" \
    --jq '.[] | "\(.name) enforcement=\(.enforcement) target=\(.target)"'
  gh api "repos/Cairnstew-Projects/$r/environments/production" \
    --jq '{protection_rules, deployment_branch_policy}'
done
```

Expected: every branch ruleset requires a PR, linear history, block force
push/delete, and the repository's CI checks; each `production` environment has
a custom branch policy for the default branch (`main`, or `master` for
`researcher-python` and `paper-handler`) plus release tags where applicable. `pr-review`
environments stay unprotected so PR-event jobs can use the PR credential.

## Local/CI drift checks

```bash
bash scripts/check-workflows.sh     # App token scopes, external SHA pins, explicit-schedule allowlist
nix run nixpkgs#actionlint -- .github/workflows/*.yml examples/*.yml
nix run nixpkgs#zizmor -- --min-severity medium .github/workflows examples
nix run nixpkgs#check-jsonschema -- --schemafile schema/opencode-ci.schema.json \
  .opencode-ci.json examples/opencode-ci.json
```

The same checks run in CI; the central health report also checks caller
workflow drift and the explicit-schedule contract across the org repositories.
