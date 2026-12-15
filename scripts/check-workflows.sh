#!/usr/bin/env bash
# Static drift guard for workflow credentials: every App token mint must
# request explicit permissions and explicit repositories instead of silently
# inheriting the installation's entire permission set.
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

if checked == 0:
    problems.append("no create-github-app-token calls found (script or paths changed)")
for p in problems:
    print(p, file=sys.stderr)
if problems:
    sys.exit(1)
print(f"workflow guard check: {checked} App token mint(s) scoped; external actions SHA-pinned")
PY
