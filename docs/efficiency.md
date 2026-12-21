# Efficiency and consistency

Autonomous CI prompts fail in predictable ways: they ask for too much context,
leave the output shape implicit, tolerate vague instructions, and silently
change unrelated code. `opencode-ci` makes the good shape the easy one.

## Prompts are code

Templates are Markdown files with frontmatter:

```markdown
---
name: review
description: Review a diff for correctness, scope, and missed tests
agent: plan
model: opencode-go/deepseek-v4.1-flash
---
## Task
Review the supplied diff. ...

## Constraints
- Read-only: do not edit files.
- Report only issues you can justify from the diff.

## Output
Return a Markdown list with severity, file and line, the problem, and a fix.
```

Built-ins ship inside the binary, so `--prompt-template review` works without a
`prompts/` directory:

| Template | Agent | Use |
|---|---|---|
| `implement` | build | Scoped change from a request/issue. |
| `fix-ci` | build | Diagnose a failing run from logs. |
| `ci-review` | build | Review a digest of recent failed runs; classify, then fix only the safe ones. |
| `review` | plan | Read-only diff review (built-in `plan` agent). |
| `pr-review-fix` | build | Review a PR diff and fix blockers in place; reviews a clean diff without editing. |
| `issue-fix` | build | Triage a GitHub issue; implement the smallest fix when the verdict is `actionable`. |
| `triage` | plan | Classify and plan without editing. |
| `docs` | build | Update docs to match a change. |
| `harden` | build | Survey, harden, and modularize a project in verified phases. |
| `verify` | build | Run the project's checkers and fix only caused failures. |

`harden` and `verify` are a pair: `harden` returns a handoff, `verify` consumes
it and runs the project's own checkers. Use them from a manual
`workflow_dispatch`, not a scheduled workflow. See
[`harden.md`](harden.md).

The templates use OpenCode's built-in `build` and `plan` agents so they work in
any repository. If your project defines a dedicated `reviewer` or `planner`
agent, pass `--agent` (or set `agent:` in the template) to use it.

Scaffold a new template in one command:

```bash
opencode-ci prompt new review-security --description "Review auth changes"
opencode-ci prompt lint --strict prompts/review-security.md
```

The full authoring guide, including variables, chaining, and wiring a job, is
[`prompts.md`](prompts.md).

`prompts/` in this repository is a symlink to the embedded directory, so the
same files are editable by humans and shipped in the binary. A local template
with the same name shadows a built-in and is listed once.

## The CI preamble

Unless `--no-preamble` is passed, every prompt starts with a fixed contract:

```
You are running headlessly in CI. Do not ask questions or wait for confirmation.
Make reasonable decisions, state assumptions briefly, and keep changes minimal.
Do not touch unrelated files, do not reformat code you did not change, and do
not add dependencies unless the task requires it. If tests exist, run the
relevant ones and report the exact command and result. End with a short
structured summary (what changed, how it was verified, anything left undone).
```

It addresses the most common autonomous-agent failure modes in one place.

## Lint rules

`opencode-ci prompt lint` encodes the review checklist:

| Rule | Severity | Catches |
|---|---|---|
| `frontmatter-description` | error | Undocumented template. |
| `task-section` | error | No `## Task`/`## Goal`. |
| `output-contract` | warn | No explicit output shape. |
| `constraints` | warn | No "do not" boundaries. |
| `placeholder` | error | `TODO`, `FIXME`, `<insert`, `REPLACE_ME`. |
| `whole-repo` | warn | "read the entire repository" (cost and focus). |
| `secret-pattern` | error | `sk-…`, `ghp_…`, `AKIA…`, private keys. |
| `vague-language` | warn | "maybe", "perhaps", "if you want", "try to". |
| `untrusted-input` | warn | Reads a diff, log, issue, digest, or context without saying to treat it as untrusted data. |
| `verification-honesty` | warn | `build` template has no verification contract (command and result, never claim unrun passes). |
| `scope-limit` | warn | `build` template does not forbid unrelated edits or reformatting untouched code. |
| `oversize` | warn | Template larger than 64 KiB. |

Run it in CI so prompt quality is a merge gate:

```yaml
- run: opencode-ci prompt lint --strict prompts/
```

## Deterministic invocation

`opencode-ci run` fixes the knobs that make runs incomparable:

| Knob | Effect |
|---|---|
| `--format json` | Machine-readable NDJSON events, not a TUI. |
| `--archived` | CI sessions stay out of interactive session lists. |
| `--auto` | No interactive permission prompt can hang the job. |
| resolved `--model` | Budget-aware, logged, and recorded in artifacts. |
| wall-clock timeout | Process group is killed if opencode overruns. |
| `prompt.md` artifact | The exact input is recoverable after the fact. |

## Context budgeting

Prefer **a diff or a named file list** over "the whole repository":

```yaml
- run: git diff --no-color origin/main...HEAD > pr.diff
- uses: Cairnstew-Projects/opencode-ci@main
  with:
    command: run
    prompt-template: review
    diff: pr.diff
    context: |
      AGENTS.md
      docs/architecture.md
    max-context-bytes: "131072"
```

Files are appended under `## Repository context`, truncated per-file with an
explicit `… [truncated]` marker when they exceed `maxContextBytes`. The model is
told not to assume anything about files that were not included. The assembled
prompt is piped to `opencode run` on stdin, so `max-context-bytes` is a
cost/quality dial rather than an OS `argv` limit.

## Model choice as a budget decision

The chain is not just a fallback list; it is the price/quality dial:

- Lead with the model whose quality you need for the common case.
- Give it the tightest caps.
- End with a cap-free free model so ordinary work degrades instead of failing.
- Use `blockedTerminal` for workflows where a degraded model is worse than no
  run (for example, a security-sensitive review).

Tune from the decision log rather than guesswork:

```bash
jq -r -s '
  group_by(.ts / 86400 | floor)[]
  | (.[0].ts | todate | .[0:10]) as $day
  | ([.[] | select(.chosen != "") | .chosen] | group_by(.) | map("\(.[0])=\(length)") | join(", ")) as $picks
  | "\($day)  \($picks // "blocked")"
' .opencode-ci/model-select.log
```

## Loop and retry discipline

- Prefer one larger, well-contextualised run over three vague retries.
- If a run fails, fix the prompt or the code, not just the temperature.
- Never wrap `opencode-ci run` in `retry: 5`. A retry loop is the single fastest
  way to cross a monthly cap; the gate will stop it, but the wasted runs still
  consume rolling/weekly budget.
- Use `runDelta` with `action: block` for unattended jobs that must not exceed a
  per-run allowance.

## Measuring a run

Every run leaves a reviewable trail:

```bash
opencode-ci report --run-dir .opencode-ci/runs/20261210T120000Z --json
```

It summarises event types, session id, tokens, cost (when the stream exposes
it), errors, and usage deltas. Use it to compare prompts across runs instead of
relying on memory.
