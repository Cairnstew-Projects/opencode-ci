# Project hardening runner

`harden` and `verify` are built-in templates for a two-stage project run. An
explicit scheduled caller (for example `examples/repo-scheduled.yml`) runs
`harden` with `mode: apply` on its anchored every-other-day check and chains
`verify` automatically, opening a pull request for review. You can also start a
run with `workflow_dispatch` (manual defaults to `plan`), review the artifacts,
and decide what to keep.

## Why two stages

A single "clean up the project" prompt drifts: it rewrites instead of moving
code, skips verification, and reports success without evidence. Splitting the
work gives each stage one job and one contract.

| Template | Agent | Job |
|---|---|---|
| `harden` | build | Survey the project, rank phases, harden and modularize, verify each phase, hand off. |
| `verify` | build | Run the project's own checkers, classify failures, fix only what the change caused. |

`harden` is the runner. `verify` is the checker it chains into.

## Modes

Both templates take a `mode` variable so the same prompt works for a dry run
and a real change:

- `harden` `mode=plan` (default) — read-only: survey, ranked plan, proposed
  diffs in the response. `mode=apply` — edit the working tree in phases.
- `verify` `mode=report` — run checkers, change nothing. `mode=fix` (default) —
  repair `caused` failures only.

Other variables: `scope` (focus area; blank means the whole project).

## The safety envelope

The prompts are written to be safe to run unattended, but the workflow still
owns the blast radius:

- **Schedule is explicit opt-in and anchored.** A repository-owned scheduled
  workflow calls the defaults router with `schedule-group: day`; the `day` group
  runs harden only on the anchored every-other-day cadence (`harden-anchor` in
  the group config or workflow input); `enable-harden: false` disables it. The
  defaults router never accepts cron strings or infers `apply` from a schedule
  event. Manual dispatch defaults to `plan`.
- **Plan by default.** No edits and no pull request until `apply` is chosen;
  the explicit scheduled caller passes `mode: apply` itself.
- **One branch, one PR.** `apply` opens a pull request for review; nothing
  merges automatically. In the defaults flow the PR is then dispatched to
  `pr-review` through `opencode-ci.yml`.
- **Budget first.** The `gate` step runs before the paid step, and the ledger
  is cached across runs.
- **No scope widening.** The templates forbid reformatting untouched code,
  deleting tests, skipping checks, loosening linters, and touching secrets or
  CI environment files.
- **Stop on ambiguity.** A phase that needs a product decision is reported in
  the handoff instead of guessed.

## Chaining

`harden` returns a stable handoff (`## Survey`, `## Plan`, `## Changes`,
`## Verification`, `## Handoff`). Feed the response artifact to `verify` as
context:

```yaml
      - name: Harden and modularize
        id: harden
        uses: Cairnstew-Projects/opencode-ci@v0.4.0
        with:
          command: run
          prompt-template: harden
          vars: |
            mode=apply
          artifacts-dir: .opencode-ci

      - name: Verify the change
        id: verify
        if: steps.harden.outputs.exit_code == '0'
        uses: Cairnstew-Projects/opencode-ci@v0.4.0
        with:
          command: run
          prompt-template: verify
          vars: |
            mode=fix
          context: ${{ steps.harden.outputs.response_file }}
```

`verify` ends with `## Chain: stop | repeat`. On `repeat`, run it again; on
`stop`, every check passes or only out-of-scope failures remain. The same
handoff can also be consumed by a project's own CI once the pull request opens.

A complete, copy-pasteable workflow is in
[`examples/harden-project.yml`](../examples/harden-project.yml).

## Reviewing the output

Read these before merging an `apply` run:

1. The `## Survey` section — did it find the real build and check commands?
2. The `## Plan` — is each phase small and independently verifiable?
3. The `## Changes` — are they moves and minimal fixes, or a rewrite?
4. The `## Verification` table — every phase needs a command and a result.
5. The `## Handoff` — phases left open and why.

If the plan is a rewrite, stop and narrow `scope`. The templates treat a small,
verified change as the success case, not a large diff.
