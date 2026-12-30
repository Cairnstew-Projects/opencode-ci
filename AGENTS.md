# AGENTS.md — working in opencode-ci

This repository is a standalone Go CLI plus a composite GitHub Action. It is
*not* a NixOS module; the flake only packages the binary and provides a dev
shell.

## Read first

- `README.md` — user-facing behaviour and the budget model.
- `docs/architecture.md` — package boundaries and data flow.
- `docs/gate.md` — decision procedure and exit codes.
- `docs/configuration.md` — every config field.

## Commands

```bash
nix develop                      # toolchain
just test                        # go test ./... -race -count=1
just build                       # ./bin/opencode-ci
nix build .#opencode-ci
nix flake check --no-build
./bin/opencode-ci prompt lint --strict prompts/
./bin/opencode-ci prompt new <name>       # scaffold a template
```

Go is not installed globally on the author's machine; use `nix shell nixpkgs#go`
(or `nix develop`) and set `CGO_ENABLED=0` when building outside the dev shell.

## Invariants

1. **No third-party Go dependencies.** The binary must build with
   `vendorHash = null`. If a dependency is unavoidable, update `flake.nix` and
   the architecture doc in the same PR.
2. **Don't break the safety-net rule.** A chain's last entry is cap-free or
   `blockedTerminal`; `chain.Validate` enforces it. Never allow a capped
   terminal.
3. **Percentages only.** The usage API has no dollar amounts. Do not introduce
   a dollar conversion into gate or chain logic.
4. **stdout is machine output.** Logs and human diagnostics go to stderr.
5. **Secrets are registered** with `logx.AddSecret`/`github.Mask`; never print
   them.
6. **Prompts are linted.** Any template change must pass
   `opencode-ci prompt lint --strict`.
7. **Never widen credential scope.** Do not write `OPENCODE_API_KEY` to
   `GITHUB_ENV`. Pass it to the run step only; keep `auth.json` under an
   ephemeral `XDG_DATA_HOME`; scrub artifacts before upload.
8. **Subagents are not used here** (this repo is small); just work directly.

## Where to change what

| Change | Files |
|---|---|
| Gate thresholds / guards | `internal/gate/gate.go`, `gate_test.go`, `docs/gate.md` |
| Model chain rules | `internal/chain/chain.go`, `chain_test.go`, `docs/configuration.md` |
| Config fields/defaults | `internal/config/config.go`, `config_test.go`, `schema/opencode-ci.schema.json`, `docs/configuration.md` |
| Schedule groups / cadence | `internal/schedule/*.go`, `internal/cli/schedule_cmd.go`, `.github/workflows/opencode-defaults.yml`, `schema/opencode-ci.schema.json`, `docs/{configuration,defaults,runbook}.md` |
| opencode invocation | `internal/runner/runner.go`, `runner_test.go` |
| Prompt templates/rules | `internal/prompt/builtin/*.md`, `internal/prompt/prompt.go`, `docs/prompts.md`, `docs/efficiency.md` |
| Slop scan / anti-slop prompts | `internal/slop/slop.go`, `internal/cli/slop_cmd.go`, `internal/prompt/lint.go`, `internal/prompt/builtin/{slop-review,deslop,test-audit}.md`, `.github/workflows/opencode-slop.yml`, `docs/slop.md` |
| Smart auto-selected tests / probes | `internal/smartci/*.go`, `internal/cli/smartci_cmd.go`, `internal/config/config.go`, `schema/opencode-ci.schema.json`, `action.yml`, `.github/workflows/opencode-smartci.yml`, `.github/workflows/opencode-defaults.yml`, `examples/smartci.yml`, `docs/smartci.md`, `docs/configuration.md` |
| GitHub outputs | `internal/github/github.go`, `internal/cli/*_cmd.go`, `action.yml` |
| Repo-connect manifest / receivers | `repo-connect.toml`, `scripts/repo-list.sh`, `.github/workflows/opencode-{upstream,release}-publish.yml`, `examples/{upstream-receive,release-digest}.yml`, `docs/upstream.md`, `docs/new-repository.md` |
| Failed-run sweep | `internal/failures/*.go`, `internal/cli/failures_cmd.go`, `examples/ci-failures.yml`, `docs/failures.md` |
| Network status checks / metrics | `internal/network/*.go`, `internal/cli/network_cmd.go`, `internal/github/{client,network,artifacts,pulls,workflows}.go`, `docs/network.md` |
| PR conflict sync | `.github/workflows/opencode-pr-sync.yml`, `.github/workflows/opencode-defaults.yml`, `internal/prompt/builtin/resolve-conflicts.md`, `scripts/janitor.sh`, `docs/autofix.md` |
| Default builtins setup | `.github/workflows/opencode-defaults.yml`, `.github/workflows/opencode-{issue,pr-review,harden,feature,docs,failures,manual,gate}.yml`, `examples/repo-defaults.yml`, `docs/defaults.md` |
| Explicit schedules / health / janitor | `.github/workflows/opencode-{scheduled,health,janitor,canary,upstream-sweep}.yml`, `.github/workflows/upstream-watch.yml`, `examples/{repo-scheduled,ci-failures,nightly-docs,upstream-watch}.yml`, `scripts/{health-check,check-workflows}.sh`, `docs/{defaults,runbook,failures,upstream}.md` |
| Upstream filing / local receivers | `internal/upstream/{file,sweep,receive,digest}.go`, `internal/cli/upstream_cmd.go`, `internal/cli/upstream_receive_cmd.go`, `upstream/action.yml`, `.github/workflows/opencode-upstream-sweep.yml`, `docs/upstream.md` |
| Packaging | `flake.nix`, `.goreleaser.yaml` |

## Testing expectations

- Every bug fix gets a regression test that fails against the old behaviour.
  Name the failure mode in the test or a comment.
- `runner` tests use a fake `opencode` shell script; keep them hermetic (no
  network, `io.Discard` for output).
- CLI tests call `cli.Run` directly with fixtures and assert exit codes.
- Do not add tests that call the real usage API.

## Commits

Conventional prefixes; one logical change per commit. The repository is public
and CI runs on push.
