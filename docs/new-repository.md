# Adding a repository

A new repository adopts the one-call default caller
([`opencode-ci.yml`](defaults.md)), the App installation, and the two small
repo-connect receiver workflows. It does not need a per-action workflow or a
central fan-out entry; per-repository defaults own scheduling.

Copy this into the onboarding PR description and tick it off.

```markdown
- [ ] App installation covers the repository (run the canary or `repo-connect doctor --live`)
- [ ] `.github/workflows/opencode-ci.yml` added from `examples/repo-defaults.yml`
- [ ] Daily/watch crons (and docs day) set to a slot spread from the other repos
- [ ] OIDC client ids, `setup`, `checks`, `add-paths`, and `enable-*` flags set
- [ ] Target has a CI workflow on `pull_request` so generated PRs get checks
- [ ] Subscriber added to `repo-connect.toml` for `upstream.issue.changed` / `repo.released`
- [ ] Receiver workflows committed from `examples/upstream-receive.yml` and `examples/release-digest.yml`
- [ ] No per-action workflow, secret, or variable was copied into the target
- [ ] Upstream labels exist (`opencode-ci upstream init --repo owner/name`)
- [ ] Upstream mode left at `propose`; filing happens centrally
```

## 1. App installation

**Settings → Applications → `opencode-ci-network` → Configure.**

The installation is currently **All repositories**, which covers every current
and future repository the account owns — that is the low-maintenance default.
Switch to *Only select repositories* only if you deliberately want to exclude
one.

Permissions: `Actions: Read` (optional verify/doctor), `Contents: Read and
write`, `Pull requests: Read and write`, `Issues: Read and write`, `Metadata:
Read`. Publisher workflows need `Contents: write` on subscribers to call
`repository_dispatch`; subscriber receivers write their own labels, comments
and local dispatches with the local `GITHUB_TOKEN`. `Issues: write` is needed
only by the control repository's central `upstream sweep` (the documented
cross-repo exception) and direct `mode=file` filing. Every mint names explicit
`permission-*` scopes and `repositories:`.

### Manifest entry

Add the repository to the relevant topics in `repo-connect.toml`:

```toml
[[topics]]
name = "upstream.issue.changed"
subscribers = [..., "Cairnstew-Projects/your-repo"]

[[topics]]
name = "repo.released"
subscribers = [..., "Cairnstew-Projects/your-repo"]
```

The manifest is the pub/sub subscriber scope, not the full org inventory:
`scripts/repo-list.sh` adds the control repository (`opencode-ci`) and any
`EXTRA_REPOS` explicitly for health, janitor and sweep. Validate the manifest
with `repo-connect validate --manifest repo-connect.toml`.

### Receiver workflows

Copy [`examples/upstream-receive.yml`](../examples/upstream-receive.yml) and
[`examples/release-digest.yml`](../examples/release-digest.yml) into the new
repository's `.github/workflows/` on the default branch. They trigger on
`repository_dispatch`, validate the envelope with the pinned repo-connect
receiver action, and call the local CLI commands with the repository's own
token. Optionally set `OPENCODE_REPO_CONNECT_SENDER` to pin `github.event.sender`
to the publisher App/bot; when unset the receiver requires a bot sender.

## 2. Defaults caller

Copy [`examples/repo-defaults.yml`](../examples/repo-defaults.yml) to
`.github/workflows/opencode-ci.yml`, set the repository's cron slots (daily and
watcher; `sweep-cron` only in the control repository), OIDC client ids,
`setup`/`checks`, and enable flags. That single `uses:` call applies issue
triage/fix, PR review, implement/feature, harden/verify, docs, the failure
sweep + `ci-review`, and the sparse upstream watcher. See
[`defaults.md`](defaults.md) for every input and the spread-schedule table.

Do not copy the per-action workflows into the repository. Override a template
with `*-template` or `prompts/<name>.md`, or disable one `enable-*` flag and add
a local workflow for just that action.

### Toolchain and checks

Set `setup`, `setup-python`/`setup-uv`, and `checks` for the repository's
toolchain (for example `go vet ./...` / `go test ./...` for Go, or `uv sync` /
`uv run pytest` for Python). The checks run before a generated PR is opened.
If a repository's CI is missing, add a `pull_request` workflow so automation
PRs receive checks.

## 3. The upstream loop

The point of the network: a repository that hits a bug in a dependency files an
issue in the dependency's repository, then **pauses its own issue/PR work** until
the dependency fixes it. A consumer enables this with config and labels — never
a cross-repository credential.

1. `.opencode-ci.json` keeps `"upstream": {"enabled": true, "mode": "propose"}`.
   `propose` is deliberate: the consumer records the finding and labels its
   source issue `upstream:proposal`.
2. The `upstream sweep` job in the control repository's `opencode-defaults.yml` (every 30 min) turns those
   proposals into filed upstream issues, using the single App key, and relabels
   the source issue `upstream:pending`.
3. When owned upstream issues close/reopen, the upstream repository's
   `opencode-upstream-publish.yml` publishes `upstream.issue.changed` over
   repo-connect; the consumer's `upstream-receive.yml` calls `upstream receive`
   locally, updates its tracking comment/labels, and dispatches `opencode-ci.yml`
   with `task=issue-fix` and `upstream=<state>` when a link resolves.
4. The sparse `upstream-watch.yml` poll remains as a fallback for third-party
   upstreams and missed events.

`upstream sweep` is the only remaining cross-repository issue write; it would
only be replaced by per-target proposal topics and receiver-side local filing if
that routing complexity is justified.

## 4. Verify

```bash
# From the control repository, spend-free:
bash scripts/repo-list.sh --topic upstream.issue.changed --csv
repo-connect validate --manifest repo-connect.toml
repo-connect doctor --manifest repo-connect.toml --live --token "$GH_TOKEN"
```

The canary workflow runs the same checks weekly. The first real run should
produce a branch and pull request authored by `opencode-ci[bot]` with the
target's CI running on it.

## Troubleshooting

| Symptom | Cause |
|---|---|
| Receiver did not run | Missing receiver workflow on the default branch, sender guard rejected the publisher, or `OPENCODE_CI_PAUSED` is set |
| PR shows red X, "required approval" | The PR was opened with `GITHUB_TOKEN` instead of the installation token |
| `unchanged` every run | The template produced nothing committable, or the agent only edited protected paths (`.github/`, `prompts/`, `.opencode-ci.json`, `opencode.json`) — those are restored and never shipped |
| Run blocked with exit 20 | The usage gate blocked it. That is the budget doing its job |
| `repo-connect doctor --live` fails | Manifest subscriber missing from the App installation, or receiver workflow missing/wrong topic |

## Offboarding

Remove the repository from `repo-connect.toml` subscriber lists, delete its
receiver workflows (`upstream-receive.yml`, `release-digest.yml`) and
`.github/workflows/opencode-ci.yml`, and close any open `opencode/*` pull
requests/branches. It no longer needs tokens or variables.
