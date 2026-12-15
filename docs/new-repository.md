# Adding a repository

A new repository adopts the one-call default caller
([`opencode-ci.yml`](defaults.md)) and an App installation. It does not need a
per-action workflow, a secret, or a variable. The central network remains a
manual fallback for repositories that have not adopted the caller.

Copy this into the onboarding PR description and tick it off.

```markdown
- [ ] App installation covers the repository (`network check` → `app: covered`)
- [ ] `.github/workflows/opencode-ci.yml` added from `examples/repo-defaults.yml`
- [ ] Daily/watch crons (and docs day) set to a slot spread from the other repos
- [ ] OIDC client ids, `setup`, `checks`, `add-paths`, and `enable-*` flags set
- [ ] Target has a CI workflow on `pull_request` so generated PRs get checks
- [ ] `network.targets` entry added if the manual fan-out should include it
- [ ] `network run --dry-run --target <repo>` resolves one target
- [ ] First real run: PR opened by `opencode-ci[bot]`, CI running on it
- [ ] No per-action workflow, secret, or variable was copied into the target
- [ ] Upstream labels exist (`opencode-ci upstream init --repo owner/name`)
- [ ] Upstream watcher enabled through the defaults caller (`enable-watch: true`)
- [ ] Upstream mode left at `propose`; filing happens centrally
```

## 1. App installation

**Settings → Applications → `opencode-ci-network` → Configure.**

The installation is currently **All repositories**, which covers every current
and future repository the account owns — that is the low-maintenance default.
Switch to *Only select repositories* only if you deliberately want to exclude
one.

Permissions: `Actions: Read and write`, `Contents: Read and write`,
`Pull requests: Read and write`, `Issues: Read and write`, `Metadata: Read`.
`Issues` is what makes the upstream loop work: the control repository files
proposals on behalf of consumers and labels their source issues (`upstream
sweep`); Actions dispatches restarted workflows. Every mint names explicit
`permission-*` scopes and `repositories:`; it is granted once on the App — a
consumer never needs its own credential.

> Raising a permission on the App's settings page is not enough: the
> installation keeps the old set until the account accepts the review.

## 2. Target entry

In the control repository's `.opencode-ci.json`:

```json
{
  "network": {
    "enabled": true,
    "targets": [
      { "repo": "Cairnstew-Projects/your-repo" },
      { "repo": "Cairnstew-Projects/other", "template": "implement" }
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
2. The `upstream sweep` job in the control repository's `opencode-defaults.yml` (every 30 min) turns those
   proposals into filed upstream issues, using the single App key, and relabels
   the source issue `upstream:pending`.
3. The reusable watcher (`upstream-watch.yml`, called by the defaults workflow)
   polls the filed upstream issues. While one is open the consumer's issue
   workflow skips its paid run; when the upstream issue closes, the watcher
   dispatches `opencode-ci.yml` with `task=issue-fix` and `upstream=<state>`,
   which restarts the fix loop and opens the PR.

The App therefore needs `Issues: Read and write` (granted once, on the
installation), and the consumer needs no secret. A consumer that *does* hold an
App key can set `mode: file` and skip the sweep — it then files directly.

## 5. Verify

```bash
# From the control repository, before spending anything:
opencode-ci network check                 # app: covered for every target
opencode-ci network run --dry-run         # plan only, no clone, no spend
opencode-ci network run --target Cairnstew-Projects/your-repo   # one real target
```

In Actions the same thing is a dry-run dispatch:

```bash
gh workflow run network.yml -f dry_run=true -f target=Cairnstew-Projects/your-repo
```

The first real run should produce:

- a branch `opencode/<template>-<UTC run id>` in the target,
- a pull request authored by `opencode-ci[bot]`,
- the target's CI **running** on that PR, not held for approval.

`network run` prints one JSON object per target with `status` (`pushed`,
`unchanged`, `skipped`, `failed`), `checks`, `pullUrl`, and `model`.

## 6. The one-call default setup

Copy [`examples/repo-defaults.yml`](../examples/repo-defaults.yml) to
`.github/workflows/opencode-ci.yml`, set the repository's cron slots (daily and
watcher; `sweep-cron` only in the control repository), OIDC client ids,
`setup`/`checks`, and enable flags. That single `uses:` call applies issue
triage/fix, PR review, implement/feature, harden/verify, docs, the failure
sweep + `ci-review`, the upstream watcher, and the optional sweep. See
[`defaults.md`](defaults.md) for every input and the spread-schedule table.

Do not copy the per-action workflows into the repository. Override a template
with `*-template` or `prompts/<name>.md`, or disable one `enable-*` flag and add
a local workflow for just that action.

The central network fan-out remains available as a manual dispatch tool for
repositories that have not adopted the caller; it is no longer scheduled in the
control repository, so it cannot overlap the per-repository defaults.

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
{ "repo": "Cairnstew-Projects/old-repo", "disabled": true }
```

Then close any open `opencode/*` pull requests and delete those branches. The
target keeps nothing: there was no configuration to remove.
