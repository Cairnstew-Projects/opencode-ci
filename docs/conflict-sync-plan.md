# PR conflict sync plan

Status: **implemented** (2026-12-30).
Scope: `.github/workflows`, `internal/prompt/builtin`, `examples`, `scripts`,
`docs`, and workflow guards in `opencode-ci`.

## 1. Gap

A `pull_request` workflow does not run when the PR branch conflicts with its
base: GitHub cannot build `refs/pull/<n>/merge`, so the PR's
`statusCheckRollup` is empty. `opencode-pr-review.yml` correctly refuses to
merge without green checks and labels the PR `needs-human`
(`.github/workflows/opencode-pr-review.yml:486-494`). The scheduled janitor
(`scripts/janitor.sh:92-99`) only closes stale conflicting automation PRs and
deletes their branches; it never resolves the conflict.

That happened to `Cairnstew-Projects/spotify-toolkit#12`: PR #11 and #10 merged
into `master` after #12 opened, #10 touched `artwork.py`, `models.py`,
`rate_limit.py`, and `soloist.py` which #12 also changed, so #12 became
`CONFLICTING`/`DIRTY`, GitHub skipped its `pull_request` CI, and the review
merge step labelled it `needs-human`.

The built-in templates (`pr-review-fix`, `harden`, ...) only review or harden a
PR diff. None of them, and none of the workflows, sync a conflicting PR branch
with its base. Review-fix only replays its *own* new commit onto the remote head
(`.github/workflows/opencode-pr-review.yml:423`) and aborts on a conflict.

## 2. Goals and non-goals

**Goals**

- Automatically recover conflicts on eligible open PRs so a base-branch advance
  does not strand a PR with empty checks.
- Prefer a deterministic merge when git can merge without help: zero model
  spend, zero prompt text.
- When the merge conflicts, run one bounded, guarded model resolution with a
  new built-in template (`resolve-conflicts`) that removes conflict markers
  while preserving both sides' intent.
- Re-run the canonical checks before publishing; never push a broken merge.
- Preserve the existing safety model: same-repo/trusted authors only, skip
  `needs-human` and breaker labels, honour `OPENCODE_CI_PAUSED` and automatic
  `OPENCODE_AUTOFIX_ENABLED`, share the per-PR autofix fingerprint/daily cap/
  breaker, protect `.github/`, `.opencode-ci.json`, `prompts/`, `opencode.json`,
  never force-push, and leave the branch untouched on failure.
- Audit each sync on the PR with an updatable comment rather than silent writes.

**Non-goals**

- No change to normal `opencode-pr-review.yml` review/merge semantics.
- No automatic resolution of protected-file conflicts (CI workflows,
  automation config, prompts, `opencode.json`): those still need a human.
- No new cron or long-running daemon; base-branch `push` is the primary trigger,
  with a manual task and a janitor fallback for conflicts created by a PR head
  push.

## 3. Design

### 3.1 Trigger surface

1. **Base-branch push (primary, event-driven).**
   `opencode-defaults.yml` already calls the reusable workflow from callers
   that trigger on `push` to their default branch. Its `plan` job sets
   `run_pr_sync=true` for a `push` event on the default branch when
   `enable-pr-review` and the new `enable-pr-sync` are true (both default
   true), then calls the new reusable workflow `opencode-pr-sync.yml`.
   A push to `master` is exactly when a PR can become conflicting.
2. **Manual dispatch.** Add the `pr-sync` task to the centrally validated task
   list. `workflow_dispatch` with `task=pr-sync` and optional `pr-number` runs
   the same workflow on one PR or scans all eligible open PRs.
3. **Janitor fallback (daily, bounded).** `scripts/janitor.sh` dispatches
   `opencode-ci.yml` `task=pr-sync` for non-stale conflicting stable automation
   PRs (`opencode/*`, excluding `opencode/issue-*` and retired per-run branch
   names), skipping `needs-human`/`opencode-autofix-breaker` PRs. That covers a
   conflict introduced by a PR head commit (where `pull_request` workflows are
   again suppressed) and base merges performed with `GITHUB_TOKEN` (which
   suppress `push` workflows). The existing 24h stale close remains the
   backstop.

### 3.2 Eligibility (shared by discovery every trigger)

An open PR is eligible when all of the following hold:

- same-repository head (`head.repo.full_name == github.repository`),
  non-draft, base ref is the repository default branch;
- author is trusted: `author_association` is `OWNER`, `MEMBER`, or
  `COLLABORATOR`, or `user.type == "Bot"` other than `github-actions[bot]`;
- head ref is not `opencode/issue-*` (owned by the issue workflow);
- labels do not include `needs-human` or `opencode-autofix-breaker`;
- GitHub reports `mergeable=false` and `mergeable_state=dirty` (conflicting);
  an `unknown` mergeability is retried and skipped if still unknown.

These mirror `opencode-pr-review.yml`'s event gate so conflict sync cannot
touch a PR the PR pipeline would have skipped.

### 3.3 Merge strategy: merge base into head, never force-push

The PR branch is updated by merging `origin/<base>` into `origin/<head>`:

- The existing branch commits are preserved (no rewrite, so no force-push and
  no linear-history violation; the PR's eventual squash merge keeps the base
  branch linear).
- One merge handles any number of PR commits and any number of conflicts.
- A fast-forward push of the merge commit triggers the normal `synchronize`
  event; because the PR is now mergeable, GitHub runs `pull_request` checks and
  `opencode-pr-review.yml` can review/merge normally.

A clean merge is committed, validated with the caller's `checks`, and pushed
without the model, gate, or autofix guard (no spend). `OPENCODE_CI_PAUSED` and
automatic `OPENCODE_AUTOFIX_ENABLED` still gate the job before any push.

### 3.4 Model conflict resolution (only when needed)

When `git merge` stops on conflict:

1. Reject protected-path conflicts before spending budget: any conflicted path
   under `.github/`, `.opencode-ci.json`, `prompts/`, or `opencode.json` aborts
   the merge, labels `needs-human`, and comments why.
2. Record an autofix attempt with the PR's existing fingerprint
   (`pr-<n>`, `--issue <n>`) through the normal gate + autofix guard. At the
   attempt/daily/breaker cap the existing guard labels `needs-human`; no model
   runs and the remote branch is untouched.
3. Snapshot protected paths before the model and restore them afterwards (the
   model cannot change CI/config/prompts).
4. Run `opencode-ci run` with the new built-in `resolve-conflicts` template.
   The working tree already has conflict markers; the conflicted file list is
   passed as a variable and `git diff --no-color` is passed as the diff input.
5. Require the template's first output line `RESOLVED: yes|no`; `no` aborts,
   labels `needs-human`, and comments the model's unresolved items.
6. Verify the originally conflicted files contain no conflict markers, then run
   the caller's `checks` commands on the resolved tree before committing.
7. Commit the merge (`git add -A && git commit --no-edit`) and push it as a
   normal fast-forward with the repo-scoped App token (same token-fallback
   warning as pr-review). If the remote head advanced during the run, skip the
   push with a warning; the next trigger retries.

### 3.5 Bounds and audit

- Attempts share the `pr-<n>` fingerprint with `pr-review`, so combined
  conflict+review fix attempts stay under the configured per-PR cap and the
  rolling daily cap, and red merges still trip the shared breaker.
- Concurrency is per PR (`opencode-pr-sync-<n>`) so two syncs cannot race the
  same branch.
- A marker comment `<!-- opencode-ci:pr-sync -->` records the outcome (merged
  cleanly, resolved by the model, or why it was left to a human) and is updated
  in place on later syncs.
- Artifacts (`run.json`, `events.ndjson`, `response.md`, `prompt.md`) are
  uploaded as `opencode-pr-sync-<run_id>`; the ledger cache is restored only
  for the model path and saved when present.

### 3.6 Components

| Component | File | Change |
| --- | --- | --- |
| Built-in prompt | `internal/prompt/builtin/resolve-conflicts.md` | New `build` template: resolve current conflict markers preserving both sides' intent; structured `RESOLVED:` output; untrusted-input, verification, and scope constraints. |
| Reusable workflow | `.github/workflows/opencode-pr-sync.yml` | New: discover eligible conflicting PRs (or named `pr`), clean-merge or guarded model resolution, validate, commit, push, comment, artifacts. |
| Router | `.github/workflows/opencode-defaults.yml` | New `enable-pr-sync`/`pr-sync-template` inputs; route default-branch `push` and `task=pr-sync` to `opencode-pr-sync.yml`; add task validation. |
| Janitor | `.github/workflows/opencode-janitor.yml`, `scripts/janitor.sh` | Add `actions: write` to the App token; dispatch `task=pr-sync` for non-stale conflicting stable automation PRs, skip `needs-human`/breaker labels; summary count. |
| Workflow guards | `scripts/check-workflows.sh` | Regression guards: sync workflow exists, has gate/autofix gating, protected-path rejection, no force push, defaults routing, template present. |
| Prompt tests | `internal/prompt/prompt_test.go` | Assert `resolve-conflicts` has the required sections and `RESOLVED:` contract. |
| Docs | `docs/{defaults,autofix,architecture,prompts,runbook}.md`, `README.md` | Document trigger, task, template, guards, janitor fallback, and manual recovery. |

## 4. Phases and acceptance

- [x] **Phase 1 — template.** Add `resolve-conflicts.md`; `prompt lint --strict`
  passes; prompt test covers its contract.
- [x] **Phase 2 — reusable workflow.** Add `opencode-pr-sync.yml`; discovery
  filters to eligible conflicting PRs; clean merge pushes without a model;
  conflicts without protected paths run the guarded template; checks run before
  commit; push is non-force and skips on remote-head advance; comment/artifacts
  recorded.
- [x] **Phase 3 — router and janitor.** Defaults routes base-branch push and
  `task=pr-sync`; janitor dispatches `task=pr-sync` for non-stale conflicting
  stable automation PRs with bounded guard/attempt behavior and no dispatch for
  `needs-human`/breaker PRs.
- [x] **Phase 4 — guards and docs.** `scripts/check-workflows.sh` fails if the
  sync safety invariants regress; docs/README describe the new behaviour and
  manual recovery; all existing tests and workflow lint pass.

**Acceptance:** a conflicting eligible PR receives a merge commit (or guarded
model resolution), the branch becomes mergeable, `pull_request` checks run
again, and `pr-review` can merge; a protected-path conflict or failed/unresolved
resolution leaves the remote branch unchanged and labels `needs-human`; no
model spend occurs for a clean merge or when the gate/guard rejects; no
existing PR-review, autofix, or schedule behaviour regresses.
