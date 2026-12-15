# Credential requirements

This page is the authoritative list of what the OpenCode credential must be
able to do, how to store it, and what not to grant it.

## What the credential is used for

| Command | Needs | Does not need |
|---|---|---|
| `usage` | `GET https://opencode.ai/zen/go/v1/usage` with `Authorization: Bearer` | model inference, write access |
| `gate` | the same usage read | model inference, write access |
| `run` | usage read + inference for the selected `opencode-go/*` models | billing/admin access |

The usage endpoint returns only percentages and reset times. It is read-only.

## OpenCode-side requirements

1. **An active OpenCode Go, Go Plus, or Go Teams subscription** on the
   credential's workspace. Without it the usage endpoint can return `403`
   (`OpenCode Go subscription required`) and inference is unavailable.
2. **Usage endpoint access.** A valid key returns `200`; an invalid key returns
   `401`. The key must be covered by the subscription:
   - **Go / Go Plus:** the subscriber's personal key or a workspace/service
     account key.
   - **Go Teams:** any member's personal key. Service accounts are **not**
     covered by Go Teams.
3. **Inference access only for `run`.** The key must be entitled to the model
   ids in `chains`/`run.model`. Check the live catalog before pinning:
   `curl https://opencode.ai/zen/go/v1/models`.
4. **No GitHub permissions.** The OpenCode key is not a GitHub token. Do not
   grant it repository, workflow, or organization scopes. If you gave the
   GitHub token broader scopes by mistake, reduce them.

### The workspace is the billing boundary

Usage is tracked **per OpenCode workspace**, not per key. Creating another key
in the same workspace does **not** give the repository a separate budget; it
draws from the same rolling/weekly/monthly allowance as your system key.

If the repository must have its own independent budget, you need one of:

- a separate workspace with its own Go subscription, or
- a separate Go Teams member (each member has their own allowance).

Point the repo credential at that workspace (OIDC credential or key). A new key
in the existing workspace is not enough.

## Two supported credential forms

### 1. OIDC credential (recommended, repo-wide)

The Console credential is scoped to a GitHub environment and exchanged for a
one-hour access token. No long-lived secret is stored.

Requirements:

- GitHub job permissions: `id-token: write` and `contents: read`.
- The job declares the credential's environment:
  `environment: production`.
- The environment's deployment branch policy allows the refs that may use it.
  A `pull_request` run deploys from `refs/pull/<n>/merge`, which a branch-name
  policy cannot express: GitHub rejects the deployment before the job starts.
  There are two workable shapes:
  - **Second credential (preferred).** Link a Console credential to a
    `pr-review` environment with no protection rules. The production
    environment keeps its `main`/tag policy, and the PR path has its own
    credential and budget. This is the shape used by `opencode-ci`: production
    callers set `pr-environment: "pr-review"` for PR-event jobs, while the
    `production` environment stays limited to `main`/release tags.
  - **No protection rules on the one environment** only when a repository has a
    single Console credential and accepts that tradeoff; fork PRs still cannot
    get an OIDC token, and review jobs select authors the same way.
- `oidc: true` (the reusable workflow default) and, if the credential id is not
  the built-in one, `oidc-client-id`.

The `client_id` (`sk_...`) is an **OAuth client identifier**, not a secret.
It identifies a Console credential; it is safe to commit, but it is specific to
that credential. Other users must pass their own `oidc-client-id`. The
exchanged access token is a secret and is masked.

Tokens last one hour. Keep `timeout` below 60m or use a stored key for longer
jobs.

### 2. Stored API key

Use only when OIDC is not possible (for example a repo that cannot link a
Console credential) or for PR jobs that cannot use the protected environment.

Requirements:

- Store it as an encrypted GitHub secret named `OPENCODE_API_KEY`:
  - repository scope: every ref (except fork PRs) can read it;
  - environment scope: only jobs with the matching `environment:`.
- Pass `oidc: false` and
  `opencode-api-key: ${{ secrets.OPENCODE_API_KEY }}`.
- For PR jobs, use a **separate low-budget key**, not the production
  credential.

## Local CLI

The CLI resolves credentials in this order:

1. `--key`
2. `--key-file`
3. the first non-empty variable in `keyEnv` (default `OPENCODE_API_KEY`,
   `OPENCODE_GO_API_KEY`, `OPENCODE_ZEN_API_KEY`)
4. `$XDG_DATA_HOME/opencode/auth.json` (`opencode-go`, then `opencode-zen`)

In CI the action sets `OPENCODE_API_KEY` for the run step, so the runner's
`auth.json` is never consulted. Locally, the CLI can use your existing
`auth.json`; set `OPENCODE_API_KEY` to force a different credential.

`run` writes the resolved key to an ephemeral `auth.json` under
`$XDG_DATA_HOME` (mode `0600`) and the action deletes that directory when the
step exits. It is never uploaded.

## Verify

From a shell:

```bash
OPENCODE_API_KEY=... opencode-ci usage
```

From GitHub Actions, the spend-free self-test:

```bash
gh workflow run opencode-selftest.yml --repo OWNER/REPO \
  -f command=gate -f auth=oidc -f confirm-spend=true
```

A successful run prints `decision`, `rolling`, `weekly`, and `monthly`.

## Permission checklist

- [ ] Active Go/Go Plus/Go Teams subscription on the credential's workspace.
- [ ] Key can read `/zen/go/v1/usage` (`200`, not `401`/`403`).
- [ ] Key is entitled to every model in `chains` if `run` is used.
- [ ] Credential belongs to a workspace whose budget is the one you intend to
      spend (a new key in the same workspace does not isolate it).
- [ ] OIDC: `id-token: write`, matching `environment:`, and a deployment
      policy that covers the refs that run it (`main`/`v*`; PR refs need a
      separate credential or no policy at all — see above).
- [ ] Stored key: encrypted secret, `oidc: false`, separate key for PRs.
- [ ] No GitHub scopes on the OpenCode key.
- [ ] Action pinned; `opencode-version` is pinned by default (`2.5.1`).

## Failure meanings

| Response | Meaning |
|---|---|
| `401` | Invalid/revoked key, or the wrong key is being read. |
| `403` + `OpenCode Go subscription required` | The key's workspace has no active Go subscription. |
| `invalid_grant` from `/console/auth/oauth/token` | OIDC environment/client-id mismatch, or the GitHub identity is not linked to the Console credential. |
| `usage: no API key found` | No OIDC token and no stored key; or the secret is environment-scoped and the job lacks `environment:`. |
| Usage percentages match your system key | Expected if both are in the same workspace. Use a separate workspace/Go Teams member for an independent budget. |
