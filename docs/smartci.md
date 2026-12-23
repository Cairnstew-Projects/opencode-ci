# smart-ci

`smart-ci` is a deterministic, **model-free** test suite built into
`opencode-ci`. It detects the infrastructure in a repository and auto-selects
the matching modular probes — so a Python project runs its configured linter
and tests while a Nix project runs `nix flake check --no-build`, without any
per-repository patching, tuning, or credentials.

Add it to any repository with one caller workflow:

```yaml
# .github/workflows/smart-ci.yml
on: [push, pull_request, workflow_dispatch]
permissions:
  contents: read
jobs:
  smartci:
    uses: Cairnstew-Projects/opencode-ci/.github/workflows/opencode-smartci.yml@main
```

[`examples/smartci.yml`](../examples/smartci.yml) is the complete file. The
repository's defaults router also runs it on `push` and `pull_request` when
`enable-smartci` is true (the default), so existing defaults users get it with
no caller changes; a manual `task: smartci` dispatch runs it explicitly.

## How selection works

1. `opencode-ci smartci plan` walks the project (skipping VCS, dependency,
   build, virtualenv, and cache directories) and records files and extension
   counts.
2. **Stacks** are detected from evidence: manifests (`pyproject.toml`,
   `flake.nix`, `go.mod`, `Cargo.toml`, `package.json`, `Dockerfile`, ...),
   file extensions, shebangs, and `.github/workflows/*.yml`.
3. Each stack owns one or more **probes**. A probe is one modular check with a
   pure `Select` decision: it consults the detected facts and whether its tool
   is on `PATH`, never the network or a model.
4. Probes that apply are selected. If a probe applies but no supported tool is
   installed, it is listed as **skipped** with the reason instead of failing
   the build. Set `smartci.failOnMissingTools` (or
   `--fail-on-missing-tools`) to make that a failure.

Selection is deterministic for a given tree and `PATH`, so `plan` and `run`
agree and the digest is reproducible.

## Built-in stacks and probes

| Stack | Probes | What runs |
|---|---|---|
| `python` | `python-lint` | Runs the linter the project configures (`[tool.pylint]`/`.pylintrc`, `[tool.ruff]`/`ruff.toml`, or `.flake8`): `ruff check --extend-exclude '*.ipynb' .`, `pylint .`, or `flake8 .`. Unconfigured projects are not linted, and a missing configured tool is a skip. |
| | `python-tests` | `uv run python -m pytest -q` when `uv.lock` and `uv` exist (so project dependencies resolve), `poetry run python -m pytest -q` with `poetry.lock`, or `python3 -m pytest -q` (falling back to `pytest -q`) otherwise, when test files (`test_*.py`, `*_test.py`, `tests/`, `conftest.py`, or pytest config) exist. `python -m` keeps the repository root importable for test helpers. |
| | `python-types` | `mypy .` or `pyright` when the project configures type checking (`mypy.ini`, `[tool.mypy]`, `pyrightconfig.json`, `[tool.pyright]`). |
| `nix` | `nix-flake-check` | `nix flake check --no-build` in the flake's directory when `flake.nix` exists. |
| `go` | `go-test`, `go-vet` | `go test ./...` and `go vet ./...` in the module directory. |
| `node` | `node-test`, `node-lint`, `node-typecheck` | The package manager script (`test`, `lint`, `typecheck`/`type-check`) with the detected manager (`pnpm`, `bun`, `yarn`, or `npm`). `node-typecheck` falls back to `tsc --noEmit` when `tsconfig.json` exists. The npm "no test specified" placeholder is not selected. |
| `rust` | `rust-test` | `cargo test` in the crate directory. |
| `shell` | `shell-shellcheck` | `shellcheck --severity=warning` over `.sh` files and shebang shell scripts. |
| `terraform` | `terraform-fmt` | `terraform fmt -check -recursive` (or `tofu` when `terraform` is absent) when `.tf` files exist. |
| `docker` | `docker-hadolint` | `hadolint` over `Dockerfile`, `Containerfile`, and `*.dockerfile`. |
| `github-actions` | `actions-actionlint` | `actionlint` over `.github/workflows/*.yml` and `*.yaml`. |

The probes are deliberately high-signal and cheap: each maps to a real
configured check in the project, and a repository with no matching stack runs
no probes. Detection and selection are covered by table tests for each stack.

## Reusable workflow

`.github/workflows/opencode-smartci.yml` is a two-job reusable workflow:

- **plan** checks out the caller, runs `opencode-ci smartci plan`, and exposes
  `has_python`, `has_nix`, `has_go`, `has_node`, `has_rust`, `has_shell`,
  `has_terraform`, `has_docker`, `has_github_actions`, `probe_count`, and
  `probes` outputs.
- **run** is skipped when no probes were selected. Otherwise it sets up only
  the runtimes for detected stacks (`actions/setup-python`,
  `actions/setup-go`, `cachix/install-nix-action`), installs `pytest`, `ruff`,
  and `pylint` for Python projects when `install-tools` is true, then runs the
  selected probes. Missing tools that were not installed are reported as
  skipped. The report is written to `.opencode-ci/smartci.md`, uploaded as an
  artifact, appended to the job summary, and exposed as workflow outputs.

Inputs (all optional):

| Input | Default | Meaning |
|---|---|---|
| `path` | `.` | Directory to detect and test. |
| `out` | `.opencode-ci/smartci.md` | Report path (Markdown, or JSON when `--json` is passed through `extra-args`). |
| `mode` | `run` | `plan` reports the selection without executing probes. |
| `only` | `""` | Comma-separated stacks or probe ids to restrict selection to. |
| `disable` | `""` | Comma-separated stacks or probe ids to exclude. |
| `timeout` | config (`10m`) | Per-probe timeout (Go duration). |
| `setup-python` | `3.12` | Python version for `actions/setup-python` (empty selects 3.12). |
| `setup-uv` | `false` | Install `uv` before the project setup command. |
| `setup` | `""` | Shell command to prepare project dependencies before the run (runs after automated runtime setup). The defaults router forwards its `setup`, `setup-python`, and `setup-uv` inputs. |
| `install-tools` | `true` | Install `pytest`, `ruff`, and `pylint` for detected Python projects. |

Outputs: `status`, `passed`, `failed`, `skipped`, `failed_probes`, `report`,
`probe_count`, and the per-stack `has_*` booleans.

## CLI

```bash
opencode-ci smartci list                 # stacks and probe catalog
opencode-ci smartci plan --path .        # detection + selection (Markdown or --json)
opencode-ci smartci run --path . --out .opencode-ci/smartci.md
```

Flags shared by `plan` and `run`:

| Flag | Default | Meaning |
|---|---|---|
| `--path` | `.` | Directory to detect and test. |
| `--config` | discovered | Config file (also accepted before the subcommand, as the composite action passes it). |
| `--json` | `false` | Print JSON instead of Markdown. |
| `--out` | stdout | Write the report to a file. |
| `--only` | config | Restrict selection to stacks or probe ids (repeatable or comma-separated). |
| `--disable` | config | Exclude stacks or probe ids (repeatable or comma-separated). |
| `--timeout` | config | Per-probe timeout (`10m` default). |
| `--no-github` | `false` | Skip `GITHUB_OUTPUT` and `GITHUB_STEP_SUMMARY` writes. |

`run` also accepts `--fail-on-missing-tools` and `--max-output` (per-probe
output capture cap in bytes, default 16384; the head and tail are kept with a
truncation marker).

Exit codes: `0` when every probe passed or was skipped, `1` when any probe
failed (or a missing tool counted under `--fail-on-missing-tools`), `2` for
usage errors. A timeout is reported as exit code `124` on the probe record and
kills the probe's process group.

GitHub Actions outputs written by the CLI are namespaced:

- `plan`: `smartci_has_<stack>` for every stack (`true`/`false`),
  `smartci_probes`, `smartci_runnable_probes`, `smartci_probe_count`,
  `smartci_plan_file`.
- `run`: the same selection outputs plus `smartci_status` (`passed`/`failed`),
  `smartci_passed`, `smartci_failed`, `smartci_skipped`,
  `smartci_failed_probes`, and `smartci_report`.

## Composite action

`action.yml` accepts `command: smartci` with flags in `extra-args`:

```yaml
- uses: Cairnstew-Projects/opencode-ci@v0.7.2
  with:
    command: smartci
    extra-args: run --path . --out .opencode-ci/smartci.md
    oidc: false
    install-opencode: false
```

It exposes the `smartci_*` and `smartci_has_*` outputs for downstream steps.
No model is invoked, so no OIDC exchange or API key is needed.

## Configuration

All overrides are optional and live under `smartci` in `.opencode-ci.json`:

```json
{
  "smartci": {
    "disable": ["docker"],
    "only": [],
    "timeout": "5m",
    "failOnMissingTools": false
  }
}
```

| Field | Type | Default | Meaning |
|---|---|---|---|
| `disable` | string[] | `[]` | Stacks or probe ids to exclude. |
| `only` | string[] | `[]` | Restrict selection to these stacks or probe ids. |
| `timeout` | duration | `10m` | Per-probe command timeout. |
| `failOnMissingTools` | bool | `false` | Treat a selected probe whose tool is unavailable as a failure. |

`disable` wins over `only`. Unknown stack or probe ids fail config
validation. See [`configuration.md`](configuration.md#smartci).

## Safety

- No model, no credentials, no OIDC, and no secret handling: the suite reads
  the checked-out tree and runs standard project tools.
- Probes run in the repository root or the directory of the manifest that
  selected them; output is captured and bounded, and a timed-out probe's
  process group is killed.
- The reusable workflow requests `contents: read` only and installs nothing
  beyond the runtimes for detected stacks plus the three lightweight Python
  tools when `install-tools` is enabled.
- Detection skips `.git`, dependency and build directories, virtualenvs,
  `.opencode`/`.direnv`/`.devenv` tool state, `templates` scaffolding, and
  caches, so vendored or generated code never selects a stack or runs a probe.
  A Python project needs a manifest/config (`pyproject.toml`, `uv.lock`,
  linter config, ...) rather than a loose `.py` script in a polyglot repo.
