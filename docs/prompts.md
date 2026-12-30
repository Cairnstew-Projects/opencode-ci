# Authoring prompts and actions

A prompt is a Markdown file with frontmatter. An action is the composite
action that runs it. You should not need to touch Go to add either.

## Create a prompt in one command

```bash
opencode-ci prompt new review-security \
  --description "Review authentication and authorization changes"
```

That writes `prompts/review-security.md` with a lint-clean skeleton. Edit the
task, constraints, and output contract, then check it:

```bash
opencode-ci prompt lint --strict prompts/review-security.md
opencode-ci prompt render --template review-security --no-preamble
```

Flags may come before or after the name; both work.

## Anatomy

```markdown
---
name: review-security
description: Review authentication and authorization changes
agent: plan
---
## Task

Review the supplied diff for authentication and authorization regressions.

{{.request}}

## Constraints

- Read-only: do not edit files.
- Report only issues you can justify from the diff.

## Output

Return a Markdown list with severity, file and line, the problem, and a fix.
```

- **Frontmatter.** `description` is required and linted. `agent` selects an
  OpenCode agent (`build` or `plan` are built in). `model` optionally pins one.
- **`## Task`.** One job. Say what the input is and what done means.
- **`## Constraints`.** The boundaries. Without them the model widens scope.
- **`## Output`.** The exact shape the next step or a human will read.

`prompt lint` fails on a missing task or description and warns on a missing
output contract or constraints. It also enforces the anti-slop default rules:
a template that reads a diff/log/issue/digest/context must say to treat it as
untrusted data (`untrusted-input`); a `build` template must state a
verification contract (`verification-honesty`) and a scope limit
(`scope-limit`). See [`slop.md`](slop.md) and
[`efficiency.md`](efficiency.md#lint-rules).

## Variables

Pass values with `--var key=value` (repeatable) or the action's `vars` input:

```bash
opencode-ci run --prompt-template implement --var request="Add a --json flag"
```

Use `{{.request}}` for a required variable. Use
`{{default "fallback" .optional}}` for an optional one so an omitted variable
does not render as `<no value>`.

```markdown
Mode: {{default "plan" .mode}}
```

`vars` is newline-separated, in the CLI and in the action's `vars` input, so a
value cannot span lines. For a multi-line input such as an issue body, write it
to a file and pass the path with `context` (or `--context`); see
[Chain prompts](#chain-prompts).

## Context and diff

Do not ask the model to read the repository. Hand it a diff or named files:

```bash
git diff --no-color origin/main...HEAD > pr.diff
opencode-ci run --prompt-template review --diff pr.diff \
  --context AGENTS.md --context docs/architecture.md
```

Files are appended under `## Repository context`, truncated per file with an
explicit `… [truncated]` marker. The model is told not to assume anything about
files that were excluded.

## Local templates vs built-ins

| You are adding | Write to | How it is picked up |
|---|---|---|
| A template for one repository | `prompts/<name>.md` | `prompt-template: <name>` (local wins) |
| A template shipped in this repo | `internal/prompt/builtin/<name>.md` | Embedded in the binary |
| A template in `opencode-ci` itself | `prompts/<name>.md` | `prompts` is a symlink to the built-in dir |

`prompt-template` searches `prompt-dir` (default `prompts`) first, then the
embedded templates. A local file with the same name shadows the built-in; it is
listed and linted once. Use a different name if you want both available.

To ship a built-in:

```bash
opencode-ci prompt new review-security   # writes through the symlink
opencode-ci prompt lint --strict prompts/
```

`builtin.go` embeds `builtin/*.md`, so no registration step is needed. Add a
test only if the template has structured parsing; the lint test covers every
built-in automatically.

## Wire it into a job

```yaml
- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  with:
    command: run
    prompt-template: review-security
    vars: |
      request=${{ github.event.pull_request.title }}
    diff: pr.diff
    agent: plan
    artifacts-dir: .opencode-ci
```

The reusable workflow (`Cairnstew-Projects/opencode-ci/.github/workflows/opencode.yml`)
takes the same `prompt-template`, `vars`, `context`, `diff`, `agent`, and
`model` inputs. Use the action directly when you need a step between checkout
and run (for example, building a diff).

## Chain prompts

Prompts compose through artifacts. `run` writes `response.md` under the run
directory and exposes its path as the `response_file` output:

```yaml
- name: Capture the issue
  env:
    GH_TOKEN: ${{ secrets.GITHUB_TOKEN }}
  run: |
    gh issue view "${{ github.event.issue.number }}" --json title,body \
      --jq '"# \(.title)\n\n\(.body)"' > "$RUNNER_TEMP/issue.md"

- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  id: plan
  with:
    command: run
    prompt-template: triage
    # `vars` is newline-separated, so the multi-line body travels as a file.
    context: ${{ runner.temp }}/issue.md

- uses: Cairnstew-Projects/opencode-ci@v0.4.0
  if: steps.plan.outputs.exit_code == '0'
  with:
    command: run
    prompt-template: implement
    vars: |
      request=${{ github.event.issue.title }}
    context: ${{ steps.plan.outputs.response_file }}
```

`issue-fix` does this triage-then-implement loop in one run; see
[`examples/issue-fix.yml`](../examples/issue-fix.yml).

`issue-fix` can also report a defect whose root cause is in another repository:
it writes `upstream.json`, and `opencode-ci upstream file` validates and files it
in an owner-controlled repository. See [`upstream.md`](upstream.md).

`harden` → `verify` is the built-in example; see [`harden.md`](harden.md).
`slop scan` → `slop-review` (plan) or `deslop` → `verify` (apply) is the
anti-slop chain; see [`slop.md`](slop.md).

`failures list --out digest.md` plus `ci-review` is a third pair: the sweep
writes a deterministic digest and the prompt classifies each failure, fixing
only the safe ones. It is opt-in because a broken workflow should not be
auto-edited by a run the workflow triggered; see [`failures.md`](failures.md).

`resolve-conflicts` is the conflict-recovery prompt used by
`opencode-pr-sync.yml`: it edits the conflicted working tree, preserves both
sides' intent, and ends with `RESOLVED: yes|no` so the workflow only commits
and pushes when the resolution is safe; see [`autofix.md`](autofix.md#pr-conflict-sync).

## Adding an action or workflow

The composite action is the product surface; a new workflow is usually a thin
wrapper around it. To add one:

1. **Copy an example.** Start from `examples/gate-only.yml`,
   `examples/pr-review.yml`, `examples/pr-review-fix.yml`,
   `examples/issue-fix.yml`, or `examples/harden-project.yml`.
2. **Default to safe.** `workflow_dispatch` with a `confirm-spend` input for
   anything that calls the model. Use `plan`/`report` modes by default.
3. **Gate first.** Put `command: gate` before the paid step and branch on
   `should_run`.
4. **Use OIDC on `main`/tags.** PR jobs cannot use the `production` environment
   credential; use a repo-scoped key (see
   [`credentials.md`](credentials.md)).
5. **Never add a secret input.** Composite actions cannot read `secrets`; take
   the key as `opencode-api-key` and pass `${{ secrets.OPENCODE_API_KEY }}`.
6. **Validate.** `actionlint` and `action-validator` cover the syntax; the
   `Actions` check runs them in CI.

To add an input to the existing action:

- Declare it under `inputs:` in `action.yml`.
- Pass it into the run step as `INPUT_<NAME>` and append the CLI flag in the
  `case "$INPUT_COMMAND"` block.
- Add an output under `outputs:` only if a caller needs it.
- Update `docs/integration.md` and `README.md`, and run
  `action-validator action.yml`.

Do not widen credential scope while doing this. The key stays in the run
step's environment; it is never written to `GITHUB_ENV` (see `SECURITY.md`).

## Lint rules

`opencode-ci prompt lint` is the merge gate. It errors on a missing description
or task section, placeholders, and secret patterns; it warns on a missing output
contract or constraints, whole-repo reads, vague language, and oversized
templates. The full table is in
[`efficiency.md`](efficiency.md#lint-rules).

Run it in CI so prompt quality is a required check:

```yaml
- run: opencode-ci prompt lint --strict prompts/
```

## Checklist

- [ ] `opencode-ci prompt new <name>` scaffolded (or copied from a built-in).
- [ ] `description`, `## Task`, `## Constraints`, `## Output` are specific.
- [ ] Required variables are documented; optional ones use `default`.
- [ ] `opencode-ci prompt lint --strict` passes.
- [ ] `opencode-ci prompt render --template <name>` shows the real prompt.
- [ ] The job gates first, and PR jobs do not use the production credential.
- [ ] A manual run was exercised (and the artifact reviewed) before scheduling.
