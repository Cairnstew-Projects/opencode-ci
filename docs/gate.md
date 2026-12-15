# The gate

The gate is the part that saves money. It runs before any paid work and turns
the OpenCode Go usage windows into a single decision.

## Inputs

- The usage snapshot from `https://opencode.ai/zen/go/v1/usage` (or
  `--usage-file` / `--offline`).
- The `gate` section of `.opencode-ci.json`.
- Optionally, the run ledger for the current UTC day.

The snapshot has three windows, each with `percent`, `status` and `resetsAt`:

| Window | Period | Shape |
|---|---|---|
| `rolling` | trailing 5 hours, sliding | no fixed anchor |
| `weekly` | 7 days, resets Monday 00:00 UTC | use-it-or-lose-it |
| `monthly` | fixed 30 days | the one worth pacing |

The API exposes **percentages only** — no dollar amounts. Every threshold here
is therefore percent-based by construction.

## Decision procedure

```
for each window:
    if percent >= hard:  BLOCK
    elif percent >= soft: WARN

if pace enabled and elapsed >= floor:
    cap = min(100, elapsed + buffer)
    if percent > cap:      BLOCK
    elif percent >= cap-1: WARN

if daily enabled:
    spent = sum(ledger deltas for today, UTC)
    if spent >= hard: BLOCK
    elif spent >= soft: WARN

BLOCK wins over WARN; WARN wins over ALLOW.
```

If the snapshot is missing or invalid, the decision is governed by
`onUsageError` (`block` by default). A blocked gate sets `should_run=false`.

## Exit codes

`gate` exits with:

| Code | Condition |
|---:|---|
| `0` | allow, or warn without `--fail-on-warn` |
| `10` | warn and `--fail-on-warn` (or `--exit-on warn`) |
| `20` | block |
| `30` | usage unavailable and `onUsageError: block` |

`--exit-on never` always exits `0`; the workflow then branches on the
`should_run` output. This is the recommended pattern for required CI checks:
the check reports the budget without failing the PR.

## Tuning

Start conservative and watch the summaries for a week:

| Situation | Adjustment |
|---|---|
| Jobs block too early in the month | Raise `pace.buffer` (e.g. 10 → 15) or lower `pace.floor`. |
| A big monthly run is legitimate | Raise `monthly.hard` or disable `runDelta`. |
| Weekly exhaustion happens before reset | Lower `weekly.soft` so you see it coming, not lower `hard`. |
| Rolling 5h limit interrupts long jobs | Lower `rolling.soft`/`hard`; split the job. |
| Multiple workflows share one account | Keep all their caps identical. The API is account-wide. |
| You want a strict per-day allowance | Set `pace.buffer` to that allowance in percentage points (e.g. `2`). The pace cap then permits at most 2pp of lead over the pro-rata monthly budget at any time — a stateless daily limit. |

## Concurrency and races

All workflows on the same OpenCode account share the same windows. The gate is
a point-in-time check: two jobs that start at 49% can both run and cross 100%.
Mitigations:

- Keep a **reserve** by setting `monthly.hard` below 100 (95 is the default).
- Use a workflow-level `concurrency` group for jobs that consume a lot.
- Use `runDelta` to catch a single runaway job after the fact.
- The daily ledger helps only if it is persisted and the jobs are serialised.

## Known limits

- The endpoint is undocumented and can change without notice. The CLI validates
  the shape and blocks on unusable data rather than guessing.
- `status` is informational; thresholds are yours.
- At monthly/weekly 100%, the provider may reject even free models. Treat
  `hard: 95` as the real ceiling, not a formality.
- The ledger stores monthly percentage-point deltas, not tokens or dollars.
  Percentages are the only unit the API guarantees.
- `--offline` reads a cached snapshot. A stale cache can under-report usage, so
  prefer the live API for a blocking gate.

## GitHub outputs

`gate` writes these to `GITHUB_OUTPUT`:

| Output | Example |
|---|---|
| `decision` | `block` |
| `should_run` | `false` |
| `reason` | `monthly usage 96.0% >= hard cap 95.0%` |
| `usage_ok` | `true` |
| `rolling_percent`, `weekly_percent`, `monthly_percent` | `12.00`, `34.50`, `96.00` |
| `monthly_pace_cap`, `monthly_pace_elapsed` | `63.33`, `53.33` |
| `daily_spent`, `daily_cap` | only when the ledger is enabled |
| `checked_at` | RFC3339 timestamp |

## Recipes

**Skip paid work but keep the check required:**

```yaml
- uses: Cairnstew-Projects/opencode-ci@main
  id: gate
  with: { command: gate, exit-on: never, opencode-api-key: ... }
- if: steps.gate.outputs.should_run == 'true'
  uses: Cairnstew-Projects/opencode-ci@main
  with: { command: run, prompt: "...", opencode-api-key: ... }
```

**Fail the job on a hard cap:**

```yaml
- uses: Cairnstew-Projects/opencode-ci@main
  with: { command: gate, exit-on: block, opencode-api-key: ... }
```

**Warn on soft thresholds:**

```yaml
- uses: Cairnstew-Projects/opencode-ci@main
  with: { command: gate, exit-on: warn, opencode-api-key: ... }
```
