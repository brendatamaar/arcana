# 0011: verification first

Status: accepted. Date: 2026-12-15. Scope: documentation only. No code, test or `docs/PLAN.md` change comes
with this record. The owner approved the direction and the answers below on 2026-12-15.

## What changed

Arcana's pitch was "a safe place for agents to run untrusted code". From Draft 1.1 of the PRD it is:

> Run coding agents in a sandbox, under your rules, and only let verified changes out.

That gives three layers, in order of importance for new work:

1. **Sandbox** exists today (ADR 0001 to 0010).
2. **Guardrails**: one policy file with allowed hosts, protected paths, time and turn limits, required checks and
   approvals. It is read from the base commit.
3. **Verification**: a gate that checks a patch in a fresh sandbox and returns `pass`, `fail` or `needs-human`.
   This is the main selling point, and it works alone, locally and in CI, for a patch from any agent or human.

The PRD gains requirements for runs (FR-RN), policy (FR-PL) and the gate (FR-GT), a threat model for hostile
patches, and a new section 19 with fifteen invariants (INV-1 to INV-15). No existing requirement ID changed.

## Why

A sandbox answers "can the agent hurt the host". It does not answer "should I trust the patch". Teams still read
every diff, or merge because the agent says the tests pass. An agent can delete tests, edit CI files or stop early
with exit code 0. A gate that takes its rules from the base commit and demands evidence turns "the agent said so"
into a verdict a repo owner can act on. It also makes Arcana useful without adopting the whole stack: a CI job
with Docker and runsc is enough.

## Fixed decisions

- One repository, one Go binary, self-hosted only.
- The gate works without a running server and without Arcana running the agent.
- Docker with runsc is the supported runtime. Go and TypeScript repositories are supported first.
- Run states: `Preparing`, `Running`, `Verifying`, `Passed`, `Rejected`, `Halted`, and `AwaitingApproval` when a
  human decision is needed. `Rejected` is a `fail` verdict or a human rejection. `Halted` is any stop before a
  verdict exists. Publishing is tracked separately (`not requested`, `pending`, `published`, `failed`), so a failed
  push keeps its verdict and can be retried.
- Gate 1: policy, protected paths and a secret scan. Gate 2: build, typecheck, lint, original tests and new tests.
  Gate 3: property tests from the base commit only. Properties a patch adds count as new tests, and with none in
  the base Gate 3 is reported as `not configured`, never as passed.
- All existing features stay. New work on containerd, Firecracker, Helm, the dashboard, the SDKs, the warm pool and
  snapshots is frozen. Bug and security fixes continue, and regenerating generated code is not new work.
- Out of scope: a hosted service, non-coding agents, and Quint or Bend support for users' repositories.

## Releases

| Release | Content |
|---|---|
| v0.4 | The existing P4 features, released as they are. Firecracker and containerd are marked experimental. |
| v0.5 | The standalone gate and the policy parts it needs. `needs-human` is only reported. Also the sandbox fixes for INV-2, INV-3 and INV-4. |
| v0.6 | Agent runs, the adapter interface and Claude Code, approvals and publishing. |
| v0.7 | A Codex adapter. Other agents are later candidates, each after a terms review. |

## Decisions made while reviewing the direction

- **Publishing is not done on the host.** The patch is applied and the commit built in a sandbox that holds no
  credentials. A separate publisher only pushes that commit: no checkout, git hooks disabled, the commit checked
  against the verdict, a new branch only, never a force-push. The alternative, applying and pushing on the host,
  would run git on untrusted content and break AGENTS rule 4.
- **Verdicts use the worst result.** The verdict is the worst result across the required checks of the base
  commit, so adding a check cannot improve it. A policy with no required checks gives `needs-human` with reason
  `no_required_checks`, a base commit without a policy file gives `needs-human` with `no_policy`, and an invalid
  policy is `Halted` with a configuration error.
- **Fail unless the error is shown to be independent of the patch.** Once patch code has started, a resource limit
  hit (memory, disk, PIDs, time), a dead sandbox or an uncertain exec is a `fail`, and so is any unclear cause.
  `Halted` is only for errors shown to be independent of the patch. A host the policy denies is a `fail`, an
  unreachable allowed registry is `Halted`, and a recorded `fail` stays a `fail` even if a later error stops the
  run. Otherwise an agent could turn a failure into a "system error" and retry until it passes.
- **Attempts are kept, with optional history.** A `pass` after an earlier `fail` for the same base commit and patch
  hash becomes `needs-human` when attempt history is available. The v0.5 gate accepts an optional history file
  from the caller. An explicit empty history is valid, so a first run can start, and it is different from no
  history. Without history a `pass` is allowed and the verdict records `history: unavailable`. A policy option can
  require history. This is checked in preflight, before any patch code runs: required history that was not
  supplied is `Halted` (`history_required`), and unreadable or malformed history is `Halted` (`history_invalid`).
  The report says how to supply history, and the CLI exits non-zero.
- **Judge files and inputs are different.** The policy, original tests, test and build config, scripts and CI files
  are judge files: they come from the base commit, and a patch that adds, renames, deletes or edits one is at least
  `needs-human`. Lockfiles and dependency lists are inputs: they are installed from the patch in frozen mode from
  allowlisted registries only, the verdict is capped at `needs-human`, and the report lists the dependency changes.
  Judging a lockfile with its base version would make every legitimate new dependency fail to build.
- **Exit code 0 is not evidence, and tests are judged per test.** Original tests in files the patch did not touch
  must be shown to have run and passed, or the result is `fail`. Tests the patch edited, renamed or deleted give
  `needs-human`, with the base version run too where it compiles. A base version that no longer compiles must not
  hide untouched tests in the same package. If no original test passed on the base commit, the verdict is at most
  `needs-human` with reason `no_base_evidence`. The base suite runs once, failing tests are excluded and listed,
  there are no automatic retries, and a known-flaky list may live in the policy. Go results come from
  `go test -json` and TypeScript results from JUnit XML.
- **A deadline on creates.** A create (its `creating` row, an in-flight create or a pool fill) protects resources
  only until a create deadline of 2 minutes. The deadline covers the whole create, including waiting for the
  driver's create gate. It cancels the create and starts cleanup, and ownership ends only after the create has
  actually stopped, so the sweep never races a live create. The 5 minute limit of INV-4 starts when ownership ends.
  The deadline is generous because the Docker driver does not pull images (it only inspects the image) and the
  measured cold create maximum is about 1.2 seconds. If image pulls are ever added, they happen before the
  deadline starts. Each gate run has its own run ID and a liveness check, so cleanup never removes an active run.
- **Dependencies are installed in a separate step** with allowlisted registries, and checks then run with network
  `none`. Install scripts are untrusted code.
- **Approval is separate.** It needs its own permission, is not exposed through MCP or dashboard cookies, and the
  key that started a run cannot approve it.
- **Agents sit behind an adapter interface.** The gate is agent-neutral. Claude Code ships in v0.6 and Codex in
  v0.7, and the interface is designed against both. Each adapter declares its sign-in methods, hosts, headless
  command, enforceable limits and completion reporting. A run refuses to start when a policy rule cannot be
  enforced (INV-14).
- **Credentials.** An API key is the default for CI and unattended runs, and is kept outside the sandbox when
  possible. Subscription sign-in uses the provider's own flow, for that user only. Arcana runs the unmodified
  official CLI, does not restrict its sign-in methods, and never extracts, shares or pools credentials.

## Alternatives rejected

- **Keep the sandbox-only positioning.** It leaves the trust question to the user, and hosted sandbox products
  compete on speed and price, where a self-hosted project has no edge.
- **Verify inside the agent's sandbox.** The agent could tamper with the checks and the environment. A fresh
  sandbox with base-commit rules removes that.
- **Trust the agent's own test run, or accept exit code 0.** This is the failure the gate exists to prevent.
- **Take policy and tests from the patch.** The patch would judge itself.
- **A separate gate repository or binary.** It splits releases and the doctor and sandbox code the gate reuses. One
  binary keeps one install and one set of invariants.
- **A hosted gate.** It contradicts the self-hosted promise and moves private code to a third party.
- **Build an Arcana coding agent.** It adds a model loop to maintain and competes with the CLIs users already
  trust. Running their official CLIs unmodified keeps the terms question simple.
- **Inject an API key in the egress proxy.** The proxy cannot do it, because TLS interception is forbidden
  (ADR 0004).
- **Push from the host or from the agent sandbox.** Rejected above. Host-side git breaks the host and sandbox
  boundary, and an agent that holds push credentials can leak them.
- **One shared run state for sandboxes and runs.** The sandbox lifecycle is already persisted and shipped, so runs
  get their own state machine.

## Consequences and open questions

- `docs/PLAN.md` is not changed here. New phases for v0.5 onward must be added through the phase workflow after
  the PRD is accepted.
- The Quint and Bend specifications live in the new top-level directories `specs/quint/` and `specs/bend/`. Neither
  exists yet. The Decision log records the new directories, as AGENTS.md requires.
- Still open until v0.6: a local model gateway reached through `ANTHROPIC_BASE_URL` as a way to keep API keys
  outside the sandbox (Q4), and whether a subscription sign-in can persist between runs without Arcana storing it
  under the provider's terms (Q5). The PRD promises neither.
- The open questions Q6 to Q11 were settled on 2026-12-15 and are recorded in PRD §17: lockfiles as inputs (Q6),
  the base suite run once with an optional known-flaky list (Q7), an optional history file (Q8), the policy file
  name and test report formats (Q9), the `specs/` directories (Q10), and the verdicts for zero checks, no policy
  and an invalid policy (Q11).
- Current code differs from the rules in INV-2, INV-3 and INV-4, and INV-1 and INV-6 are not proven. The PRD
  records each difference, and the fixes are bug fixes, not new frozen-area work. INV-4 also needs a create
  deadline and a gate run ID with a liveness check.
