#!/usr/bin/env bash
# Static drift guard for workflow credentials, PR-review concurrency, and the
# explicit-schedule allowlist: every App token mint must request explicit
# permissions and explicit repositories instead of silently inheriting the
# installation's entire permission set, and only allowlisted repository-owned
# workflows may declare an on.schedule.
set -euo pipefail

python3 - <<'PY'
import pathlib, re, sys

files = (
    sorted(pathlib.Path(".github/workflows").glob("*.yml"))
    + sorted(pathlib.Path("examples").glob("*.yml"))
    + [pathlib.Path("action.yml"), pathlib.Path("upstream/action.yml")]
)
problems = []
checked = 0
for path in files:
    lines = path.read_text().splitlines()
    for i, line in enumerate(lines):
        if "uses: actions/create-github-app-token@" not in line:
            continue
        checked += 1
        indent = len(line) - len(line.lstrip())
        block = [line]
        for nxt in lines[i + 1:]:
            if not nxt.strip():
                block.append(nxt)
                continue
            nxt_indent = len(nxt) - len(nxt.lstrip())
            stripped = nxt.lstrip()
            if nxt_indent < indent or (nxt_indent == indent and stripped.startswith("- ")):
                break
            # A sibling step key at the same indent ends the uses: block's with:
            if nxt_indent <= indent and not stripped.startswith(("with:", "uses:")):
                break
            block.append(nxt)
        text = "\n".join(block)
        perms = re.findall(r"permission-([a-z0-9-]+):\s*(\S+)", text)
        if not perms:
            problems.append(f"{path}:{i+1}: create-github-app-token has no explicit permission-* scope")
        for name, value in perms:
            if value not in ("read", "write"):
                problems.append(f"{path}:{i+1}: permission-{name} has unsupported level {value!r}")
        if not re.search(r"^\s*repositories:\s*\S+", text, re.M):
            problems.append(f"{path}:{i+1}: create-github-app-token has no explicit repositories input")

    # External actions must be pinned to a full commit SHA. References inside
    # Cairnstew-Projects/opencode-ci are audited separately (internal seam).
    for i, line in enumerate(lines):
        m = re.search(r"uses:\s+([^\s#]+)", line)
        if not m:
            continue
        ref = m.group(1)
        if ref.startswith("./") or ref.startswith("Cairnstew-Projects/opencode-ci"):
            continue
        if not re.match(r"^[^@]+@[0-9a-f]{40}$", ref):
            problems.append(f"{path}:{i+1}: action {ref} is not pinned to a 40-char commit SHA")

    # Regression guard: opencode-pr-review.yml skips ineligible
    # pull_request runs (bot-authored, draft, fork, or untrusted author) at
    # the job `if`, but workflow-level concurrency is evaluated before that
    # job condition. If those runs share the PR-keyed group, they cancel the
    # workflow_dispatch review triggered for a bot-authored PR. The group must
    # give ineligible runs a unique (run_id) group instead.
    pr_review = pathlib.Path(".github/workflows/opencode-pr-review.yml")
    if pr_review.exists():
        text = pr_review.read_text()
        m = re.search(r"^concurrency:\n(?:[ \t].*\n)+", text, re.M)
        block = m.group(0) if m else ""
        if ("skip-" not in block
                or "github.run_id" not in block
                or "github.event.pull_request" not in block):
            problems.append(
                f"{pr_review}: concurrency must isolate skipped pull_request "
                "runs from the PR-keyed group (else they cancel dispatched reviews)"
            )

    # Regression guard: bot-authored issues must enter the issue workflow and
    # default to fix mode instead of falling through to review mode.
    for issue_wf in (
        pathlib.Path(".github/workflows/opencode-issue.yml"),
        pathlib.Path("examples/issue-fix.yml"),
    ):
        if not issue_wf.exists():
            continue
        text = issue_wf.read_text()
        if not re.search(r"github\.event\.issue\.user\.type\s*==\s*['\"]Bot['\"]", text):
            problems.append(
                f"{issue_wf}: bot-authored issues are not allowed through the job gate"
            )
        if not re.search(r"AUTHOR_TYPE:\s*\$\{\{\s*github\.event\.issue\.user\.type\s*\}\}", text):
            problems.append(
                f"{issue_wf}: bot-authored issues do not default to fix mode"
            )

    # Regression guard: automatic issue fixing must stay gated by the autofix
    # guard and kill switches, and only close after post-merge CI is green.
    issue_wf = pathlib.Path(".github/workflows/opencode-issue.yml")
    if issue_wf.exists():
        text = issue_wf.read_text()
        for needle, message in (
            ("command: autofix", "missing autofix guard step"),
            ("OPENCODE_AUTOFIX_ENABLED", "missing autofix kill switch"),
            ("steps.autofix.outputs.allowed", "autofix guard output not gating the run"),
            ('[ "${CI_STATE:-}" = "green" ]', "issue close is not gated on green CI"),
            (
                "github.event.action == 'opened' || github.event.action == 'reopened'",
                "issue auto-fix is not restricted to opened/reopened events",
            ),
            (
                "Close superseded pull requests",
                "issue settle does not close superseded PRs",
            ),
        ):
            if needle not in text:
                problems.append(f"{issue_wf}: {message} ({needle!r} missing)")
    pr_wf = pathlib.Path(".github/workflows/opencode-pr-review.yml")
    if pr_wf.exists():
        text = pr_wf.read_text()
        for needle, message in (
            ("statusCheckRollup", "PR merge is not gated on check status"),
            ("OPENCODE_AUTOFIX_ENABLED", "missing autofix kill switch"),
            ("command: autofix", "missing PR autofix guard step"),
            ("opencode/issue-", "issue-fix PRs are not excluded from event review"),
            ("GITHUB_RUN_ID", "PR check gate does not exclude its own in-progress run"),
            ('contains("/runs/" + $run + "/")', "PR check gate does not filter checks by run URL"),
            ("needs.resolve.outputs.active == 'true'", "review-fix is not gated on the resolve job's active output"),
            ("auto_merge=true", "synthetic host-branch auto-merge PRs are not detected"),
            ("needs.resolve.outputs.auto_merge != 'true'", "PR review does not delegate host-branch PR merges to the host loop"),
            ("git rebase --onto FETCH_HEAD HEAD^ HEAD", "review fix push does not replay the fix onto the current remote head"),
            ("for attempt in 1 2 3", "review fix push is not retried after a non-fast-forward rejection"),
            ("Close superseded pull requests", "PR merge does not close superseded PRs"),
            ("steps.main_ci.outputs.ci_state == 'green'", "PR merge closes superseded PRs before post-merge CI is green"),
        ):
            if needle not in text:
                problems.append(f"{pr_wf}: {message} ({needle!r} missing)")
        # Regression guard: a push failure must not stop the review comment
        # from posting (failed-run artifacts kept the findings invisible).
        if not re.search(r"- name: Post review\n\s+if: always\(\)", text):
            problems.append(f"{pr_wf}: Post review is not guaranteed to run after earlier step failures")
        # Regression guard: a PR that merged/closed before the job starts (the
        # host-branch auto-merge race) must resolve to inactive and skip, not
        # exit 1 and leave a red check on the PR.
        m = re.search(r'if \[ "\$state" != "OPEN" \]; then(.*?)\n\s*fi\b', text, re.S)
        if not m or "active=false" not in m.group(1) or "exit 1" in m.group(1):
            problems.append(
                f"{pr_wf}: merged/closed PRs must resolve inactive instead of failing"
            )
    for gen in (
        ".github/workflows/opencode-feature.yml",
        ".github/workflows/opencode-harden.yml",
        ".github/workflows/opencode-docs.yml",
        ".github/workflows/opencode-slop.yml",
    ):
        gen_wf = pathlib.Path(gen)
        if not gen_wf.exists():
            continue
        text = gen_wf.read_text()
        if "command: autofix" not in text or "--no-attempt-cap" not in text:
            problems.append(f"{gen_wf}: scheduled generator is not autofix-guarded")
        # Regression guard: callers such as non-Python repositories own their
        # context file list. A hardcoded context (or a dropped input) makes the
        # run fail when a repo lacks pyproject.toml, so every generator must
        # accept `context` and forward it to the action.
        if not re.search(r"(?m)^ {6}context:\n {8}type:\s*string\b", text):
            problems.append(f"{gen_wf}: missing context workflow_call input")
        if gen.endswith("opencode-slop.yml"):
            # The slop workflow appends its deterministic scan digest to the
            # caller's context list; both must travel to the prompt.
            if "inputs.context" not in text or ".opencode-ci/slop.md" not in text:
                problems.append(
                    f"{gen_wf}: does not forward inputs.context and the scan digest to the action"
                )
        elif "context: ${{ inputs.context }}" not in text:
            problems.append(f"{gen_wf}: does not forward inputs.context to the action")

pr_sync = pathlib.Path(".github/workflows/opencode-pr-sync.yml")
if pr_sync.exists():
    text = pr_sync.read_text()
    for needle, message in (
        ("command: gate", "missing usage gate step"),
        ("command: autofix", "missing PR autofix guard step"),
        ("OPENCODE_AUTOFIX_ENABLED", "missing autofix kill switch"),
        ("OPENCODE_CI_PAUSED", "missing pause kill switch"),
        ("steps.gate.outputs.should_run == 'true'", "model path is not gated on gate"),
        ("steps.autofix.outputs.allowed != 'false'", "model path is not gated on autofix"),
        ("protected_conflicts", "does not reject conflicts in protected paths"),
        ("git merge --no-edit --no-ff", "does not merge the base into the PR branch"),
        ("git merge --abort", "does not abort an unfinished merge"),
        ("git push \"$repo_url\" \"HEAD:refs/heads/${HEAD_REF}\"", "push is not a fast-forward branch push"),
        ("git ls-remote", "push does not detect a remote-head advance"),
        ("git reset -q -- .opencode-ci/ledger.jsonl", "commit can include the restored usage ledger"),
        ("conflict markers remain", "does not verify conflict markers were removed"),
        ('git show "origin/${BASE}:opencode.json"', "does not restore trusted opencode config before model"),
        ("RESOLVED:", "does not read the resolver's RESOLVED line"),
        ("needs-human", "does not label unresolved conflicts"),
        ("opencode-ci:pr-sync", "does not post an auditable PR comment"),
        ("permission-contents: write", "App token mint is not explicitly scoped"),
    ):
        if needle not in text:
            problems.append(f"{pr_sync}: {message} ({needle!r} missing)")
    if re.search(r"git\s+push\s+(?:--force|-f)\b", text):
        problems.append(f"{pr_sync}: must not force-push the PR branch")
    # jq's `//` treats boolean false as empty, so `.mergeable // "null"` turns a
    # conflicting PR (mergeable=false) into "null" and skips it. Use tostring.
    if ".mergeable //" in text:
        problems.append(f"{pr_sync}: jq // treats boolean mergeable=false as empty; use tostring")
    if ":(exclude).opencode-ci/ledger.jsonl" in text:
        problems.append(f"{pr_sync}: pathspec exclusion of ignored .opencode-ci breaks git add; use git reset after git add -A")
    if not re.search(r"- name: Post conflict sync summary\n\s+if: (?:always\(\)|>-\n\s+always\(\))", text):
        problems.append(f"{pr_sync}: summary comment is not guaranteed to run after failures")


smartci_wf = pathlib.Path(".github/workflows/opencode-smartci.yml")
if smartci_wf.exists():
    text = smartci_wf.read_text()
    for needle, message in (
        ("command: smartci", "missing smartci plan/run action call"),
        ("extra-args: >-", "smartci action args are not passed through extra-args"),
        ("smartci_has_python", "missing detected-stack workflow outputs"),
        ("needs.plan.outputs.probe_count", "run job is not gated on the plan's probe count"),
    ):
        if needle not in text:
            problems.append(f"{smartci_wf}: {message} ({needle!r} missing)")
    if "oidc: true" in text or "install-opencode: true" in text:
        problems.append(f"{smartci_wf}: smartci must stay model-free (no oidc/install-opencode true)")
defaults_text = pathlib.Path(".github/workflows/opencode-defaults.yml").read_text()
for needle, message in (
    ("enable-smartci", "missing enable-smartci input"),
    ("run_smartci", "missing smartci routing output"),
    ("opencode-smartci.yml@", "missing smartci reusable workflow job"),
    ("enable-pr-sync", "missing enable-pr-sync input"),
    ("run_pr_sync", "missing pr-sync routing output"),
    ("opencode-pr-sync.yml@", "missing pr-sync reusable workflow job"),
    ("pr-sync-template", "missing pr-sync-template input"),
):
    if needle not in defaults_text:
        problems.append(f".github/workflows/opencode-defaults.yml: {message} ({needle!r} missing)")

pr_sync_job = re.search(r"^  pr-sync:\n((?:    .*\n|\n)*)", defaults_text, re.M)
if not pr_sync_job or "actions: write" not in pr_sync_job.group(1):
    problems.append(
        ".github/workflows/opencode-defaults.yml: pr-sync job must grant "
        "actions: write so the called workflow can dispatch pr-review"
    )

# PR conflict-sync regressions: the built-in template and janitor fallback
# must stay wired to the workflow.
conflict_template = pathlib.Path("internal/prompt/builtin/resolve-conflicts.md")
if not conflict_template.exists():
    problems.append("missing built-in resolve-conflicts prompt template")
elif "RESOLVED: yes" not in conflict_template.read_text():
    problems.append(f"{conflict_template}: missing RESOLVED: yes contract")

janitor_script = pathlib.Path("scripts/janitor.sh")
if janitor_script.exists():
    text = janitor_script.read_text()
    if "task=pr-sync" not in text:
        problems.append(f"{janitor_script}: does not dispatch pr-sync for conflicting automation PRs")
    if "opencode-ci:janitor-sync" not in text:
        problems.append(f"{janitor_script}: pr-sync dispatch is not audited with a marker comment")
janitor_wf = pathlib.Path(".github/workflows/opencode-janitor.yml")
if janitor_wf.exists() and "permission-actions: write" not in janitor_wf.read_text():
    problems.append(f"{janitor_wf}: App token needs permission-actions: write to dispatch pr-sync")

ALLOWED_SCHEDULED_WORKFLOWS = {
    ".github/workflows/opencode-scheduled.yml",
    ".github/workflows/opencode-failure-review.yml",
    ".github/workflows/opencode-health.yml",
    ".github/workflows/opencode-janitor.yml",
    ".github/workflows/opencode-canary.yml",
    ".github/workflows/security.yml",
}
ALLOWED_SCHEDULED_EXAMPLES = {
    "examples/repo-scheduled.yml",
    "examples/ci-failures.yml",
    "examples/failure-review.yml",
    "examples/nightly-docs.yml",
}

defaults_path = pathlib.Path(".github/workflows/opencode-defaults.yml")
if defaults_path.exists():
    defaults_text = defaults_path.read_text()
    # Regression guard: the defaults router must forward `context` to every
    # generator it calls; otherwise caller context is silently dropped.
    for gen in (
        "opencode-feature.yml",
        "opencode-harden.yml",
        "opencode-docs.yml",
        "opencode-slop.yml",
    ):
        marker = f"/.github/workflows/{gen}@"
        idx = defaults_text.find(marker)
        if idx < 0:
            continue
        tail = defaults_text[idx:]
        m = re.search(r"\n  [A-Za-z_][A-Za-z0-9_-]*:\s*\n", tail)
        block = tail[:m.start()] if m else tail
        if "context: ${{ inputs.context }}" not in block:
            problems.append(
                f"{defaults_path}: {gen} call does not forward inputs.context"
            )
    for forbidden in (
        "github.event.schedule",
        "inputs.daily-cron",
        "inputs.watch-cron",
        "inputs.sweep-cron",
        "inputs.enable-watch",
        "inputs.enable-sweep",
    ):
        if forbidden in defaults_text:
            problems.append(
                f"{defaults_path}: implicit schedule routing token {forbidden!r} reintroduced"
            )
    if re.search(r"github\.event_name\s*==\s*['\"]schedule['\"]", defaults_text):
        problems.append(f"{defaults_path}: behaviour derived from github.event_name == 'schedule'")
    if "unsupported task" not in defaults_text:
        problems.append(f"{defaults_path}: plan job does not validate unknown task values centrally")

defaults_example = pathlib.Path("examples/repo-defaults.yml")
if defaults_example.exists():
    text = defaults_example.read_text()
    m = re.search(r"(?m)^ {6}task:\n((?: {8}.*\n)+)", text)
    if not m:
        problems.append(f"{defaults_example}: missing workflow_dispatch task input block")
    else:
        block = m.group(1)
        if not re.search(r"(?m)^ {8}type:\s*string\s*$", block) or "options:" in block:
            problems.append(
                f"{defaults_example}: task input must be type: string with no fixed "
                "options list (the router validates task names centrally)"
            )

for path in sorted(pathlib.Path(".github/workflows").glob("*.yml")):
    text = path.read_text()
    rel = str(path)
    if re.search(r"(?m)^\s+schedule:\s*$", text):
        if rel not in ALLOWED_SCHEDULED_WORKFLOWS:
            problems.append(f"{rel}: on.schedule is not on the explicit-schedule allowlist")
    # Regression guard: actions/create-github-app-token resolves each
    # `repositories:` entry under its `owner:` input, so an owner/name scope
    # from repo-list.sh becomes owner/owner/name and 404s when minting.
    if "repositories: ${{" in text:
        for m in re.finditer(r"repo-list\.sh([^\"')\n]*)", text):
            if "--names" not in m.group(1):
                problems.append(
                    f"{rel}: repo-list.sh scope fed to create-github-app-token must pass --names"
                )
    # Regression guard: in GitHub expressions an unset `vars` value is null and
    # loose equality coerces it to 0, so `vars.X != 'false'` and
    # `!contains(fromJSON('["false","0"]'), vars.X)` are both false when unset.
    # Stringify with format() so the default-on autofix switch stays enabled.
    if "OPENCODE_AUTOFIX_ENABLED" in text:
        if (
            "OPENCODE_AUTOFIX_ENABLED != 'false'" in text
            or "!contains(fromJSON('[\"false\",\"0\"]'), vars.OPENCODE_AUTOFIX_ENABLED)" in text
        ):
            problems.append(
                f"{rel}: unset vars coerce to null/0 in loose equality; "
                "compare format('{0}', vars.OPENCODE_AUTOFIX_ENABLED) to 'false'/'0'"
            )
        elif "format('{0}', vars.OPENCODE_AUTOFIX_ENABLED)" not in text:
            problems.append(
                f"{rel}: autofix kill switch does not stringify vars.OPENCODE_AUTOFIX_ENABLED"
            )
for path in sorted(pathlib.Path("examples").glob("*.yml")):
    text = path.read_text()
    rel = str(path)
    if re.search(r"(?m)^\s+schedule:\s*$", text):
        if rel not in ALLOWED_SCHEDULED_EXAMPLES:
            problems.append(f"{rel}: example schedule is not on the explicit-schedule allowlist")

# Regression guard: a skipped step's output is null, and GitHub's loose
# equality makes `null == '0'` true. Post-run steps in production workflows
# and shipped examples must also require the gate (and autofix guard, where
# the workflow has one) to have allowed the run, including multi-line `if:`.
for path in (
    sorted(pathlib.Path(".github/workflows").glob("*.yml"))
    + sorted(pathlib.Path("examples").glob("*.yml"))
):
    text = path.read_text()
    rel = str(path)
    needs_autofix = "id: autofix" in text
    lines = text.splitlines()
    i = 0
    while i < len(lines):
        stripped = lines[i].lstrip()
        if not stripped.startswith("if:"):
            i += 1
            continue
        indent = len(lines[i]) - len(stripped)
        block = [lines[i]]
        j = i + 1
        while j < len(lines):
            nxt = lines[j]
            if not nxt.strip():
                break
            nindent = len(nxt) - len(nxt.lstrip())
            if nindent <= indent:
                break
            block.append(nxt)
            j += 1
        joined = "\n".join(block)
        if "outputs.exit_code == '0'" in joined:
            if "steps.gate.outputs.should_run == 'true'" not in joined:
                problems.append(
                    f"{rel}:{i+1}: exit_code check is not gated on gate allowed"
                )
            if needs_autofix and "steps.autofix.outputs.allowed != 'false'" not in joined:
                problems.append(
                    f"{rel}:{i+1}: exit_code check is not gated on autofix allowed"
                )
        i = j

if checked == 0:
    problems.append("no create-github-app-token calls found (script or paths changed)")
for p in problems:
    print(p, file=sys.stderr)
if problems:
    sys.exit(1)
print(f"workflow guard check: {checked} App token mint(s) scoped; external actions SHA-pinned")
PY
