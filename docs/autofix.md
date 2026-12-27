# Automatic issue fixing and autofix guardrails

`opencode-issue.yml` is fully headless by default: trusted human authors
(`OWNER`/`MEMBER`/`COLLABORATOR`) and bot authors (`issue.user.type == "Bot"`)
run `issue-fix` in `fix` mode on open/reopen. A fix follows the full loop —
branch, pull request, checks, merge, post-merge verification — without a human
label. `OPENCODE_ISSUE_AUTOFIX=false` (or `0`) restores read-only `review` mode.

`opencode-pr-review.yml` mirrors this for same-repo, non-draft PRs from trusted
authors or bots. Merging waits for PR checks to be green; a clean merge records
its post-merge CI outcome.

## PRs and scheduled generators

The same guard architecture covers PRs and the PR-generating workflows:

- `opencode-pr-review.yml` guards each run with fingerprint `pr-<n>` before the
  paid review step. Synchronize events from the bot's own fix commits therefore
  hit the per-PR attempt cap instead of looping forever.
- PRs labelled `needs-human` or `opencode-autofix-breaker` are skipped by the
  job and isolated from the per-PR concurrency group.
- Synthetic host-branch rollout PRs (`auto-merge: <host> → master`) are still
  reviewed, but `opencode-pr-review.yml` never squash-merges them: the
  host-branch loop owns the merge-commit merge its `--ff-only` sync relies on.
  A review fix is replayed onto the current remote head and pushed with
  retries, so a branch that advances or merges during the review cannot reject
  the commit; the verdict comment is posted even when no push is possible.
- Successful and red PR merges are recorded as `pr-<n>` merge events; three
  consecutive red merges trip the same breaker used by issues.
- Pre-merge PR checks must be green; post-merge push CI is verified and a red
  result labels the PR `needs-human`.
- `opencode-feature.yml`, `opencode-harden.yml`, and `opencode-docs.yml` call
  `autofix guard --fingerprint flow-<name> --no-attempt-cap` before their paid
  run. They count toward the rolling 24h cap and stop when the breaker is
  tripped, while not imposing a fixed per-flow attempt cap.

## Guardrails

State lives in `.opencode-ci/autofix-state.json` on the bot-owned branch
`opencode/autofix-state`, read and written only through the GitHub Contents API
(`opencode-ci autofix guard` / `autofix record`). It is never checked out into
the model's workspace, and the protected-path restore keeps `.github/`,
`.opencode-ci.json`, `prompts/` and `opencode.json` out of fixes. A sweep-filed
ci-failure is the one exception: it may patch the single non-automation workflow
file it names, while `opencode-*.yml` and `upstream-*.yml` automation workflows
stay protected.

- **Per-failure fingerprint cap.** Sweep-filed failure issues carry a
  fingerprint of workflow path + failing job names. Each fingerprint allows
  at most 10 attempts (`--max-attempts`); the next auto run is skipped and the
  issue gets `needs-human`. Human issues fall back to `issue-<n>`. A human
  adding the `opencode-fix` label explicitly overrides the per-fingerprint
  attempt cap, while the run still counts toward the rolling daily cap and
  red-merge breaker.
- **Rolling daily cap.** At most 50 auto-fix attempts per repository in a
  rolling 24h (`--max-per-day`, `--window-hours`), regardless of fingerprint
  and including scheduled generators. State lives on the repository's
  `opencode/autofix-state` branch, so the cap is per repository, not shared
  across the network. Hitting the cap also trips the breaker and opens the
  single breaker issue.
- **Red-merge circuit breaker.** Three consecutive bot merges whose post-merge
  push CI is red trip the breaker. This includes PR-review merges. A single
  open breaker issue labelled `opencode-autofix-breaker,needs-human` is opened
  and auto runs stop until an operator clears or resets the state.
- **CI-gated close.** The issue PR waits for green PR checks before merging.
  After merging, the workflow waits for push runs on the merge commit and only
  closes the issue when they are green. Red/unknown/timeout leaves the issue
  open, tags `needs-human`, and skips future auto runs.
- **Kill switches.** Automatic issue/PR/generator runs are enabled by default
  when `OPENCODE_AUTOFIX_ENABLED` is unset; setting it to `false` (or `0`)
  stops them. `OPENCODE_CI_PAUSED=true` stops every opencode-ci workflow.
  Manual `workflow_dispatch` remains available for deliberate overrides.
- **Budget ceiling.** Keep the usage gate enabled; this repo sets
  `gate.daily` (`soft: 3`, `hard: 5` percentage points) in `.opencode-ci.json`
  as a last resort. `run` snapshots the daily ledger before the model runs and
  restores that snapshot before appending the run's delta, so a model cannot
  rewrite its own budget history.

## State operations

```bash
opencode-ci autofix guard --repo o/r --issue 42
opencode-ci autofix guard --repo o/r --issue 17 --fingerprint pr-17
opencode-ci autofix guard --repo o/r --fingerprint flow-harden --no-attempt-cap
opencode-ci autofix record --repo o/r --issue 42 --kind merge --sha <sha> --ci green
opencode-ci autofix record --repo o/r --fingerprint pr-17 --issue 17 --kind merge --sha <sha> --ci red
```

`guard` records the attempt before paid work starts (so a crashed run counts),
applies `needs-human` at the cap, and opens the breaker issue when tripped.
`record` updates the latest attempt and breaker state. Both use the repository
`GH_TOKEN`/`GITHUB_TOKEN`.
