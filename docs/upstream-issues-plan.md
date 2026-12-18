> **Superseded (2026-12-18):** cross-repository event delivery now uses repo-connect (`repo-connect.toml`, receiver workflows and `upstream receive`/`digest receive`). The polling/reverse-index details below are historical; see [`upstream.md`](upstream.md) and [`repo-connect-plan.md`](repo-connect-plan.md).

# Upstream issue reporting — implementation plan

Status: P0-P3 implemented; P4 partial (init/doctor/setup workflow exist, the
fresh-project rehearsal remains); P5 (upstream fix PRs) deferred. Target: v0.6.0.
User guide: [upstream.md](upstream.md).

Locked decisions (2026-12-12):

- **App-based auth only.** Cross-repo writes are limited to repositories owned by
  the App owner (`Cairnstew-Projects/*`). No issue creation or comments in repositories
  the user does not own.
- **No webhooks, no receiver.** Upstream state is watched by a scheduled poller.
- GitHub App: `opencode-ci-network`, install target `@Cairnstew-Projects`. The private key
  lives only in a repository/organization secret (never committed).
- Model output is untrusted; deterministic Go code performs every GitHub write.

## 1. Problem

An `issue-fix` run on a consumer repository can discover that the root cause
lives in another repository (a dependency, tool, or service). Today the model can
only write it in `## Follow-ups`; nothing is filed, linked, watched, or revisited.
Blocked work is silently dropped.

## 2. Shape

1. The model **reports** candidate upstream issues to `upstream.json`.
2. The CLI **validates** and **files** them (dedupe, caps, repo policy).
3. The source issue records a machine-readable **link** (one tracking comment
   plus labels).
4. A scheduled **poller** checks each upstream issue.
5. A resolution **restarts** the source issue with the upstream outcome.

## 3. Non-goals

- Filing/commenting in third-party repositories (propose-only there).
- Webhooks or a hosted receiver.
- Auto-fixing upstream code in P2–P4 (P5 optional, same-owner only).
- A committed link ledger (state lives in the source issue).
- Cross-owner issue templates/forms support.

## 4. Data flow

```
issues.opened / labeled                     workflow_dispatch (restart)
        │                                              ▲
        ▼                                              │
   issue-fix run ──► upstream.json ──► upstream file ──┤
        │                                  │           │
        │                                  ├─ create/update upstream issue
        │                                  ├─ tracking comment + upstream:pending
        │                                  └─ comment/label on source issue
        │
        └─ continue locally as far as possible; never close while pending

schedule */30 ──► upstream poll ──► GET upstream issue
        ├─ resolved  → label + comment + dispatch issue-fix
        ├─ not planned → upstream:wontfix (no auto-restart)
        ├─ transferred → rewrite link, keep watching
        └─ unavailable/closed repo → upstream:needs-human
```

Ordering: file → continue locally → watch → restart. The upstream repository is
not modified from the consumer workflow (except P5, owned repos only).

## 5. Contracts

### 5.1 `upstream.json` (model-authored, validated)

Path passed to the prompt as `upstream_spec` (default
`$RUNNER_TEMP/opencode-ci-run/upstream.json`), so it lands in the run artifact
directory and is never committed.

```json
{
  "version": 1,
  "links": [{
    "key": "ccxt-funding-interval-units",
    "repo": "Cairnstew-Projects/opencode-ci",
    "kind": "bug",
    "severity": "major",
    "title": "Funding interval heuristic treats daily intervals as milliseconds",
    "summary": "What breaks, for whom, and why it matters.",
    "evidence": ["src/x.py:961", "command: pytest -k funding_interval"],
    "suggested_fix": "Optional. Bounded diff or precise edit description.",
    "sensitive": false
  }]
}
```

Validation (all in Go, before any network call):

| Field | Rule |
|---|---|
| `version` | exactly `1` |
| `links` | 1..`maxLinksPerIssue` (default 5), unique `key` |
| `key` | `^[a-z0-9][a-z0-9-]{2,64}$`; stable across re-runs |
| `repo` | `owner/name`; must match `upstream.owners`/`repos`, not `deny` |
| `kind` | `bug`, `feature`, `docs`, `perf`, `test` |
| `severity` | `blocker`, `major`, `minor`, `nit` |
| `title` | 8..120 chars, single line |
| `summary` | 1..8000 bytes |
| `evidence` | 1..10 entries, ≤500 bytes each, must contain `path:line` or `command:` |
| `suggested_fix` | ≤8000 bytes |
| whole spec | ≤32 KiB; credential-pattern scan; `@mentions` escaped |

`source` (`owner/repo#issue`) is injected by the CLI from the workflow context,
never trusted from the model. Any validation failure aborts the filing step with
a step annotation naming the link `key` and field.

### 5.2 Hidden upstream marker

Every filed body starts with:

```html
<!-- opencode-ci:upstream v=1 key=<key> fp=<sha256> source=<owner>/<repo>#<n> -->
```

`fp = sha256(key | repo | kind | normalized-title | sorted evidence anchors)`.
`key` is the primary identity; `fp` detects whether content changed so an
existing open issue is updated only when the evidence materially changed.

### 5.3 Source-side tracking comment

One comment per source issue, marker `<!-- opencode-upstream-links -->`, edited
in place (same pattern as `<!-- opencode-pr-review -->`):

```html
<!-- opencode-upstream-links -->
```json
{"v":1,"attempts":0,"maxRestarts":3,"links":[{
  "repo":"Cairnstew-Projects/opencode-ci","number":16,"key":"...","fp":"...",
  "state":"pending","url":"https://github.com/.../issues/16",
  "checked":"2026-12-12T13:00:00Z","reason":null
}]}
```
```

States: `proposed`, `pending`, `resolved`, `wontfix`, `transferred`,
`unavailable`, `needs-human`. `attempts` increments only on restart dispatch.
The poller lists **open source issues** carrying `upstream:pending` and reads
this comment; no global index or committed ledger.

### 5.4 Config (`.opencode-ci.json`)

```json
"upstream": {
  "enabled": true,
  "mode": "propose",
  "owners": ["Cairnstew-Projects"],
  "repos": [],
  "deny": [],
  "maxPerRun": 3,
  "maxPerDay": 5,
  "maxLinksPerIssue": 5,
  "maxRestarts": 3,
  "sensitive": "propose",
  "fixUpstream": false,
  "poll": {
    "workflow": "opencode-issue.yml",
    "ref": "",
    "mode": "fix",
    "maxLinks": 50
  }
}
```

Defaults: `enabled=false`, `mode="propose"`, `owners=[source repo owner]`,
`deny=[]`, caps above, `poll.ref=""` (default branch). `mode="file"` requires
`enabled=true`. `fixUpstream` is reserved for P5 and must stay false in the
schema until implemented.

### 5.5 Labels

Created on the **source** repository by `upstream init`:

| Label | Meaning |
|---|---|
| `upstream:pending` | at least one upstream link open |
| `upstream:resolved` | upstream resolved; restart dispatched |
| `upstream:wontfix` | upstream closed not planned; human decision |
| `upstream:needs-human` | missing token/label/permission, cap reached, repo gone |
| `upstream:proposal` | propose-only output, no issue filed |

Upstream labels are applied only if they already exist; the body marker is the
source of truth.

## 6. CLI surface

New top-level command group, registered in `internal/cli/cli.go`:

```
opencode-ci upstream file    # validate + file/update + link
opencode-ci upstream poll    # watch links, transition, restart
opencode-ci upstream status  # print links from one source issue (table/json)
opencode-ci upstream init    # create labels; print config snippet
opencode-ci upstream doctor  # verify app token, installations, labels, workflows
```

### 6.1 `upstream file`

Flags: `--spec PATH`, `--issue N` (or `GITHUB_EVENT_PATH`), `--mode
propose|file`, `--token-env NAME` (default `UPSTREAM_TOKEN`), `--config PATH`,
`--max N`, `--dry-run`, `--json`.

Behavior:

1. Read/validate spec (5.1) and resolve source `repo#issue`.
2. For each link, in `key` order:
   - `propose` (or `sensitive`, or repo not allowed): render proposed issue body
     and append to the source tracking comment; state `proposed`.
   - `file`: look up marker (`key` + `source`) among open issues; create or
     update; state `pending`.
3. Write/update the tracking comment, apply `upstream:pending` (or
   `upstream:proposal`), emit outputs and step summary.
4. Never reopen a closed upstream issue; record it and continue.
5. Caps: per-run and per-UTC-day (day count from markers filed today).

Outputs: `mode`, `filed`, `updated`, `skipped`, `links` (JSON), `links_file`.
Exit codes: `0` ok, `2` usage, `3` auth/permission, `4` policy/validation,
`1` unexpected. Per-link failures do not abort the batch; the summary lists
them and the exit code reflects the worst result.

### 6.2 `upstream poll`

Flags: `--label upstream:pending`, `--token-env UPSTREAM_TOKEN`,
`--dispatch-workflow NAME`, `--dispatch-ref REF`, `--dispatch-mode fix`,
`--max-links N`, `--dry-run`, `--json`.

Behavior:

1. List open source issues with the pending label (paged).
2. Parse the tracking comment; malformed → `needs-human`, no guessing.
3. GET each upstream issue (ETag/If-None-Match; 304 = no change).
4. Apply the transition table (section 7), update comment/labels.
5. For `resolved`: comment on the source issue, label `upstream:resolved`, then
   dispatch `workflow_dispatch` with `issue`, `mode`, and
   `upstream=<state>:<repo>#<n>`. Respect `maxRestarts`.
6. Emit outputs/summary: `pending`, `resolved`, `restarted`, `needs_human`,
   `errors`.

Exit codes: `0` ok (including "nothing to do"), `2` usage, `3` auth, `4` policy,
`1` unexpected. A failing upstream leaves that link pending and reports it; the
job fails only if every link errors (so one dead repo cannot mask the run).

### 6.3 `upstream status`

Reads one source issue (`--issue`) and prints the parsed links as a table, or
`--json` for scripting. No writes.

### 6.4 `upstream init`

Creates the five labels above with fixed colors/descriptions, idempotently
(`--dry-run` prints). Prints a ready-to-paste `upstream` config block and the
secret/variable names the repository needs.

### 6.5 `upstream doctor`

Checks and reports (never writes):

- token present, valid, and (App) which repositories/installations it covers;
- every allowlisted repo exists and is visible to the token;
- source labels exist; dispatch workflow exists on the target ref;
- `upstream.json` config parses; `poll.workflow`/`ref` resolve;
- whether the source repo is the App owner (or explicitly denied).

`--json` for CI, non-zero exit when a blocking check fails. This is the
"one command tells me what is missing" surface for fresh projects (section 10).

## 7. State machine

| Observation | New state | Action |
|---|---|---|
| upstream open | `pending` | update `checked` only |
| closed, `state_reason=completed` | `resolved` | label + comment + dispatch |
| closed, `state_reason=not_planned` | `wontfix` | label + comment, no dispatch |
| open with configured resolved label | `resolved` | as completed |
| reopened after `resolved` | `pending` | label back; restart allowed, counted |
| HTTP 301 / changed `repository_url` | `transferred` | rewrite repo/number, keep watching |
| 403/404, issues disabled, repo archived | `unavailable` | `upstream:needs-human`, stop |
| malformed tracking comment | `needs-human` | no writes, annotation |
| `attempts >= maxRestarts` | `needs-human` | never dispatch again |

Restarted run context: `upstream_status`, `upstream_url`, and the refreshed
tracking comment. The prompt instruction is: remove any local workaround/pin if
the upstream fix is available, rerun the project checks, and state whether the
source issue is finished. The existing "settle state" step must not close an
issue that still has `upstream:pending`.

## 8. GitHub client

New `internal/github/client.go`, stdlib only (consistent with the zero-dependency
rule; `Env` for Actions files stays separate).

- Base URL: `https://api.github.com`, overridable with `OPENCODE_CI_GITHUB_API`
  for tests and GitHub Enterprise.
- Headers: `Accept: application/vnd.github+json`,
  `X-GitHub-Api-Version: 2022-11-28`, `Authorization: Bearer <token>`,
  `User-Agent: opencode-ci/<version>`.
- Methods: `GetIssue`, `CreateIssue`, `UpdateIssue`, `ListOpenIssues`
  (label filter), `SearchIssues`, `ListComments`, `CreateComment`,
  `UpdateComment`, `AddLabels`, `CreateLabel`, `ListInstallationRepos`,
  `DispatchWorkflow`.
- Retries: 429/5xx, `Retry-After` then capped exponential backoff, 3 attempts;
  never retry a create blindly (re-check the marker first).
- Rate limits: detect `x-ratelimit-remaining: 0` and report the reset time in
  the annotation; do not loop.
- Conditional requests: store `ETag` per upstream issue in memory for the poll
  run; a 304 does not consume quota.
- Transfers: disable automatic redirects for the issue GET and read
  `Location`; if present, parse the new `owner/repo#n`.
- Errors: redact the token and headers; classify `auth`, `permission`,
  `not_found`, `rate_limited`, `transient`, `policy`.
- Never log response bodies above a bounded size; never echo tokens.

## 9. Auth and environment contract

We deliberately use **two tokens**:

| Variable | Source | Used for |
|---|---|---|
| `GH_TOKEN` | workflow `secrets.GITHUB_TOKEN` | source repo comments/labels and `workflow_dispatch` (`actions: write`) |
| `UPSTREAM_TOKEN` | App installation token | upstream issue reads/writes (and P5 contents/PRs) |

The App installation token is minted per job:

```yaml
- uses: actions/create-github-app-token@v2
  id: app
  with:
    app-id: ${{ vars.OPENCODE_CI_APP_ID }}
    private-key: ${{ secrets.OPENCODE_CI_APP_PRIVATE_KEY }}
    owner: Cairnstew-Projects
    repositories: opencode-ci,tickerkit
```

Rules:

- Both tokens are step-scoped environment values; never `GITHUB_ENV`.
- The CLI never writes a token to artifacts or the step summary.
- `upstream doctor` reports which token covers what, without printing it.
- The App needs `Issues: Read and write` + `Metadata: Read`. `Contents` and
  `Pull requests` stay un-granted until P5.
- Poller dispatch uses `GH_TOKEN` with the job permission `actions: write`, so
  the App does not need that permission.
- Private key: stored as a secret via `gh secret set` or the UI; `chmod 600` the
  downloaded `.pem`, and delete the local copy after storing it. Never add it to
  the repository or an artifact.

## 10. Workflow wiring

### 10.1 `examples/issue-fix.yml` changes

1. Add the spec path and policy to the run vars, so the prompt knows where to
   write and what is allowed:

```yaml
vars: |
  mode=${{ steps.ctx.outputs.mode }}
  issue_number=${{ steps.ctx.outputs.issue }}
  upstream_spec=${{ runner.temp }}/opencode-ci-run/upstream.json
  upstream_mode=${{ vars.OPENCODE_UPSTREAM_MODE || 'propose' }}
  upstream_allow=Cairnstew-Projects/*
```

2. After "Read verdict", publish findings:

```yaml
- name: Publish upstream findings
  id: upstream
  if: steps.run.outputs.response_file != '' && steps.ctx.outputs.mode == 'fix'
  uses: Cairnstew-Projects/opencode-ci/upstream@v0.6.0
  continue-on-error: true          # a filing failure must not lose the fix
  with:
    mode: file
    spec: ${{ runner.temp }}/opencode-ci-run/upstream.json
    issue: ${{ steps.ctx.outputs.issue }}
    token: ${{ steps.app.outputs.token }}
    github-token: ${{ secrets.GITHUB_TOKEN }}
```

3. Mint the App token earlier (only when `mode=file`), and keep it out of
   `GITHUB_ENV`; the nested action receives it directly.
4. Extend "Settle the issue state": if the tracking comment has a `pending`
   link, leave the issue open and comment what is blocked, even when the local
   fix merged. The `actionable` + merged path then closes only when no link is
   pending.
5. Add a `workflow_dispatch` input `upstream` (string, e.g.
   `resolved:Cairnstew-Projects/opencode-ci#16`) and pass it as a var; the prompt uses it
   to decide whether to remove a workaround.

### 10.2 New `examples/upstream-watch.yml`

```yaml
name: opencode upstream watcher

on:
  schedule:
    - cron: "*/30 * * * *"
  workflow_dispatch:

permissions:
  contents: read
  issues: write
  actions: write          # restart dispatch

concurrency:
  group: opencode-upstream-watch
  cancel-in-progress: false

jobs:
  watch:
    runs-on: ubuntu-latest
    timeout-minutes: 10
    steps:
      - uses: actions/checkout@v7
        with: { persist-credentials: false }
      - uses: actions/create-github-app-token@v2
        id: app
        with:
          app-id: ${{ vars.OPENCODE_CI_APP_ID }}
          private-key: ${{ secrets.OPENCODE_CI_APP_PRIVATE_KEY }}
          owner: Cairnstew-Projects-Projects
          repositories: opencode-ci,tickerkit
      - uses: Cairnstew-Projects/opencode-ci/upstream@v0.6.0
        with:
          mode: poll
          token: ${{ steps.app.outputs.token }}
          github-token: ${{ secrets.GITHUB_TOKEN }}
          dispatch-workflow: opencode-issue.yml
          dispatch-mode: fix
```

Notes:

- Schedule minimum is 5 minutes; `*/30` tolerates GitHub delays. Poll only open
  source issues with `upstream:pending`, so cost is bounded.
- `dispatch` runs `opencode-issue.yml` on the default branch, which re-runs the
  gate before spending model budget.
- The watcher never comments on the upstream repo.

## 11. Prompt changes (`issue-fix.md`)

Add a section after "Fixing":

```
## Upstream findings

If the root cause is outside this repository (a dependency, tool, or service),
do not patch around it silently and do not file anything yourself.

- Write one entry per distinct defect to the file at `{{.upstream_spec}}`.
- Only propose repositories matching `{{.upstream_allow}}`; anything else is a
  local workaround and a note in the comment.
- Each entry needs: key, repo, kind, severity, title, summary, evidence
  (file:line or command), optional suggested_fix, sensitive.
- Mark `sensitive: true` for vulnerabilities or credential exposure.
- Then continue as far as possible locally (workaround, pin, regression test)
  and record the blocker in `## Follow-ups`.
```

Output format stays unchanged; the spec is a side artifact, so verdict parsing
and the existing workflow remain compatible. A prompt lint rule asserts that the
`upstream_spec` placeholder is documented when the template mentions upstream
findings.

## 12. Implementation layout

| File | Change |
|---|---|
| `internal/upstream/spec.go` | types, validation table, caps, scrubbing |
| `internal/upstream/fingerprint.go` | `key`/`fp` canonicalization |
| `internal/upstream/file.go` | dedupe, create/update, caps, propose/file modes |
| `internal/upstream/poll.go` | transition table, dispatch decisions |
| `internal/upstream/store.go` | tracking comment + label render/parse |
| `internal/upstream/body.go` | upstream issue body and source comment templates |
| `internal/github/client.go` | REST client, retry, ETag, redirects, errors |
| `internal/github/client_test.go` | `httptest` fake for every endpoint |
| `internal/cli/upstream_cmd.go` | flag parsing, outputs, exit codes, summary |
| `internal/cli/cli.go` | register `upstream`, usage text, exit codes |
| `internal/config/config.go` | `upstream` struct, defaults, validation |
| `schema/opencode-ci.schema.json` | `upstream` object, `additionalProperties:false` |
| `examples/opencode-ci.json` | documented example block |
| `docs/configuration.md` | field table |
| `docs/upstream.md` | user guide + fresh-project setup (section 14) |
| `docs/architecture.md` | package boundary + where state lives |
| `examples/issue-fix.yml` | vars, App token, publish step, settle guard, dispatch input |
| `examples/upstream-watch.yml` | new scheduled poller |
| `examples/upstream-setup.yml` | optional one-click init + doctor |
| `upstream/action.yml` | nested composite action |
| `internal/prompt/builtin/issue-fix.md` | upstream findings section |
| `docs/prompts.md`, `docs/efficiency.md` | template table/description |
| `.github/workflows/ci.yml` | actionlint covers the new examples/action |

### Nested action details

`upstream/action.yml` is referenced as `Cairnstew-Projects/opencode-ci/upstream@vX`. Inside
a nested composite action `$GITHUB_ACTION_PATH` points at `.../upstream`, so the
build step must go up one directory:

```yaml
- shell: bash
  run: |
    set -euo pipefail
    bin="${RUNNER_TEMP}/opencode-ci"
    ( cd "$GITHUB_ACTION_PATH/.." && CGO_ENABLED=0 go build -trimpath \
        -ldflags "-s -w" -o "$bin" ./cmd/opencode-ci )
```

Inputs: `mode`, `spec`, `issue`, `token`, `github-token`, `config`, `dry-run`,
`dispatch-workflow`, `dispatch-ref`, `dispatch-mode`, `max-links`.
Outputs mirror the CLI (`filed`, `updated`, `skipped`, `pending`, `resolved`,
`restarted`, `needs_human`, `links_file`).
It must **not** install Node/opencode or run a model; it only builds the CLI and
calls `upstream`.

Refactor note: extract the 6-line build into `tools/build-cli.sh` and have the
root action call it too, so the build command has one owner.

## 13. Config/schema details

- Root schema gains `"upstream": { "$ref": "#/$defs/upstream" }` and keeps
  `additionalProperties: false`.
- Go defaults must match the schema and `docs/configuration.md` (existing test
  pattern: defaults ↔ schema ↔ docs).
- Validation: `mode=file` requires `enabled=true`; `owners`/`repos` must be
  `owner/name` or `owner/*`; `deny` always wins; `max*` are positive integers;
  `poll.workflow` is a workflow file name; `poll.ref` is empty or a ref.
- `fixUpstream` is present but must be `false` until P5; validation rejects
  `true` so nobody assumes it works.

## 14. Fresh-project setup (first-class requirement)

The feature is only useful if a new repository can adopt it in minutes. Setup is
a deliverable, not an afterthought.

### 14.1 Target: 10 minutes, no source edits

| Step | Command / action | Time |
|---|---|---|
| 1. Install the App | App settings → Install → select repos (or all) | 1 min |
| 2. Store credentials | `gh secret set OPENCODE_CI_APP_PRIVATE_KEY < key.pem`; set `OPENCODE_CI_APP_ID` variable; OpenCode key or OIDC | 2 min |
| 3. Copy workflows | `cp examples/issue-fix.yml .github/workflows/`; same for `upstream-watch.yml` | 1 min |
| 4. Add config | copy the `upstream` block from `examples/opencode-ci.json` (defaults: `propose`) | 1 min |
| 5. Create labels | `opencode-ci upstream init` (or the setup workflow) | 1 min |
| 6. Verify | `opencode-ci upstream doctor` / dispatch `upstream-setup.yml` | 1 min |
| 7. First run | open a test issue, confirm the propose comment | 2 min |
| 8. Opt in to filing | set `upstream.mode=file` and `OPENCODE_UPSTREAM_MODE=file` | 1 min |

### 14.2 Friction reducers

- **Test-before-write:** default `mode=propose`; nothing leaves the repository
  until the maintainer flips one variable. No App token is needed for P1.
- **Defaults that fit:** `owners` defaults to the source repo owner; `poll.ref`
  defaults to the default branch; labels are created by `init`.
- **One diagnostic:** `upstream doctor` checks token coverage, installations,
  labels, workflow existence, config, and allowlist, and prints the exact
  `gh secret set`/`gh variable set` commands for anything missing.
- **Copy-paste workflows:** both examples have no placeholders except the App
  repo list; the `vX` pin is the only version to bump.
- **Setup workflow:** `examples/upstream-setup.yml` runs `init` + `doctor` on
  `workflow_dispatch`, so a maintainer does not need a local toolchain.
- **Docs:** `docs/upstream.md` starts with the checklist above, then the state
  machine and troubleshooting; README links it from "Importing into another
  repository".
- **Backwards compatibility:** `upstream.enabled=false` by default; existing
  consumers upgrade with no behaviour change.
- **Failure is visible:** missing App installation, missing label, or missing
  token produces a labeled source issue plus a step annotation, never a silent
  no-op.

## 15. Testing

All tests are hermetic: `httptest` fake for GitHub, no live API, no model.

### Unit

- `spec`: every validation row, duplicate keys, oversized fields, secret
  patterns, `@mention` escaping, stable fingerprint across title reorder.
- `store`: render/parse round-trip, malformed JSON, missing marker, states.
- `file`: create, update-by-key, no-op when fp unchanged, closed issue ignored,
  per-run/day caps, repo outside allowlist → propose, `sensitive` → propose.
- `poll`: every state-machine row, `attempts` cap, reopen-after-resolved,
  301 transfer, 304 no-op, 403/404, malformed comment, label failure.
- `github`: auth header, retry/backoff, rate-limit annotation, redirect
  handling, bounded error bodies, token redaction.
- `cli`: flag parsing, exit codes, `GITHUB_OUTPUT` values, dry-run writes
  nothing.
- `config`: defaults ↔ schema ↔ docs parity; `mode=file` requires `enabled`.

### Integration-style (still hermetic)

- Run `file` twice with the same spec against the fake → one issue, one comment,
  second run updates `checked` only.
- Run `poll` across a scripted sequence (open → closed → reopened) and assert
  dispatch count and labels.
- `upstream init` twice → idempotent.

### Workflow/prompt

- `actionlint` on `examples/upstream-*.yml` and `upstream/action.yml` (extend CI).
- `opencode-ci prompt lint --strict prompts/` after the template change.
- A fixture repository test in `examples/` is documented but not executed in CI
  (no network).

## 16. Security review

- **Owner-only writes:** policy is enforced in Go; `mode=file` plus a repo
  outside `owners` is a validation error, not a warning. Third-party links are
  propose-only.
- **Untrusted spec:** same threat model as the issue body. Bounded sizes,
  credential scan, mention escaping, HTML escaping of the marker.
- **Privilege separation:** App token for upstream, `GITHUB_TOKEN` for the
  source repo and dispatch. Neither reaches `GITHUB_ENV`, artifacts, or logs.
- **Private key:** secret only; `chmod 600`; delete after storing; App install
  target remains "Only on this account"; rotate by generating a new key and
  updating the secret.
- **Sensitive findings:** never auto-filed. Proposals label the source issue and
  a human chooses private advisory vs public issue.
- **Prompt injection:** upstream findings cannot widen the allowlist or force a
  write; the CLI ignores any `repo` outside policy.
- **Spam controls:** per-run/day caps, `key` dedupe, update-only-when-changed,
  one issue per key, no comments on upstream after creation.
- **Redaction:** extend `internal/cli/redact.go` patterns with the App token and
  private key shape; assert artifacts contain neither.
- **Supply chain:** App token minting uses `actions/create-github-app-token`
  (GitHub org). Optional later: mint in Go to avoid the action.

## 17. Budget

- Filing/polling costs API calls, not model tokens; the gate is not needed
  before those steps.
- A restart is a model run: dispatch only after `upstream poll` has decided,
  and let the target workflow's existing gate run. Cap restarts (default 3) and
  optionally count them in the daily ledger.
- Step summary reports filings, updates, poll counts, restarts, and the model
  delta of restarted runs (visible in their own summaries).
- Concurrency groups prevent two watchers dispatching the same restart.

## 18. Delivery phases

Each phase is independently shippable; P1 is the de-risking step because it
measures detection quality with zero cross-repo writes.

### P0 — contract + docs (0.5 day)

- Land this plan as `docs/upstream.md` (or keep the plan and add the guide).
- Add `upstream` config struct/defaults/schema/docs (disabled by default).
- No behaviour change; release can ship as-is.

Acceptance: config round-trip tests pass; docs build; no workflow changes.

### P1 — detect + propose (1–1.5 days)

- `internal/upstream/spec.go`, `body.go`; prompt section.
- `opencode-ci upstream file --mode propose`, rendering proposals into the
  tracking comment; label `upstream:proposal`.
- `examples/issue-fix.yml` gains vars + publish step, no App token.
- Outputs/summary.

Acceptance: on a fixture repo, an issue-fix run that finds an upstream defect
produces one comment block with valid entries; invalid spec entries fail with a
named annotation; no network writes outside the source repo.

### P2 — App filing (1.5–2 days)

- `internal/github/client.go` + tests.
- `internal/upstream/file.go`, `store.go`; dedupe, caps, update-only-when-
  changed, allowlist.
- `upstream/action.yml`; `examples/issue-fix.yml` mints the App token.
- `upstream doctor` (minimum: token + allowlist + labels).

Acceptance: two runs with the same spec create one issue; a changed summary
updates it without a duplicate; a repo outside `Cairnstew-Projects/*` stays proposed; the
tracking comment lists URL/number; labels applied only when present.

### P3 — watch + restart (1.5–2 days)

- `internal/upstream/poll.go`; ETag, transfers, transitions, caps.
- `examples/upstream-watch.yml`; dispatch `issue-fix`.
- Settle-state guard for `upstream:pending`; restart context vars.

Acceptance: scripted open → closed → reopened sequence dispatches exactly twice
(second after reopen) and stops at `maxRestarts`; a transferred issue follows the
redirect; a malformed comment yields `needs-human` and no dispatch.

### P4 — onboarding (1 day)

- `upstream init`, `upstream status`, full `doctor`.
- `examples/upstream-setup.yml`; `docs/upstream.md` fresh-project checklist;
  README link.
- Doc-driven acceptance: follow the checklist in a scratch repo; record timing
  and every missing step.

Acceptance: a maintainer who has never seen the feature can go from empty repo to
"propose comment appears" in ≤10 minutes using only the doc and two commands;
`doctor` names the exact fix for each missing prerequisite.

### P5 — optional, deferred

`fixUpstream=true` for owned repos: branch `opencode/upstream-<n>`, PR, reuse the
protected-path restore and test-before-push rules. Requires `Contents` and
`Pull requests` App permissions. Not part of v0.6.0.

## 19. Risks and mitigations

| Risk | Mitigation |
|---|---|
| Duplicate race between two runs | `key` dedupe; post-create search; close the loser; document best-effort |
| Maintainer edits/removes the marker | Marker is an HTML comment; if removed, the next run files a new issue — accept and note it |
| Label missing/permission denied | Apply only when present; body marker remains authoritative; `doctor` warns |
| Upstream repo archived/disabled | `unavailable` + `needs-human`; stop polling that link |
| Poller burns quota | ETag/304, cap 50 links/run, label-scoped listing |
| Model proposes an out-of-scope repo | Validation error; never a warning; propose path only |
| App installed on too many repos | Install target "Only on this account"; document per-repo selection; `doctor` lists coverage |
| Restart loop | attempts cap, per-day restart cap, concurrency group |
| Deleted tracking comment | `needs-human`, no refile |
| Sensitive finding leaked publicly | `sensitive`/pattern scan forces propose; human decides |

## 20. Definition of done (v0.6.0)

- All phases P0–P4 merged; `go test ./... -race` green; actionlint and prompt
  lint green.
- `docs/upstream.md` contains the fresh-project checklist and troubleshooting.
- `examples/issue-fix.yml` works unchanged for users who never enable upstream
  (`enabled=false`).
- A recorded end-to-end demo on a scratch repository: issue → propose → file →
  close upstream → restart → source issue settles.
- The App private key is only in a secret; a grep of the repository and
  artifacts finds neither the key nor a token.

## 21. Open items for the maintainer

1. Label colors/descriptions (init constants) — fine to pick defaults.
2. Poll cadence `*/30` vs `*/15`; 30 keeps API noise low.
3. Whether `owners` should default to the source owner or require explicit
   configuration for safety (recommended: default to source owner, but document).
4. Whether P5 upstream fix PRs are wanted at all.
5. GitHub Enterprise support: the base-URL override is already planned; confirm
   it is in scope for the first release.
