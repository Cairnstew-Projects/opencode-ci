# CI failure sweep

Explicitly scheduled automation goes red quietly. A nightly job can fail for a
week before anyone reads the Actions tab, and a workflow that fails only on
`schedule` is easy to miss entirely. `failures` is therefore an explicit opt-in
workflow, never a hidden part of the defaults daily route.

`opencode-ci failures` turns the last window of failed Actions runs into a
deterministic digest and, optionally, into deduplicated issues. It separates
the read, the issue write, and the opt-in repair dispatch:

```bash
# Read-only: print the digest, or write it for a prompt.
opencode-ci failures list --since 24h --out "$RUNNER_TEMP/failures.md"

# Write: one issue per failing workflow group.
opencode-ci failures file --since 24h

# Opt-in: dispatch bounded repairs (default two per repository per day).
opencode-ci failures repair --dry-run
```

`list`/`file` need `GH_TOKEN` or `GITHUB_TOKEN` with `actions: read` (to list
runs and jobs) and, for `file`, `issues: write`. `repair` additionally needs
`actions: write` to dispatch `opencode-ci.yml` with `task=issue-fix`.

## What counts as a failure

| Conclusion | Counted | Why |
|---|---|---|
| `failure` | yes | The ordinary failed run. |
| `timed_out` | yes | A job that ran out of time is a failure. |
| `startup_failure` | yes | The workflow never started; usually a broken workflow file. Not filterable by the list API, so it is read from the newest page of completed runs. |
| `cancelled` | no | Usually a superseded `concurrency` group, not a defect. |
| `skipped` | no | Not a run that failed. |

Runs are grouped by **workflow name + event + branch**. A failure that only
happens on `schedule`/`main` is a different issue from the same workflow failing
on `pull_request`.

By default the sweep watches repository-health events (`push`, `schedule`,
`workflow_dispatch`, `workflow_run`, `repository_dispatch`, `release`) and
ignores `pull_request`. Pull request failures are already surfaced on the PR,
and grouping by head branch would file one issue per branch. Add
`"events": ["*"]` (or a specific list) to widen it.

## Window

`--since` is a rolling duration (default `24h`, configurable as
`failures.since`). An explicit daily schedule with a 24h window overlaps the
previous pass by minutes or hours. That is intentional: the sweep is
idempotent because it records the newest run id in each issue, so an
overlapping pass skips a group it has already reported.

The run listing is capped by `failures.maxRuns` (default 300, maximum 2000)
per failure conclusion. When the cap is hit, the digest says so and **nothing is
closed** — absence from a truncated listing is not evidence that a workflow
recovered.

## Issue lifecycle

One issue per group, found by an HTML marker in the body:

```markdown
<!-- opencode-ci:ci-failure key=<hash> latest=<run-id> -->
```

| Situation | Action |
|---|---|
| No issue for the group | Create it with the `ci-failure` label. |
| Issue exists, newest run already recorded | Skip (no writes). |
| Issue exists, a newer run failed | Comment with the new runs and refresh the body. |
| Issue has been commented `maxComments` times (default 5) | Add `needs-human`, record the newest run, and stop writing to it. |
| Group no longer failed in the window | Comment "recovered" and close with reason `completed`. |
| Newer green run proves the workflow passes again | Comment the green run and close with reason `completed` on the same pass; the group is not updated. |

Closed issues are still matched by their marker so a manual early close is
honoured:

- If the closed issue's recorded run id is the latest failing run, the sweep
  skips re-filing instead of creating a duplicate later in the same window.
- If the sweep had closed it as recovered (`state_reason=completed`) and a newer
  run fails, the issue is reopened and its marker refreshed.
- If a human or the fixer closed it `not_planned` and a newer run fails, a
  fresh issue is filed and links the prior decision in its body.
- A closed issue labelled `needs-human` is never reopened or re-filed.

Recovery is detected by scanning successful runs in the same window for the
same workflow and branch with `created_at` at or after the latest failure. A
same-event success always counts. A `push` success also counts for a failed
`workflow_dispatch` group (the live case after a fix merges), but a
`workflow_dispatch` success never recovers another group because an unrelated
manual dispatch can pass while the failing trigger is still broken. If the
success listing cannot be read, only the age-out close applies.

The issue body carries the run links, conclusions, and the failed job/step names
for the newest run, so the first reader does not have to open the Actions tab.

Labels:

- `ci-failure` marks sweep-owned issues and is how the next pass finds them.
- `needs-human` is added after the comment cap or by the circuit breaker.
- Both must be **inert**. No workflow should use either as a trigger.

The first `file` run creates both labels when they are absent, so no setup step
is required. Pre-create them if the token must not create labels:

```bash
gh label create ci-failure --color B60205 --description "Filed by the CI failure sweep"
gh label create needs-human --color FBCA04 --description "Automation has stopped retrying"
```

## Loop safety

A workflow that files issues about failed workflows can observe its own output
and spin. Every guard below exists because of that:

- **The sweep itself never dispatches or re-runs anything.** It reads runs and
  jobs and writes issues. The separate `failures repair` command is opt-in
  (`OPENCODE_FAILURE_REPAIR=true`) and bounded: at most
  `failures.repair.maxPerDay` dispatches per repository per day (default 2), one
  per latest failed run id, a `needs-human` escalation at the attempt cap, and
  automation workflows (`opencode-failures.yml`,
  `opencode-failure-review.yml`, `opencode-health.yml`,
  `opencode-janitor.yml`, `opencode-upstream-sweep.yml`) are always skipped.
  `opencode-ci.yml` is eligible (it is the dispatcher target, and the
  protected-path restore keeps `opencode-*.yml` out of the fix), as is
  `opencode-scheduled.yml`: the fixer fixes repository code or files an
  upstream defect, and a
  sweep-filed ci-failure may patch the single non-automation workflow file it
  names. `opencode-*.yml` and `upstream-*.yml` automation workflows, plus
  `.opencode-ci.json`, `prompts/`, and `opencode.json`, stay protected and are
  restored before a commit. Pushing such a workflow fix requires the App
  installation to grant `Workflows: Read and write`. Its attempt markers are
  bot-only, so a human comment cannot suppress or forge a repair.
- **The sweep always ignores its own workflow.** `failures.Collect` excludes the
  workflow named by `GITHUB_WORKFLOW_REF`/`GITHUB_WORKFLOW` in addition to
  `failures.excludeWorkflows`. A broken sweep stays a red Actions run; it does
  not file an issue about itself every day. The tradeoff is that a broken sweep
  reports nothing, so GitHub's scheduled-workflow failure notification (sent to
  the last committer) is the backstop for the sweep itself.
- **A comment cap turns a permanent failure into a human task.** After
  `maxComments` updates the issue receives `needs-human`, its marker is moved to
  the newest run so the next pass skips it, and it is not written to again.
- **A circuit breaker prevents a flood.** More than `maxWorkflows` failing
  groups (default 10, typically a bad deploy) collapses to one digest issue
  labelled `ci-failure,needs-human` instead of one issue per workflow.
- **The run listing is filtered by conclusion and event.** The sweep queries
  `failure` and `timed_out` (the API does not accept `startup_failure` as a
  filter), plus one page of completed runs for `startup_failure`. Adding a
  workflow to `excludeWorkflows` stops tracking it, so an existing issue for it
  closes as recovered.
- **A truncated listing never closes an issue**, and a listing that ends
  mid-window is treated as truncated.
- **The example runs one sweep at a time** with `concurrency`, because the filer
  is read-then-create: two overlapping passes could otherwise both see no issue
  and both create one.
- **The labels are inert.** Attaching a workflow to `ci-failure` is the one way
  to reintroduce the loop. If you do it, that workflow must also exclude the
  sweep and cap its own restarts, exactly like `upstream.maxRestarts`.
- **Issue creation can be an input too.** A triage workflow that runs on every
  `issues: opened` event sees sweep issues. The defaults issue workflow treats
  bot-authored issues as trusted and runs them in `fix` mode on open, but bounds
  that activity with a per-failure fingerprint cap (`--max-attempts`), a rolling
  24h attempt cap, a consecutive-red-merge circuit breaker, and CI-green
  merge/close gates. See [`autofix.md`](autofix.md). A repository that also uses
  the failure sweep should still ensure its own workflow cannot feed itself.

### When the failure is in the CI/CD architecture itself

Some failures are self-referential: a job fails because the workflow, the
issue-filing step, the token scope, or the sweep itself is broken. Filing an
issue is still the right first move, but **do not make the sweep fix it
automatically**:

- A fixer that edits the workflow which triggers it can disable its own guard,
  loop, or silently stop reporting.
- The `ci-review` prompt is instructed to mark such a group
  `Self-referential: yes` and stop rather than edit the sweep. The review
  response is posted as a comment on the newest open `ci-failure` issue when
  one exists, and falls back to the step summary otherwise.
- Fix the workflow by hand, or dispatch a manual review run, and re-run the
  sweep afterwards.

For application/test failures the prompt can propose (or, with `agent: build`,
make) the smallest fix. For workflow and credential failures, prefer a
human-reviewed pull request. The example workflow passes `agent: plan`, so its
opt-in triage is read-only until you remove that override.

## Bounded repair dispatch

`failures repair` consumes sweep-owned issues only after a human sets the
repository variable `OPENCODE_FAILURE_REPAIR=true`. It never edits files itself;
it dispatches the caller workflow with `task=issue-fix`, `issue-number=<n>`,
and `mode=fix`. The issue workflow's protected-path restore always reverts
`.opencode-ci.json`, `prompts/`, `opencode.json`, and `.github/` — except that
a sweep-filed ci-failure may patch the single non-automation workflow file it
names. `opencode-*.yml` and `upstream-*.yml` automation workflows always stay
protected, so a repair cannot widen the automation loop.

| Guard | Behaviour |
|---|---|
| Daily cap | At most `failures.repair.maxPerDay` (default 2) dispatches per repository per UTC day; `--max-per-day` overrides. |
| Run dedupe | Each failed run id is attempted at most once per issue. |
| Attempt cap | After `failures.repair.maxAttempts` (default 2; `--max-attempts`) on a new failed run, add `needs-human` and stop. |
| Skip list | `needs-human` issues and `opencode-{failures,failure-review,health,janitor,upstream-sweep}.yml` are never dispatched. `opencode-ci.yml` and `opencode-scheduled.yml` are eligible. |
| Markers | Attempts are recorded only from bot comments (`<!-- opencode-ci:repair ... -->`). |

## Configuration

```json
{
  "failures": {
    "since": "24h",
    "label": "ci-failure",
    "needsHumanLabel": "needs-human",
    "maxRuns": 300,
    "maxIssues": 5,
    "maxComments": 5,
    "maxWorkflows": 10,
    "maxRunDetails": 10,
    "events": ["push", "schedule", "workflow_dispatch", "workflow_run", "repository_dispatch", "release"],
    "excludeWorkflows": [],
    "closeResolved": true,
    "repair": {
      "maxPerDay": 2,
      "maxAttempts": 2
    }
  }
}
```

| Field | Default | Meaning |
|---|---|---|
| `since` | `24h` | Rolling window. |
| `label` | `ci-failure` | Marker label for sweep-owned issues. |
| `needsHumanLabel` | `needs-human` | Added at the comment cap and by the breaker. |
| `maxRuns` | `300` | Runs fetched per failure conclusion (maximum 2000). |
| `maxIssues` | `5` | Creates/updates per pass (anti-flood). |
| `maxComments` | `5` | Comments per issue before escalation. |
| `maxWorkflows` | `10` | Groups above which one digest issue is filed. |
| `maxRunDetails` | `10` | Runs whose failed jobs are fetched (one API call each). |
| `events` | health events | Trigger events to include; `pull_request` is opt-in. `["*"]` means all. |
| `excludeWorkflows` | `[]` | Names, paths, or basenames to ignore. |
| `closeResolved` | `true` | Close an issue when its workflow passes again. |
| `repair.maxPerDay` | `2` | Repair dispatches per repository per UTC day (1..20). |
| `repair.maxAttempts` | `2` | Repair dispatches per issue before `needs-human` (1..10). |

## Upstream defects found by the reviewer

The `ci-review` prompt can also record upstream root causes (a shared reusable
workflow/action such as `Cairnstew-Projects/opencode-ci`, a dependency, or a
tool) in `upstream.json`. The reusable failure workflow publishes that artifact
through the `upstream` action: `OPENCODE_UPSTREAM_MODE=file` files the issue
directly within the scoped `OPENCODE_UPSTREAM_REPOS` allowlist (network repos
use this so an opencode-ci-caused failure files an issue in opencode-ci);
`propose` records a proposal on the failure issue for the central sweep.
`issue-fix` runs dispatched by `failures repair` carry the same upstream
mechanism, and the executor is instructed never to propose the source
repository itself.

## Wiring an explicit schedule

There is no hidden daily failure route in `opencode-defaults.yml`. A repository
chooses its own trigger: an explicit purpose-named scheduled workflow (allowed
in the runbook explicit-schedule allowlist), manual `workflow_dispatch`, or a
loop-safe `workflow_run` handler that excludes the sweep itself and caps its
own restarts. [`examples/failure-review.yml`](../examples/failure-review.yml)
is the canonical automatic reviewer: it fires on failed `workflow_run`s for the
listed workflows, has a daily explicit schedule as a safety net, runs
`ci-review`, publishes upstream findings, and dispatches bounded repairs when
`OPENCODE_FAILURE_REPAIR=true`. Customers can still copy the simpler
[`examples/ci-failures.yml`](../examples/ci-failures.yml) if they only want a
daily sweep. The important parts:

```yaml
permissions:
  actions: read
  issues: write
  contents: read

- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  with:
    command: failures
    extra-args: list --since 24h --out ${{ runner.temp }}/failures.md
    oidc: false
    install-opencode: false
  env:
    GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}

- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  if: ${{ !inputs.dry_run }}
  with:
    command: failures
    extra-args: file --since 24h
    oidc: false
    install-opencode: false
  env:
    GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
```

`workflow_dispatch` defaults to `dry_run: true`; the explicit schedule runs
with `dry_run: false` and files issues. Pass the repository's own
`oidc-client-id` (the same value as its `opencode-ci.yml` caller) to the
reusable workflow; the reusable default only matches the control repository's
OpenCode OAuth client. The optional review step runs the
[`ci-review`](../internal/prompt/builtin/ci-review.md) prompt over the digest,
gated first so a tight budget turns it into a no-op. Set the repository
variable `OPENCODE_FAILURE_REPAIR=true` to let the reusable workflow dispatch
bounded `issue-fix` repairs (default `failures.repair.maxPerDay` = 2 per
repository per day); failures of `opencode-ci.yml` and `opencode-scheduled.yml`
are repairable, while the sweep, failure-review, health, janitor and
upstream-sweep workflows stay skipped to keep the loop closed.

## Outputs and exit codes

`failures list` writes `found`, `truncated`, and `repo`.
`failures file` writes `found`, `created`, `updated`, `escalated`, `closed`,
`recovered`, `reopened`, `skipped`, `dry_run`, and `truncated`.
`failures repair` writes `open`, `selected`, `dispatched`, `escalated`,
`attempt`, `issue`, `skipped`, and `dry_run`.

Both exit `0` on success (including "no failures" and a completed dry run).
Configuration/usage errors exit `2`, a missing token `3`, and API failures use
the usual `1`/`3`/`4` mapping. A partial write error exits `1` after reporting
the rest. Non-fatal problems — a label that cannot be created, a full 100-issue
lookup — are emitted as warnings/annotations and do not change the exit code.

## Troubleshooting

| Symptom | Cause |
|---|---|
| `list` sees failures, `file` creates nothing | `issues: write` is missing, `maxIssues` is consumed, the primary label could not be created, or 100+ sweep issues are already open; the step warnings say which. |
| A workflow is never reported | It is in `excludeWorkflows`, it is the sweep's own workflow, or its trigger event is not in `events`. |
| The sweep itself keeps failing | It excludes itself by design. GitHub emails the last committer for scheduled workflow failures; check the Actions tab. |
| Issues close immediately | The window is shorter than the failure interval; increase `since`. |
| One issue per hour | Increase `since` to cover the schedule interval; the marker only skips runs it has already seen. |
| `needs-human` cannot be added | The label does not exist; create it first. |
| The digest has no job details | `maxRunDetails` was reached, or the jobs API call failed (reported as a warning). |
