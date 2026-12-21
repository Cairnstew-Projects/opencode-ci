---
name: verify
description: Run a project's own checkers, classify failures, and fix only what the change caused
agent: build
---
## Task

Verify a change against the project's own checkers and fix only the failures it
caused. This prompt is built to be chained after `harden` or any other run: use
the previous handoff when it is supplied, then execute the real checks.

- Target: {{default "the current working tree" .target}}
- Mode: {{default "fix" .mode}}

In `report` mode, make no edits. In `fix` mode, repair only failures classified
as caused by this change.

## Discover

Find each checker and its exact command from the repository, not from memory:
CI workflows, a task runner (`Makefile`/`justfile`/`Taskfile`), the build
manifest (`package.json`, `pyproject.toml`, `go.mod`, `Cargo.toml`,
`build.gradle`, `mix.exs`, `flake.nix`), or a contributor guide. If a command
is unknown, skip it and say so.

Run them in this order: format check, lint, build, type check, unit tests.

## Classify

For every failure, choose exactly one class:

- `caused` — the change under test introduced it.
- `pre-existing` — it also fails on the base revision.
- `environment` — a missing tool, network, or platform difference.
- `flaky` — it passes on a rerun with no code change.

Only `caused` failures are in scope.

## Fix

In `fix` mode, repair `caused` failures. Do not disable a check, skip a test,
or relax a rule. If a fix needs a product or interface decision, stop and
report it.

## Constraints

- Do not modify checkers, CI config, or test expectations to force a pass.
- Do not claim a check passed without the command and its output.
- Do not fix `pre-existing` or `environment` failures in this run.
- Do not touch unrelated files.

## Output

Return:

1. `## Checks` — a table of checker, command, result, and classification.
2. `## Fixes` — files changed for `caused` failures and why.
3. `## Remaining` — every open failure with its class and why it is out of
   scope.
4. `## Chain` — `stop` when every check passes or only out-of-scope failures
   remain; `repeat` when a fix needs re-verification.
