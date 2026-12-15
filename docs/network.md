# Central network runner

One repository — the **control repository** — maintains many others. It holds
the credential, the budget ledger, and the prompt templates. A **target**
repository needs no workflow, no secret, and no variable of its own.

```
control repo                          target repositories
────────────                          ───────────────────
App credential (once) ──┐             ┌─ Cairnstew-Projects/tickerkit
budget ledger (one)   ──┼─ network ───┼─ Cairnstew-Projects/another
prompt templates      ──┘   run       └─ …
```

For each target the runner:

1. clones the repository into a scratch directory,
2. runs one prompt template there with the usual gate, model chain, and auth,
3. restores run-owned paths (`.github/`, `.opencode-ci.json`, `prompts/`,
   `opencode.json`) so the agent can describe changes to them but never ship
   them,
4. runs the repository's own checks,
5. pushes `opencode/<template>-<run-id>` and opens a pull request.

Nothing merges automatically. The pull request is the deliverable.

> **Scheduled use retired.** Repositories now import
> [`opencode-defaults.yml`](defaults.md) directly, so the control repository no
> longer schedules `network.yml`; it remains available as a manual fan-out tool.

## Why a central runner

Two problems disappear.

**The approval gate.** A pull request opened with `GITHUB_TOKEN` is attributed
to `github-actions[bot]`, which has no write access, so GitHub holds every
`pull_request` run for it behind "Approve and run" — and finalizes those runs as
`failure` when the PR closes. Opening the PR with an App installation token that
has `contents: write` avoids the gate entirely, so the target's own CI runs.

**The credential per repository.** Shared secrets only exist at organization
level. Under a personal account every repository would need its own copy of the
same App private key. With central orchestration the key exists once.

## Setup

1. **Install the App** on every repository it should be able to push to. The
   installation is the allowlist: nothing outside it can be targeted.
2. **Grant the App** `Actions: Read and write`, `Contents: Read and write`,
   `Pull requests: Read and write`, `Issues: Read and write`, and `Metadata:
   Read`. Actions is needed to dispatch restarted workflows; Issues covers
   upstream filing and labels.

   Raising the permissions on the App's settings page is **not** enough on its
   own: every installation keeps the permission set it was granted at install
   time until the account accepts the request. Open **Settings → Applications →
   the App → Configure** and accept the pending review, otherwise minting fails
   with HTTP 422 `The permissions requested are not granted to this
   installation`. The same applies after any later permission change.

   Check what an installation actually granted:

   ```bash
   gh api /apps/<app-slug> --jq .permissions   # what the App offers
   ```

   and compare it with the token your workflow mints — a token minted without
   `permission-*` inputs silently carries the stale set, which is why the
   workflows here request them explicitly.
3. **Mint the token across the installation.** `actions/create-github-app-token`
   defaults to *the current repository only* when it is given neither `owner`
   nor `repositories` — a token minted that way still reads the control
   repository and fails every push to a target with 403. Pass `owner`,
   `repositories`, and explicit `permission-*` scopes; the workflows and the CI
   guard (`scripts/check-workflows.sh`) require this:

   ```yaml
   - uses: actions/create-github-app-token@v2
     with:
       app-id: ${{ vars.OPENCODE_CI_APP_ID }}
       private-key: ${{ secrets.OPENCODE_CI_APP_PRIVATE_KEY }}
       owner: ${{ github.repository_owner }}   # span the installation
       repositories: opencode-ci,tickerkit    # explicit repo allowlist
       permission-contents: write
       permission-pull-requests: write
   ```

4. **Store the credentials once**, in the control repository:

   ```bash
   gh secret set OPENCODE_CI_APP_PRIVATE_KEY < app.private-key.pem
   gh variable set OPENCODE_CI_APP_ID --body "<app-id>"
   ```

5. **Commit the targets.** This is the whole per-repository configuration:

   ```json
   {
     "network": {
       "enabled": true,
       "targets": [
         { "repo": "Cairnstew-Projects/tickerkit" },
         { "repo": "Cairnstew-Projects/ticker-ml" },
         { "repo": "Cairnstew-Projects/ticker-ml", "template": "implement" }
       ]
     }
   }
   ```

6. **Add one workflow** ([`.github/workflows/network.yml`](../.github/workflows/network.yml))
   that mints the App token and calls the action with `command: network`.

A repository may appear **once per template**: two entries mean two fan-out
slices for the same repository (a `harden` slice and an `implement` slice),
while the same `repo` + `template` pair is still rejected as a duplicate.
`--template` selects a slice at run time.

The normal per-repository path is now the one-call defaults caller; the network
is kept for manual fan-out across repositories that have not adopted it. Adding
a repository to the network is one line in `network.targets` plus the App
installation. The step-by-step checklist, including the toolchain table and the
failure modes, is [`new-repository.md`](new-repository.md).

## Commands

```bash
opencode-ci network list                  # resolved targets as JSON
opencode-ci network check                 # can the token reach every target?
opencode-ci network run                   # clone, run, check, push, open PRs
opencode-ci network run --dry-run         # plan only; no clone, no spend
opencode-ci network run --target owner/name
opencode-ci network run --template implement   # one fan-out slice
opencode-ci network run --continue-on-error
```

`network check` reports, per target, whether the repository is reachable and
whether the App installation covers it (`app: covered | missing | unknown`). It
also names the repositories the installation covers, which distinguishes "the
App is on the wrong repositories" from "the token was minted for one repository
only". Coverage is `unknown` outside Actions, because the endpoint answers only
for an installation token.

`network run` writes a JSON array of results to **stdout** (one object per
target, with `status`, `reason`, `checks`, `pullUrl`, `model`, `monthlyDelta`)
and diagnostics to stderr, so it composes with `jq`.

Exit codes: `0` every target pushed or was unchanged, `1` at least one target
failed, `2` the configuration forbids the run (`network.enabled` is false, or an
unknown `--target`).

Statuses: `pushed`, `unchanged` (the agent produced nothing committable),
`skipped` (the gate or model chain blocked the run), `failed`.

## Verification policy

Checks are taken from `network.targets[].checks` when set. Otherwise they are
autodetected from the checkout, and **only kept when the tool is installed on
the runner**:

| Marker | Checks |
|---|---|
| `go.mod` | `go build ./...`, `go test ./...` |
| `pyproject.toml` + `uv.lock` | `uv run --locked python -m pytest -q` |
| `pyproject.toml` | `python3 -m pytest -q` |
| `package.json` with `scripts.test` | `npm test --silent` |
| `flake.nix` | `nix flake check --no-build` |

A central runner cannot carry every toolchain, so a detected check whose tool is
missing is dropped rather than failed. If that leaves **no** checks, the run
refuses to push and reports:

```
no checks available for this repository; set network.allowUnchecked or list
network.targets[].checks
```

`network.allowUnchecked: true` overrides that. It is off by default on purpose:
an unverified pull request is worse than no pull request.

## Budget

The gate runs **per target**, inheriting the control repository's policy, so a
fan-out can never overspend silently — and the ledger is central, which matches
the usage API's billing unit (the workspace, not the repository).

`network.maxTargets` caps how many targets one run touches. Use it when the
number of targets grows past what one manual run should pay for.

Each target is a separate child process (`opencode-ci run`) with its own
artifact directory, so one crash cannot take the fan-out down and every run is
auditable under `.opencode-ci/network/<run-id>/<owner>__<name>/`.

## Guarantees

- The agent process never receives `GITHUB_TOKEN`; the token is stripped from the
  child environment.
- The git token travels in a process-environment `http.extraHeader`, never in
  `argv`.
- The control policy is materialised to `control-config.json` and passed to every
  child explicitly, so a target repository cannot supply its own budget policy.
- Protected paths are restored before the commit and the tree is re-checked, so
  a protected-only edit counts as "unchanged".
- Re-running is safe: the branch is forced (it is run-owned) and an existing open
  pull request for that head is reused instead of duplicated.

## Limits

- One template per target per run. Issue triage, PR review, and merging are not
  part of the fan-out; keep those workflows in the repository that needs them, or
  extend the runner.
- Templates that need repository-specific variables (`issue_number`, a diff) are
  not yet parameterised by `network.targets`. `harden`, `implement`, `docs`, and
  `fix-ci` work as-is.
- The runner needs `git` on `PATH`. Checks need their own toolchains.
