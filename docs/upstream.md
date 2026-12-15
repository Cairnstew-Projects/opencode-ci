# Upstream issue reporting

An `issue-fix` run can discover that the root cause lives in another repository
(a dependency, tool, or service). This feature lets the run report that defect,
track it across repositories, and restart the source issue when the upstream
issue is resolved.

Hard rules:

- Writes are **owner-only**. The GitHub App is installed on `@Cairnstew-Projects`
  repositories; anything else is recorded as a proposal on the source issue and
  never filed.
- **No webhooks or public receivers.** Owner-controlled upstream repositories
  notify on `issues: closed` through a workflow in the repository that owns the
  issue. The scheduled watcher remains the fallback for third-party upstreams
  and a reconciliation net.
- The model never calls GitHub. It writes `upstream.json`; deterministic Go code
  validates, deduplicates, redacts, and files.

## Flow

```
issue-fix run
   └─ writes upstream.json
        └─ opencode-ci upstream file
             ├─ propose: one comment on the source issue
             └─ file: create/update upstream issue
                      + tracking comment + upstream:pending
   upstream issue closed/reopened (issues event in the upstream repo)
      └─ upstream notify
           ├─ read the dependents comment
           └─ update each downstream source issue
                ├─ resolved → label, comment, dispatch issue-fix again
                ├─ not planned → upstream:wontfix (no dispatch)
                └─ reopened → resolved links back to pending
   sparse scheduled upstream poll (fallback/reconcile)
      ├─ resolved → dispatch issue-fix again
      ├─ not planned → upstream:wontfix
      └─ transferred → follow and keep watching
   upstream release published (release event in the upstream repo)
      └─ upstream broadcast
           └─ append a deduped comment to each subscriber's upstream:updates digest
```

## Fresh-project setup

You need: the App installed on the source and target repositories, two secrets,
the default caller workflow, and one config block. A repository using
[`opencode-defaults.yml`](defaults.md) already has the watcher and `issue-fix`
builtin; the standalone `examples/` setup below is for a repository not using
the defaults caller.

### 1. Install the App

The App must be installed on every repository it may write to (issues only):

1. Open the App settings (`opencode-ci-network`) → **Install App**.
2. Select the repositories (or all repositories for the account).
3. Record the **App ID** from the App settings page.

The App needs `Issues: Read and write` and `Metadata: Read`. Do not grant
`Contents` or `Pull requests`; the current feature does not use them.

### 2. Store credentials

```bash
# In each consumer repository:
gh secret set OPENCODE_CI_APP_PRIVATE_KEY < path/to/app.private-key.pem
gh variable set OPENCODE_CI_APP_ID --body "<app-id>"

# Optional: restrict the installation token to named repositories.
# Empty = every repository the App is installed on for the owner.
gh variable set OPENCODE_UPSTREAM_REPOS --body "opencode-ci,tickerkit"
```

Keep the key at mode `0600`, never commit it, and delete the local copy after
storing it. The repository `.gitignore` should contain `/.secrets/` and
`*.private-key.pem`.

### 3. Add the workflow

With the defaults caller, copy [`examples/repo-defaults.yml`](../examples/repo-defaults.yml)
to `.github/workflows/opencode-ci.yml`; it includes `issue-fix`, the watcher,
and the event-driven notifier through `enable-issue`, `enable-watch`, and
`enable-notify`. The caller's `issues:` trigger must include `closed`.

For a standalone setup, copy [`examples/issue-fix.yml`](../examples/issue-fix.yml)
into the repository. For the watcher, use the reusable workflow instead of
copying it — the whole caller is
[`examples/upstream-watch.yml`](../examples/upstream-watch.yml):

```yaml
name: opencode upstream watch
on:
  schedule: [{cron: "17 6 * * *"}] # sparse reconciliation net
  workflow_dispatch:
permissions: {contents: read, issues: write, actions: write}
jobs:
  watch:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/upstream-watch.yml@v0.7.2
    secrets: inherit
```

The only version to adjust is the `@vX.Y.Z` pin on each `uses:`.

### 3a. What the watcher guarantees

The reusable workflow is built so the poll cannot duplicate itself or its
actions:

| Risk | Guard |
|---|---|
| Two overlapping polls both dispatch a restart | `concurrency: opencode-upstream-watch-<repo>` with `cancel-in-progress: true` — the queued poll replaces the running one. Callers run `watch-cron` daily as a sparse reconciliation net because owned closes/reopens are event-driven |
| The poll's own comments and labels re-trigger it | The job runs only for `schedule`, or a manual run whose `upstream` input is empty. An `issues:` trigger in the caller is ignored, so no issue-generated watcher can exist |
| A crashed or repeated pass dispatches twice | The attempt counter is written **before** the dispatch, and any link whose state is no longer `pending` is skipped — a re-run is idempotent |
| Runaway restarts | `upstream.maxRestarts` per issue, then the issue is labelled `upstream:needs-human` |

Credentials are optional:

| Situation | Token |
|---|---|
| Public upstream issues, restart in this repository | `GITHUB_TOKEN` — no setup |
| Private upstream issues, or filing | App (`OPENCODE_CI_APP_ID` + `OPENCODE_CI_APP_PRIVATE_KEY`) |
| A separate token for upstream only | `OPENCODE_UPSTREAM_TOKEN` secret |

`opencode-ci upstream poll` falls back to the source token when no App token is
present, logging a warning; the workflow mints the App token only when
`OPENCODE_CI_APP_ID` is set.

The event-driven notifier is the reusable `upstream-notify.yml`. A repository
that owns upstream issues calls it on `issues: [closed, reopened]` (the defaults
caller does this automatically) or manually:

```yaml
permissions: {contents: read, issues: write, actions: write}
jobs:
  notify:
    if: github.event_name == 'workflow_dispatch' || github.event.action == 'closed'
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/upstream-notify.yml@main
    secrets: inherit
```

It uses the same optional App credential as the watcher. The local token reads
the closed upstream issue and its dependents comment; the App token performs the
downstream tracking updates, labels, and restart dispatches.

### 4. Configure

Add to `.opencode-ci.json` (or rely on the defaults):

```json
{
  "upstream": {
    "enabled": true,
    "mode": "propose",
    "owners": ["your-owner"],
    "maxPerRun": 3,
    "maxPerDay": 5,
    "maxLinksPerIssue": 5,
    "maxRestarts": 3
  }
}
```

Set the repository variable that flips propose to file **after** a trial run:

```bash
gh variable set OPENCODE_UPSTREAM_MODE --body file
gh variable set OPENCODE_UPSTREAM_ALLOW --body "your-owner"
```

### 4a. Central filing (no per-repository token)

`mode: file` needs an App installation token in the repository that runs
`issue-fix`. Giving every repository a copy of the key defeats the point of the
network, so the recommended shape is:

1. **Consumers stay in `propose`.** They have no cross-repository credential, so
   `upstream file` records the proposal in the tracking comment and labels the
   source issue `upstream:proposal`. Nothing leaves the repository.
2. **The control repository runs `upstream sweep`** (`opencode-defaults.yml` sweep job, every
   30 minutes). It holds the single App key, searches `owner:` for
   `upstream:proposal`, and files each proposal with the same writes `file`
   performs. The link moves to `pending` and the source label flips to
   `upstream:pending`, which the watcher already understands.

The guarantees carry over unchanged: the write allowlist is applied per link,
filing is idempotent (state + label stop a second pass), and a `sensitive` link
is never filed by any actor, even centrally. Run with `--dry-run` first; it
reports the counts it would write and touches nothing.

Onboarding a repository for the loop is therefore: install the App on the
owner, use the `propose` mode, carry the `upstream:proposal` and
`upstream:pending` labels, and enable the watcher through the defaults caller
(or add the reusable watcher standalone). See
[`new-repository.md`](new-repository.md).

### 5. Create labels

```bash
opencode-ci upstream init --repo owner/name
```

or run the setup workflow (`examples/upstream-setup.yml`) with **Run workflow**.

### 6. Verify

```bash
opencode-ci upstream doctor
```

It reports (without printing secrets) whether the token covers the allowlist,
the labels exist, the dispatch workflow exists, and the config parses. Then open
a test issue and confirm the propose comment appears.

Expected time: under ten minutes, with no source edits.

## Commands

```
opencode-ci upstream file    --spec PATH --issue N [--mode propose|file]
opencode-ci upstream sweep   [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
opencode-ci upstream poll    [--label upstream:pending] [--dry-run]
opencode-ci upstream notify  [--repo OWNER/NAME] [--issue N] [--dry-run] [--json]
opencode-ci upstream backfill [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
opencode-ci upstream broadcast [--repo OWNER/NAME] [--tag TAG] [--sha SHA] [--dry-run] [--json]
opencode-ci upstream status  --issue N [--json]
opencode-ci upstream init    [--repo OWNER/NAME] [--dry-run]
opencode-ci upstream doctor  [--json]
```

`file` is safe to re-run: entries are matched by `key` and the hidden marker, so
a repeat run updates instead of duplicating. A missing `upstream.json` is a
no-op, so the workflow needs no conditional step.

`poll` only reads open source issues carrying `upstream:pending`. It never
comments on the upstream issue. Without an App token it reuses `GITHUB_TOKEN`
(reads public upstream issues, dispatches in this repository) and logs a
warning; pass `--token-env` to read a different variable.

`notify` is the event-driven path for an owner-controlled upstream issue. The
local token (`GH_TOKEN`/`GITHUB_TOKEN`) reads the upstream issue and its
dependents comment; `UPSTREAM_TOKEN` (the App token) updates downstream tracking
comments and labels and dispatches the restart. A closed issue resolves or marks
`wontfix`; a reopened issue flips resolved links back to `pending`. It is a no-op
while the upstream issue is open and has no resolved links, ignores missing or
human-authored dependents comments, and persists the attempt counter before
dispatch so replayed events are idempotent.

`backfill` is a one-shot idempotent pass that writes dependents comments for
pre-existing `upstream:pending` links filed before the reverse index existed. It
scans source issues centrally with the App token and records the same dispatch
metadata as `file`/`sweep`; run it with `--dry-run` first.

`broadcast` appends a release/update to each subscribed downstream repository's
single digest issue (label `upstream:updates`, marker
`<!-- opencode-upstream-updates -->`). Subscriptions come from the upstream
repository's `.opencode-ci.json` `upstream.subscriptions` mapping (optionally
filtered by event), or `--to` for an ad-hoc run. Comments carry a
`<!-- opencode-upstream-update key=owner/repo@tag -->` marker and are
deduplicated by upstream repository and tag/SHA; a human-authored marker never
suppresses a real broadcast. On a `release: published` event the reusable
`upstream-broadcast.yml` derives tag, title, URL, and summary from the event
payload.

## Where state lives

One tracking comment per source issue (`<!-- opencode-upstream-links -->`)
contains a JSON block: link states, attempt count, and the restart cap. Labels
make enumeration cheap.

Each filed or adopted upstream issue carries one reverse-index comment
(`<!-- opencode-upstream-dependents -->`) listing the downstream source
repositories waiting on it, their dispatch defaults (`workflow`, `ref`,
`mode`), and the same JSON block. Both comments are read bot-only where a
cross-repository token acts.

Each subscribed downstream repository has one open digest issue labelled
`upstream:updates` whose body starts with `<!-- opencode-upstream-updates -->`;
release/update notes are appended as comments. There is no committed ledger and
no database.

Upstream state transitions:

| Upstream | Source state | Action |
|---|---|---|
| open | `pending` | wait |
| closed, completed (`state_reason=completed`) | `resolved` | notify event or poll: label, comment, dispatch |
| closed, not planned | `wontfix` | notify event or poll: label; human decides |
| transferred (301) | `transferred` | poll follows the new repository, keeps watching |
| deleted / issues disabled / archived | `unavailable` | `upstream:needs-human` |
| reopened after resolved | `pending` | notify event flips back; watch/reconcile poll continues; prior restarts still count against the cap |

The restarted run receives `upstream_status` (for example
`resolved:Cairnstew-Projects/opencode-ci#16`) and the tracking comment as
`upstream.md` context. The `issue-fix` prompt uses that to remove a local
workaround or pin, rerun the checks, and decide whether the source issue is
finished.

## Security

- The model output is untrusted: field rules, size caps, credential-pattern
  scanning, HTML and `@mention` neutralisation, and an owner allowlist are
  enforced in Go.
- `sensitive: true` (or a credential/CVE-shaped report) is never filed.
- Digest dedupe markers are read bot-only, so a human comment cannot suppress a
  broadcast; digest comments are appended only to `upstream:updates` issues and
  never edited on the digest body.
- `UPSTREAM_TOKEN` is step-scoped; it is never written to `GITHUB_ENV`, an
  artifact, or the step summary.
- Upstream issues are filed once and never edited by the poller or notifier.
  Updates happen only when the same source issue reports materially new
  evidence; the notifier only writes downstream source comments, labels, and
  workflow dispatches.

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| `upstream file: ... is outside the upstream allowlist` | `owners`/`repos` do not match, or `upstream.enabled=false`. The link is still recorded as a proposal. |
| `403` when filing | App not installed on the target repo, or `Issues` permission missing. Run `upstream doctor`. |
| No propose comment | The model did not write `upstream.json` (no findings) or the run failed before the publish step. Check the run artifact. |
| Watcher does not restart | Source issue lacks `upstream:pending`, the tracking comment was deleted, or `maxRestarts` was reached (`upstream:needs-human`). |
| Labels missing | Run `opencode-ci upstream init`; label creation needs `issues: write` on the source repo. |
| Duplicate upstream issue | The hidden marker was removed by an edit. Close the duplicate; the next run adopts the surviving issue by `key`. |

## Weekly reconciliation

[`opencode-reconcile.yml`](../.github/workflows/opencode-reconcile.yml) runs
weekly in the control repository. It rebuilds dependents comments for
pre-existing pending links with `upstream backfill`, then replays broadcasts
for the five newest releases. Both are idempotent: existing dependents
comments and already-recorded digest updates are skipped, so a missed event is
repaired on the next run without duplicates.
