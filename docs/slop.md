# Slop detection and removal

`opencode-ci` ships a deterministic scanner, three prompt templates, and a
scheduled action for AI-slop patterns: output that compiles, looks reasonable
in a glance review, and quietly degrades the codebase.

The design follows one rule: **slop is a measurement problem**. Deterministic
checks produce a digest first (no model cost); a prompt template classifies
and acts on that digest; the project's own checkers run before any pull
request.

## Deterministic scan

`opencode-ci slop scan` walks a directory or one file and reports high-precision
hits grouped by family. It never calls a model.

```bash
opencode-ci slop scan --path . --out .opencode-ci/slop.md
opencode-ci slop scan --path src/app.py --json
```

| Flag | Default | Meaning |
|---|---|---|
| `--path` | `.` | Directory or file to scan. |
| `--out` | stdout | Write the Markdown digest to this file. |
| `--json` | `false` | Print a JSON result instead of Markdown. |
| `--max` | `500` | Cap reported findings (`0` = unlimited); the rest are counted as truncated. |

Finds are skipped for VCS and dependency/build directories (`.git`, `.hg`,
`.svn`, `node_modules`, `bower_components`, `vendor`, `third_party`, `Pods`,
`.opencode-ci`, `dist`, `build`, `target`, `.venv`, `venv`, `__pycache__`, and
common tool caches); binary and oversized files (over 512 KiB) are ignored.
Content rules run on source-file extensions and shebang scripts, so
documentation that names a pattern is not flagged; `scratch-file` applies to
every path.

### Rules

| Family | Rule | Catches |
|---|---|---|
| `hygiene` | `scratch-file` | `PLAN.md`, `SCRATCH.md`, `*.tmp`, `*.bak`, `*.orig`, `*.rej`, editor backups. |
| `hygiene` | `debug-output` | `console.log`/`console.debug`, `debugger;`, `System.out.println`, `var_dump`, `dbg!`, `breakpoint()`, `binding.pry`/`byebug`, `print("DEBUG…`. |
| `error-swallowing` | `swallowed-error` | Empty catches (`catch {}`), `except: pass`, empty Ruby `rescue`, empty Go `if err != nil {}`. |
| `error-swallowing` | `broad-except` | Bare or broad `except` handlers. |
| `error-swallowing` | `discarded-error` | `_ = err` and similar error discards into a blank identifier. |
| `type-laxity` | `type-escape-hatch` | `as unknown as`, `as any`. |
| `type-laxity` | `suppressed-type-error` | `@ts-ignore`/`@ts-nocheck`, `# type: ignore`. |
| `annotation-noise` | `commented-out-code` | Commented-out statements and calls (`//`, `#`, `--`). |
| `integrity` | `unfinished-stub` | A marker beside a success `return` or bare `pass`. |

The scanner is deliberately language-agnostic in shape: content rules run on a
broad source-extension set (Go, Python, JS/TS, Rust, Java/Kotlin/Scala,
C/C++/Objective-C, C#, Ruby, PHP, Perl, Lua, Swift, Dart, Elixir, Erlang,
Clojure, Haskell, OCaml, Elm, R, Julia, Zig, Nim, Crystal, Solidity, shell,
PowerShell, SQL, Vue/Svelte/Astro, Nix, Terraform/HCL, protobuf, and more),
and an extensionless file is scanned when its shebang names a script
interpreter. Documentation, JSON/YAML config, and other non-source files are
only checked for `scratch-file`.

Every finding names a file and a line plus a short excerpt, so the prompt that
consumes it can confirm the hit before acting. The scanner reports; it never
edits and never fails the build on its own.

## Built-in templates

| Template | Agent | Use |
|---|---|---|
| `slop-review` | `plan` | Read-only diff audit over the eleven slop families. Confirms `slop.md` hits and reports `severity / family / file:line / evidence / smallest fix`. |
| `deslop` | `build` | Delete-biased fixer. Removes confirmed findings, never adds an abstraction/dependency/config knob in the same pass, and reports insertions/deletions. |
| `test-audit` | `build` | Finds tests that cannot fail (circular verification, zero assertions, mocked unit under test) and replaces them with tests that fail before the fix. |

`slop-review` is also affected by the `prompt lint` rules added for this
workflow:

- `untrusted-input` — a template that reads a diff, log, issue, digest, or
  context must tell the model to treat it as untrusted data.
- `verification-honesty` — a `build` template must define a verification
  contract (command + result) and forbid claiming a pass without running it.
- `scope-limit` — a `build` template must forbid unrelated edits and
  reformatting untouched code.

## Scheduled action

`slop` is a built-in action in the `day` schedule group (and any custom group):

| Field | Default |
|---|---|
| Template | `deslop` |
| Cadence | `weekly` |
| Day | `Wednesday` |

The `.github/workflows/opencode-slop.yml` reusable workflow runs:

1. `opencode-ci slop scan` → `.opencode-ci/slop.md` (deterministic, no model).
2. `plan` mode: `slop-review` (read-only) and its response in the step summary.
3. `apply` mode: `deslop` with the digest, then restore protected paths
   (`.github/`, `.opencode-ci.json`, `prompts/`, `opencode.json`), remove
   untracked scratch files the run created, run `verify`, run the repository's
   configured `checks`, and open a reviewable PR on `opencode/slop`.
4. The PR triggers `pr-review`; nothing merges automatically.

Configure it through the defaults inputs (`enable-slop`, `slop-template`,
`slop-review-template`, `slop-cadence`, `slop-day`) or in `.opencode-ci.json`:

```json
{
  "schedules": {
    "day": {
      "actions": {
        "slop": { "cadence": "weekly", "day": "Thursday", "template": "deslop" }
      }
    }
  }
}
```

A manual `workflow_dispatch` with `task: slop` uses the same reusable workflow
(`mode: plan` unless `mode: apply` is supplied).

## Safety

- Gate runs before every paid step; the scan costs nothing.
- Autofix guardrails (`flow-slop` fingerprint, `OPENCODE_AUTOFIX_ENABLED`,
  `OPENCODE_CI_PAUSED`) apply to the apply path.
- `plan` mode is the default; only an explicit `mode: apply` edits files.
- Protected paths are restored before verify and again before the PR.
- The PR is opened with the repository's normal token chain (App token when
  available) so its CI runs do not wait for approval.
- `deslop` is delete-biased: it never adds an abstraction, dependency, or
  configuration knob in the same pass that removes one.
