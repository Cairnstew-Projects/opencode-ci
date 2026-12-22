# Upstream issue reporting

An `issue-fix` run can discover that the root cause lives in another repository
(a dependency, tool, or service). This feature lets the run report that defect,
track it across repositories, and restart the source issue when the upstream
issue is resolved.

Hard rules:

- Writes are **owner-only**. The GitHub App is installed on `@Cairnstew-Projects`
  repositories; anything else is recorded as a proposal on the source issue and
  never filed.
- **Event fan-out uses [repo-connect](https://github.com/Cairnstew-Projects/repo-connect).**
  The org manifest `repo-connect.toml` in the control repository maps the
  `upstream.issue.changed` and `repo.released` topics to subscriber
  repositories. Publishers dispatch a validated envelope; each subscriber
  handles it **locally** with its own `GITHUB_TOKEN`.
- **No reverse index.** A source issue's tracking comment is the only state;
  receiver workflows scan local tracking comments (both `upstream:pending` and
  `upstream:resolved`) so closes, wontfixes and reopens are applied without a
  central index or cross-repository issue writes.
- The model never calls GitHub. It writes `upstream.json`; deterministic Go code
  validates, deduplicates, redacts, and files.
- The poll is a **manual fallback** (`workflow_dispatch`) for third-party
  upstreams and missed events; there is no scheduled watcher in the defaults
  router. Central proposal filing is an explicit manual maintenance workflow
  (`opencode-upstream-sweep.yml`), the one documented cross-repository write
  for filing proposals from `propose`-mode consumers.

## Flow

```
issue-fix run
   └─ writes upstream.json
        └─ opencode-ci upstream file
             ├─ propose: one comment on the source issue
             └─ file: create/update upstream issue + tracking comment + upstream:pending

upstream repository (issues: closed/reopened, marker-gated)
   └─ opencode-upstream-publish.yml ── repo-connect publish upstream.issue.changed
                                         │ manifest = repo-connect.toml
                                         ▼
subscriber repository (repository_dispatch, default-branch receiver)
   ├─ repo-connect receiver validates the envelope
   └─ opencode-ci upstream receive
        ├─ scans local source issues with tracking comments
        ├─ closed completed → resolved, label, comment, dispatch issue-fix
        ├─ closed not planned → wontfix, label
        └─ reopened → resolved links flip back to pending

upstream repository (release: published)
   └─ opencode-release-publish.yml ── repo-connect publish repo.released
                                         │
                                         ▼
subscriber repository receiver
   └─ opencode-ci upstream digest receive
        └─ append deduped comment to local upstream:updates digest issue

manual upstream poll fallback (workflow_dispatch; third-party/missed events)
   ├─ resolved → dispatch issue-fix again
   ├─ not planned → upstream:wontfix
   └─ transferred → follow and keep watching

central control repository (mode=propose consumers)
   └─ manual opencode-upstream-sweep.yml maintenance workflow (App token)
        └─ files proposals and labels the source issue
```

## Fresh-project setup

You need: the App installed on the source and target repositories, two secrets
in the control repository, the default caller workflow, and one config block.
A repository using [`opencode-defaults.yml`](defaults.md) already has the
`issue-fix` builtin and can opt into explicit scheduled work separately. The
subscriber receiver workflows are small files copied from `examples/` (or
rendered with `repo-connect render`).

### 1. Install the App

The App must be installed on every repository it may read or write:

1. Open the App settings (`opencode-ci-network`) → **Install App**.
2. Select the repositories (or all repositories for the account).
3. Record the **App ID** from the App settings page.

Permissions:

- `Contents: Read and write` on subscriber repositories — required by the
  publisher token to call `POST /repos/{owner}/{repo}/dispatches` (and by the
  App PR token used by defaults callers).
- `Actions: Read` — optional, for `repo-connect verify`/`publish --wait` and
  canary doctor checks.
- `Issues: Read and write` — required only by the control repository's manual
  `opencode-upstream-sweep.yml` workflow (the one remaining cross-repository
  issue write) and for direct `mode=file` filing. Subscriber receivers use
  their own `GITHUB_TOKEN` (`issues: write`) for local
  labels/comments/dispatches and do **not** need cross-repository Issues write.
- `Metadata: Read` — installation metadata.
- `Pull requests: Read and write` — used by the App PR token, not the upstream
  path.

### 2. Store credentials

```bash
# In the control repository (and any publisher repository):
gh secret set OPENCODE_CI_APP_PRIVATE_KEY < path/to/app.private-key.pem
gh variable set OPENCODE_CI_APP_ID --body "<app-id>"

# Optional narrow scope for legacy mode=file or the manual poll fallback on
# private upstream issues. Subscriber scopes for repo-connect publishers and
# central jobs are derived from repo-connect.toml.
gh variable set OPENCODE_UPSTREAM_REPOS --body "opencode-ci,tickerkit"
```

Keep the key at mode `0600`, never commit it, and delete the local copy after
storing it. The repository `.gitignore` should contain `/.secrets/` and
`*.private-key.pem`.

### 3. Manifest and receiver workflows

The org manifest lives at `repo-connect.toml` in this control repository. It
lists the subscriber repositories for each topic (`upstream.issue.changed` and
`repo.released`) and declares the inline JSON Schema of each event payload.
Validate it locally with:

```bash
repo-connect validate --manifest repo-connect.toml
```

Commit a receiver workflow to every subscriber's **default branch** for each
topic it listens for. The examples are ready to copy:

- [`examples/upstream-receive.yml`](../examples/upstream-receive.yml) — handles
  `upstream.issue.changed` by calling `opencode-ci upstream receive`.
- [`examples/release-digest.yml`](../examples/release-digest.yml) — handles
  `repo.released` by calling `opencode-ci upstream digest receive`.

Both use `run-name` containing the repo-connect event id, guard on the paused
variable and expected publisher sender, and never need a cross-repository
credential. Set `OPENCODE_REPO_CONNECT_SENDER` to the publisher App/bot login
to pin the sender; when unset the receiver requires a bot sender.

The publisher workflows are `opencode-upstream-publish.yml` (issues
`closed`/`reopened`, marker-gated) and `opencode-release-publish.yml`
(`release: published`). Each has `workflow_dispatch` inputs to replay a missed
event; receivers are idempotent, so replay is safe.

The publisher token is narrowed to the manifest subscribers for that topic via
`scripts/repo-list.sh --topic <topic> --names --csv` (fed to
`actions/create-github-app-token`'s `repositories:` input, which expects bare
repository names under its `owner:` input). Health, janitor and
the manual upstream sweep use the default `scripts/repo-list.sh` inventory, which is
the manifest subscribers plus the explicit control repository (and any
`EXTRA_REPOS`), not inferred from pub/sub alone.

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
    "maxRestarts": 3,
    "poll": { "workflow": "opencode-ci.yml", "mode": "fix", "maxLinks": 50 }
  }
}
```

`mode: file` still works for a repository holding a scoped App token (issued
with explicit `repositories:` and `permission-issues: write`). The network
repositories set `OPENCODE_UPSTREAM_MODE=file` so the automatic failure reviewer
and `issue-fix` file upstream defects directly within `OPENCODE_UPSTREAM_REPOS`
(for example an opencode-ci workflow defect is filed in
`Cairnstew-Projects/opencode-ci`). `propose` remains the fallback for
repositories without the App token, with the control repository's manual
upstream sweep filing those proposals.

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
2. **The control repository runs the manual `opencode-upstream-sweep.yml`
   maintenance workflow** (`workflow_dispatch`; dry-run by default). It holds
   the single App key, searches `owner:` for `upstream:proposal`, and files each
   proposal with the same writes `file` performs. The link moves to `pending`
   and the source label flips to `upstream:pending`, which receivers and the
   manual poller understand.

The guarantees carry over unchanged: the write allowlist is applied per link,
filing is idempotent (state + label stop a second pass), and a `sensitive` link
is never filed by any actor, even centrally. Run with `--dry-run` first; it
reports the counts it would write and touches nothing.

The manual `opencode-upstream-sweep.yml` workflow is the remaining
cross-repository write, deliberately kept narrowed to the configured allowlist
and the control repository's App token. It would only be replaced by per-target
`upstream.proposal.<target>` topics and receiver-side local filing if that
routing complexity becomes worthwhile.

Onboarding a repository for the loop is therefore: install the App on the
owner, use the `propose` mode, carry the `upstream:proposal` and
`upstream:pending` labels, and add the receiver workflows. A repository that
needs a poll for a third-party upstream can install the manual fallback
workflow (`examples/upstream-watch.yml`) or a documented explicit schedule. See
[`new-repository.md`](new-repository.md).

### 5. Create labels

```bash
opencode-ci upstream init --repo owner/name
```

or run the setup workflow (`examples/upstream-setup.yml`) with **Run workflow**.

### 6. Verify

```bash
opencode-ci upstream doctor
repo-connect doctor --manifest repo-connect.toml --live --token "$GH_TOKEN"
```

`upstream doctor` reports (without printing secrets) whether the token covers
the allowlist, the labels exist, the dispatch workflow exists, and the config
parses. `repo-connect doctor --live` verifies every subscriber's receiver
workflow trigger on its default branch. Then open a test issue and confirm the
propose comment appears.

Expected time: under ten minutes, with no source edits.

## Commands

```
opencode-ci upstream file    --spec PATH --issue N [--mode propose|file]
opencode-ci upstream sweep   [--owner O] [--repo OWNER/NAME]... [--dry-run] [--json]
opencode-ci upstream poll    [--label upstream:pending] [--dry-run]
opencode-ci upstream receive [--event PATH] [--repo OWNER/NAME] [--dry-run] [--json]
opencode-ci upstream digest receive [--event PATH] [--repo OWNER/NAME] [--dry-run] [--json]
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
warning; pass `--token-env` to read a different variable. It is the manual
fallback for third-party upstreams and missed events; transfers are still
followed by the poller. `upstream-watch.yml` declares no schedule of its own;
it runs from manual `workflow_dispatch` or an explicit repository-owned
scheduled caller.

`receive` reads an `upstream.issue.changed` event envelope (the full
`repository_dispatch` event JSON or the data object), scans local source issues
labelled `upstream:pending` and `upstream:resolved`, and applies the local
transition: closed completed resolves and dispatches a restart within the
`maxRestarts` cap, closed not planned marks `wontfix`, and reopened flips
resolved links back to `pending`. It uses only the local token, treats the
tracking comment as bot-only, ignores untrusted comments, and is idempotent on
replay.

`digest receive` reads a `repo.released` event envelope and appends one comment
(marker `<!-- opencode-upstream-update key=owner/repo@tag -->`) to the local
subscriber's single `upstream:updates` digest issue, creating it when absent.
Comments are deduplicated by upstream repository and tag/SHA; a human-authored
marker never suppresses a real update. No cross-repository writes occur.

`sweep` files proposals recorded by `propose`-mode consumers. It searches across
the org allowlist and files each proposal with the App token; run it with
`--dry-run` first.

## Where state lives

One tracking comment per source issue (`<!-- opencode-upstream-links -->`)
contains a JSON block: link states, attempt count, and the restart cap. Labels
make enumeration cheap.

Each subscribed downstream repository has one open digest issue labelled
`upstream:updates` whose body starts with `<!-- opencode-upstream-updates -->`;
release/update notes are appended as comments. There is no committed ledger,
no database, and no reverse-index comment.

Upstream state transitions:

| Upstream | Source state | Action |
|---|---|---|
| open | `pending` | wait |
| closed, completed (`state_reason=completed`) | `resolved` | receive event or manual poll: label, comment, dispatch |
| closed, not planned | `wontfix` | receive event or manual poll: label; human decides |
| transferred (301) | `transferred` | manual poll follows the new repository, keeps watching |
| deleted / issues disabled / archived | `unavailable` | `upstream:needs-human` |
| reopened after resolved | `pending` | receive event flips back; poll also flips; prior restarts still count against the cap |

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
- Dispatch payloads carry only metadata (upstream, issue, action,
  state_reason, title, url, updated_at) — no full issue body. Receiver
  workflows gate on the expected publisher sender (`github.event.sender`), and
  tracking comments are parsed bot-only (`ParseTrackingTrusted`), so a forged
  comment cannot drive local labels, comments, or restarts.
- Digest dedupe markers are read bot-only, so a human comment cannot suppress a
  broadcast; digest comments are appended only to `upstream:updates` issues and
  never edited on the digest body.
- Receiver commands use only the local `GITHUB_TOKEN`; the publisher token is
  narrowed to the manifest subscribers for its topic and never written to
  `GITHUB_ENV` or artifacts. The manual `opencode-upstream-sweep.yml` App token
  is the one remaining cross-repository issue credential and is step-scoped.
- Upstream issues are filed once and never edited by the poller or receiver.
  Updates happen only when the same source issue reports materially new
  evidence; receivers only write local source comments, labels, and workflow
  dispatches.

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| `upstream file: ... is outside the upstream allowlist` | `owners`/`repos` do not match, or `upstream.enabled=false`. The link is still recorded as a proposal. |
| `403` when filing | App not installed on the target repo, or `Issues` permission missing. Run `upstream doctor`. |
| No propose comment | The model did not write `upstream.json` (no findings) or the run failed before the publish step. Check the run artifact. |
| Receiver not running | Receiver workflow is missing on the subscriber's default branch, the sender guard rejected the publisher, or `OPENCODE_CI_PAUSED` is set. Check `repo-connect doctor --live`. |
| Manual poll does not restart | Source issue lacks `upstream:pending`, the tracking comment was deleted, or `maxRestarts` was reached (`upstream:needs-human`). |
| Labels missing | Run `opencode-ci upstream init`; label creation needs `issues: write` on the source repo. |
| Duplicate upstream issue | The hidden marker was removed by an edit. Close the duplicate; the next run adopts the surviving issue by `key`. |

## Replaying missed events

There is no weekly reconciliation workflow. Replay a missed event from the
publisher repository with `workflow_dispatch`:

```bash
# Re-publish an upstream issue transition
gh workflow run opencode-upstream-publish.yml \
  -f issue=<number> -f action=closed -f state_reason=completed

# Re-publish a release digest
gh workflow run opencode-release-publish.yml \
  -f tag=v1.2.3 -f url=<release-url> -f title="Release 1.2.3"
```

Both publish deterministic event ids; receiver state transitions and digest
markers are idempotent, so repeated replays do nothing. There is no scheduled
upstream poll; run the manual fallback workflow (`examples/upstream-watch.yml`)
when a missed event or third-party upstream needs reconciliation.
