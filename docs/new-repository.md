# Adding a repository to the network

A new repository needs **one line in the control repository** and an App
installation. It does not need a workflow, a secret, or a variable.

Copy this into the onboarding PR description and tick it off.

```markdown
- [ ] App installation covers the repository (`network check` → `app: covered`)
- [ ] `network.targets` entry added to the control repository's `.opencode-ci.json`
- [ ] Target has a CI workflow on `pull_request` so the generated PR gets checks
- [ ] Toolchain for the detected checks is on the runner (or `checks` is set)
- [ ] `network run --dry-run --target <repo>` resolves one target
- [ ] First real run: PR opened by `opencode-ci[bot]`, CI running on it
- [ ] No workflow, secret, or variable was copied into the target
- [ ] Upstream labels exist (`opencode-ci upstream init --repo owner/name`)
- [ ] `upstream-watch.yml` caller added (`uses: Cairnstew/opencode-ci/.github/workflows/upstream-watch.yml@<tag>`)
- [ ] Upstream mode left at `propose`; filing happens centrally
```

## 1. App installation

**Settings → Applications → `opencode-ci-network` → Configure.**

The installation is currently **All repositories**, which covers every current
and future repository the account owns — that is the low-maintenance default.
Switch to *Only select repositories* only if you deliberately want to exclude
one.

Permissions: `Contents: Read and write`, `Pull requests: Read and write`,
`Issues: Read and write`, `Metadata: Read`. `Issues` is what makes the upstream
loop work: the control repository files proposals on behalf of consumers and
labels their source issues (`upstream sweep`). It is granted once on the App —
a consumer never needs its own credential.

> Raising a permission on the App's settings page is not enough: the
> installation keeps the old set until the account accepts the review.

## 2. Target entry

In the control repository's `.opencode-ci.json`:

```json
{
  "network": {
    "enabled": true,
    "targets": [
      { "repo": "Cairnstew/your-repo" },
      { "repo": "Cairnstew/other", "template": "implement" }
    ]
  }
}
```

| Field | Default | When to set it |
|---|---|---|
| `repo` | — | Always. `owner/name`, no wildcards. |
| `template` | `harden` | `implement`, `docs`, `fix-ci` for a different kind of run. |
| `checks` | autodetected | The ecosystem is not detected, or you want stricter commands. |
| `disabled` | `false` | Temporarily skip a target without deleting it. |

Nothing else is per-repository. Budget, templates, and the ledger stay central.

## 3. Toolchain and checks

The runner autodetects from the checkout and **keeps only the checks whose tool
is installed**, because one runner cannot carry every toolchain:

| Marker in the target | Checks run | Runner needs |
|---|---|---|
| `go.mod` | `go build ./...`, `go test ./...` | Go (the action sets it up) |
| `pyproject.toml` + `uv.lock` | `uv run --locked python -m pytest -q` | `uv` (the workflow installs it) |
| `pyproject.toml` | `python3 -m pytest -q` | Python |
| `package.json` with `scripts.test` | `npm test --silent` | npm (preinstalled) |
| `flake.nix` | `nix flake check --no-build` | `nix` — **not** preinstalled, so this check is dropped unless you install Nix in the control workflow |

If detection ends up with nothing, the run **refuses to push**:

```
no checks available for this repository; set network.allowUnchecked or list
network.targets[].checks
```

Set `checks: ["make test"]` (explicit commands, run in the checkout) or, as a
last resort, `network.allowUnchecked: true`. An unverified PR is worse than no
PR, which is why that flag is off by default.

## 4. The target's own CI

The generated PR is opened with the App token so the target's **own** CI runs on
it. Make sure the repository has a workflow triggered by `pull_request`, or the
PR arrives with no checks and nothing gates the merge.

Branch protection is optional. If `main` is protected with required checks, the
bot PR simply cannot merge until they pass — which is the intended shape.

## 4a. The upstream loop

The point of the network: a repository that hits a bug in a dependency files an
issue in the dependency's repository, then **pauses its own issue/PR work** until
the dependency fixes it. A consumer enables this with three lines of config and
two labels — never a credential.

1. `.opencode-ci.json` keeps `"upstream": {"enabled": true, "mode": "propose"}`.
   `propose` is deliberate: the consumer records the finding and labels its
   source issue `upstream:proposal`.
2. `upstream-sweep.yml` in the control repository (every 30 min) turns those
   proposals into filed upstream issues, using the single App key, and relabels
   the source issue `upstream:pending`.
3. The reusable watcher (`upstream-watch.yml`) polls the filed upstream issues.
   While one is open the consumer's issue workflow skips its paid run; when the
   upstream issue closes, the watcher dispatches `opencode-issue.yml` with
   `upstream=<state>`, which restarts the fix loop and opens the PR.

The App therefore needs `Issues: Read and write` (granted once, on the
installation), and the consumer needs no secret. A consumer that *does* hold an
App key can set `mode: file` and skip the sweep — it then files directly.

## 5. Verify

```bash
# From the control repository, before spending anything:
opencode-ci network check                 # app: covered for every target
opencode-ci network run --dry-run         # plan only, no clone, no spend
opencode-ci network run --target Cairnstew/your-repo   # one real target
```

In Actions the same thing is a dry-run dispatch:

```bash
gh workflow run network.yml -f dry_run=true -f target=Cairnstew/your-repo
```

The first real run should produce:

- a branch `opencode/<template>-<UTC run id>` in the target,
- a pull request authored by `opencode-ci[bot]`,
- the target's CI **running** on that PR, not held for approval.

`network run` prints one JSON object per target with `status` (`pushed`,
`unchanged`, `skipped`, `failed`), `checks`, `pullUrl`, and `model`.

## 6. Do not

- **Do not copy `opencode-feature.yml`, `opencode-harden.yml`, or the PR-review
  workflow** into the new repository. That is the arrangement this replaces, and
  those copies open PRs with `GITHUB_TOKEN` — GitHub holds their runs for
  approval, so CI never runs on them.
- **Do not add `OPENCODE_CI_APP_PRIVATE_KEY`** or any per-repository secret.
- **Do not set `OPENCODE_CI_PR_TOKEN`** "just in case". It exists only as a
  fallback for repositories that cannot use the network.

Per-repository workflows remain correct for two things: issue triage
(`opencode-issue.yml`) and PR review (`opencode-pr-review.yml`), until the
runner covers them. The upstream watcher is a single `uses:` line — see
[`upstream.md`](upstream.md).

## Troubleshooting

| Symptom | Cause |
|---|---|
| Push rejected with 403 | The App token was minted without `owner`, so it covers the control repository only. `network check` reports `app: missing` |
| `app: missing` for every target | The App is not installed on those repositories, or the installation still needs the permission review accepted |
| `no checks available` | Nothing was detected, or the toolchain is absent on the runner |
| PR shows red X, "required approval" | The PR was opened with `GITHUB_TOKEN` instead of the installation token |
| `unchanged` every run | The template produced nothing committable, or the agent only edited protected paths (`.github/`, `prompts/`, `.opencode-ci.json`, `opencode.json`) — those are restored and never shipped |
| Run blocked with exit 20 | The usage gate blocked it. That is the budget doing its job |

## Offboarding

```json
{ "repo": "Cairnstew/old-repo", "disabled": true }
```

Then close any open `opencode/*` pull requests and delete those branches. The
target keeps nothing: there was no configuration to remove.
