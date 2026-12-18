# Arcana Formal Audit Report (Quint + Bend + Go Conformance)

- **Audited commit:** `148019fd76f4fa108a60fc4937e5f279255f22c2` (`main`)
- **Audit branch:** `audit/quint-bend` (specs, Go audit/conformance tests, and this report only; **zero** production code, existing tests, `go.mod`, or other docs modified)
- **Date:** 2026-12-15
- **Scope:** Sandbox lifecycle (`INV-1`), admission vs. destroy (`INV-2`), reaper & expiry deadlines (`INV-3`), resource ownership & create deadline (`INV-4`), exec supervision & helper status (`INV-5`), key ownership across all 32 API routes (`INV-6`), egress policy (`INV-7`), path containment (`FR-FS-3`). Runtime: Docker + `runsc`. Snapshots: admission (`INV-2`) and ownership (`INV-6`) only.
- **Out of scope / NOT AUDITED:** `INV-8` through `INV-15` (not built), verification-gate parts of `INV-4` and `INV-7` (not built), `containerd`, Firecracker, Helm, dashboard UI, SDKs.

---

## 1. Summary Table

Honest result labels used below:
- **holds within bounds**: bounded Apalache (`quint verify`) or high-sample `quint run` found no violation AND a same-bound witness reached the risky state/deadline.
- **holds by construction**: the model's action guard directly implies the property (does not independently test concurrency interleavings).
- **assumed by the clock rule, not verified**: blocking `tick` while due work is pending makes the property hold even when the recovery/cancel action is removed; real evidence comes from the Go clock/fault tests.
- **proven for the reference**: proven generally for the Bend reference (`bend specs/bend/PROOF.bend --verdict` -> `ALL PROOFS CHECK`), connected to Go via conformance tests. Never claimed as a proof of the Go code itself.
- **composition only**: Bend law only combines precomputed booleans; real Go behavior is tested by raw-input Go property tests and fuzzing.
- **violated**: counterexample found AND deterministically reproduced against real Go code (failing test behind `//go:build audit`).
- **not verified** / **not audited**: explicitly outside verified bounds or not built.

| Property | Invariant | Tool | Go Code Covered | Bounds / Coverage | Result |
| :--- | :--- | :--- | :--- | :--- | :--- |
| Lifecycle state machine (`Step`: allowed edges, terminal absorption, `PersistTransition`) | INV-1 | Bend + Go conformance | `internal/orchestrator/core.go` | 4 general Bend laws; 36/36 `Phase x Event` + invalid Go phases | **proven for the reference** (Go conforms 36/36) |
| Lifecycle + startup reconciliation + crash during reconcile (`Q1`) | INV-1, INV-4 | Quint | `internal/orchestrator/lifecycle.go`, `maintenance.go` | `quint verify` 2 sandboxes, 10 steps (`-Xmx1536m`) (ITF replay is partial only; not claimed as evidence for INV-1) | **holds within bounds** |
| Startup `reconcileDecision` (`keep` iff `running && present && !interrupted`) | INV-1, INV-4 | Bend + Go conformance | `internal/orchestrator/maintenance_core.go` | 5 general Bend laws; 24/24 exhaustive triples | **proven for the reference** (Go conforms 24/24) |
| No admission after destroy requested (`Q2` current: watchdog race **V1**) | INV-2 | Quint + Go `audit` test + ITF replay | `internal/orchestrator/maintenance.go:18-27` | Counterexample step 6; `TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy` | **violated** (**V1**, Low) |
| No admission after destroy requested (`Q2` fixed model) | INV-2 | Quint | Proposed atomic `state = 'running'` check | 1 sandbox, 3 op types | **holds by construction** |
| No uncertain/interrupted work reports success (`Q2` fixed model) | INV-2 | Quint | `internal/orchestrator/exec.go` | 1 sandbox, 3 op types | **holds by construction** |
| Expiry precedence (`expiryReason`: TTL > idle > none, running only) | INV-3 | Bend + Go conformance + Go clock test | `internal/orchestrator/maintenance_core.go` | 5 general Bend laws; 48 Bend vectors + injectable-clock boundary test | **proven for the reference** (Go conforms 48/48) |
| Destroy recorded <= 5s & runtime gone <= 60s under hung Docker (`Q3` current: **V2**) | INV-3 | Quint + Go `audit` test | `internal/orchestrator/maintenance.go:125-140` | Counterexample step 19; `TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes` (3 hung + 1 responsive, health check) | **violated** (**V2**, High) |
| Per-sandbox concurrent destroy with no shared FIFO queue (`Q3` fixed + `q3_runtime_deadline_small`) | INV-3 | Quint (`quint run`) | Proposed per-sandbox destroy bounded by `limits.max_sandboxes` | 5 sandboxes (4 hung + 1 slow responsive), `MAX_CLOCK=30`, 2000+ samples, `witness_health_recovers` (75.3%) & `witness_4hung_1slow_ok` (100%) | **holds within bounds** (simulation; bounded Apalache `not verified` for 5 sandboxes) |
| No false idle destroy on concurrent activity or running user work (`Q3` current: **V3**) | INV-3 | Quint + Go `audit` tests | `internal/orchestrator/maintenance.go:126-135` | Counterexample; `TestAudit_V3a_*` (single-sandbox `clock.onNow` race) & `TestAudit_V3b_*` | **violated** (**V3**, Medium) |
| No false idle destroy (`Q3` fixed model) | INV-3 | Quint | Proposed atomic idle + active-user-work SQL check | 3 sandboxes | **holds by construction** |
| No unowned resource past 5m (`Q4` current: **V4**) | INV-4 | Quint + Go `audit` tests + Docker fake Engine | `internal/orchestrator/lifecycle.go`, `internal/runtime/docker/reconcile.go` | Counterexample; `TestAudit_V4a_*` & `TestAudit_V4_Docker_*` | **violated** (**V4**, High) |
| Create finishes or cancels within 2m (`Q4` current: **V4b**) | INV-4 | Quint + Go `audit` test | `internal/orchestrator/lifecycle.go:175` | `TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline` (0 deadline timers scheduled) | **violated** (**V4**, High) |
| Running sweep & 2m create deadline (`Q4` fixed & `q4_create_deadline_small`) | INV-4 | Quint | Proposed running sweep + 2m create deadline | Clock blocked while work due | **assumed by the clock rule, not verified** (Go tests provide evidence) |
| Startup `Reconcile` & `PruneOrphans` (volumes, networks, proxy containers) | INV-4 | Go fault tests + Docker fake Engine | `internal/orchestrator/maintenance.go`, `internal/runtime/docker/reconcile.go` | `TestAudit_Fault_StartupReconcile*`, `TestAudit_Docker_PruneOrphans*`, `TestAudit_Docker_DestroyReplyLost*` | **holds within bounds** (Go unit/fault tests pass) |
| Exec supervision state machine (`execStep`: persist iff completed, fail-closed) | INV-5 | Bend + Go conformance | `internal/orchestrator/exec_core.go` | 6 general Bend laws; 48/48 exhaustive `State x Input` (35 at the audit; `neverStarted` came with the outage fix) | **proven for the reference** (Go conforms 48/48) |
| Disk checks without a result (`checkStep`, added with the outage fix; time limits 10, 30 and 60 seconds) | INV-5 | Bend + Go conformance | `internal/orchestrator/maintenance_core.go` | 11 general Bend laws, among them `check_failures_end_within_five`; 84/84 exhaustive | **proven for the reference** (Go conforms 84/84) |
| Helper status parsing (`parseStatus`) | INV-5 | Go property test + fuzzing (Bend: composition only) | `internal/orchestrator/exec.go:381-399` | All exit codes 0..255 + 12 adversarial JSON cases + 23,423 fuzz execs (0 failures) | **holds within bounds** (Bend law is **composition only**) |
| Key ownership across all 32 OpenAPI routes, cursors, bodies, SSE, WebSocket | INV-6 | Bend + Go conformance + Go route matrix | `internal/api/`, `internal/orchestrator/`, `internal/events/bus.go` | 5 general Bend laws; 32/32 OpenAPI routes checked with 2 non-admin keys + admin (auto-fails on uncovered route) | **proven for the reference** + **holds within bounds** (32/32 routes pass) |
| IANA IPv4/IPv6 special-purpose address rejection (`netpolicy.Public`: **V5**) | INV-7 | Bend + Go conformance + Go `audit` test | `internal/netpolicy/policy.go:34-45` | 15 general Bend laws from live IANA CSVs (2026-12-15); 62 boundary vectors | **violated** (**V5**, Low — `3fff::/20` accepted; all other 60 vectors conform) |
| Hostname canonicalization (`netpolicy.Host`) & `Proxy.target` allowlist/port/DNS checks | INV-7 | Go property tests + fuzzing (Bend: composition only) | `internal/netpolicy/policy.go`, `proxy.go` | 14,364 fuzz execs on `Host` + full `Proxy.target` port/host/mixed-DNS/rebinding tests | **holds within bounds** (Bend laws are **composition only**) |
| Real Docker + `runsc` egress isolation (`ESC-15`..`ESC-19`, allowlist, snapshot fork) | INV-7 | Go integration & escape tests | Real Docker + `runsc` (`release-20261026.0`) | `ARCANA_REQUIRE_RUNSC=1 GOFLAGS=-p=1 make test-integration test-escape` | **holds within bounds** (100% pass on `runsc`) |
| Workspace path containment (`pathutil.Clean`) | FR-FS-3 | Go property test + fuzzing (Bend: composition only) | `internal/pathutil/path.go` | 4096/4097 bytes, 0/16/17 roots, `/workspace2`, NUL + 141,090 fuzz execs (0 failures) | **holds within bounds** (Bend law is **composition only**) |
| Verification gate, snapshots beyond admission/ownership, `INV-8`..`INV-15` | INV-4 (gate), INV-7 (gate), INV-8..15 | — | Not built | — | **not audited** |

---

## 2. Confirmed Bugs (Reproduced in Go behind `//go:build audit`)

### Fix Status

| Finding | Invariant | Severity | Status | PR |
| :--- | :--- | :--- | :--- | :--- |
| V1 | INV-2 | Low | Fixed | PR #4 |
| V2 | INV-3 | High | Fixed | PR #6 |
| V3 | INV-3 | Medium | Fixed | PR #5 |
| V4 | INV-4 | High | Fixed for Docker | PR #12 (startup), PR #13 (owners, create deadline), and the running sweep |
| V5 | INV-7 | Low | Fixed | PR #3 |

All five violations below were confirmed against the audited commit with deterministic, zero-sleep failing tests under `-tags=audit`. When a finding is fixed its tests lose the tag and run in `make check`.

### V1 — Watchdog Admitted After Destroy Requested (INV-2)
- **Severity:** Low (read-only `du -sb /workspace` scan; does not mutate user files or leak across keys, though it violates INV-2 strictly and can trigger a secondary destroy path on status failure)
- **Location:** `internal/orchestrator/maintenance.go:18-27` (`execActivity` when `maintenance == true`)
- **Short trace:**
  1. `Watch` calls `execActivity(ctx, admin, id, true)` -> reads `row.State == "running"` via `s.Get`.
  2. Concurrent `Destroy` commits `state = 'destroying'` in SQLite and enters `driver.Destroy`.
  3. `Watch` proceeds past `execActivity`, inserts an `execs` row via `CreateExec`, and invokes `driver.Exec` after destroy was committed.
- **Failing Go test:** `TestAudit_V1_INV2_WatchdogAdmittedAfterDestroy` in [audit_violations_test.go](../internal/orchestrator/audit_violations_test.go)
- **Smallest design change:** Replace the non-atomic `s.Get` + `CreateExec` sequence with an atomic SQLite write (e.g., `INSERT INTO execs ... SELECT ... FROM sandboxes WHERE id = ? AND state = 'running' AND expires_at > ?`, returning `ErrNotRunning` if 0 rows inserted) so maintenance execs cannot be admitted once `state` leaves `'running'`.

### V2 — Sequential Reaper Starvation & Missing Health/Timeout Handling (INV-3)
- **Severity:** High (confirmed PRD "not met": a single hung container blocks expiry of all other sandboxes indefinitely)
- **Location:** `internal/orchestrator/maintenance.go:125-140` (`Service.Reap` via `eachActive`)
- **Short trace:**
  1. Two sandboxes `s1` (hung `driver.Destroy`) and `s2` (healthy) expire at `t = 60s`.
  2. `Reap` iterates sequentially via `eachActive`, commits `s1` to `destroying`, and blocks indefinitely inside `s.Destroy(ctx, ..., s1.ID, "ttl")` using the server context with no per-call timeout.
  3. `s2` never even transitions to `destroying` (violates 5s record deadline) and its container stays alive past 60s (violates 60s runtime deadline). Server health never degrades.
- **Failing Go test:** `TestAudit_V2_INV3_HungDestroyStarvesOtherExpiredSandboxes` in [audit_v2_inv3_test.go](../internal/orchestrator/audit_v2_inv3_test.go)
- **Fix:** `internal/orchestrator/destroy.go` follows the design below: one 20 second attempt per sandbox, shared by every caller and retried by the next reaper pass, with at most `limits.max_sandboxes` in flight and no queue. A call that ignores cancellation keeps its slot. Pool evictions use the same path, and an evicted member no longer returns to the pool when its destroy fails. Health is the `arcana_healthy` metric and a log line, because the Helm liveness probe uses `/v1/health`. The V2 replay test now asserts that the counterexample no longer happens. INV-3 is met, since a Docker that stops answering was tested too (`TestServer_DockerStopsAnswering`).
- **Smallest design change:**
  - Do **not** use a fixed worker pool with a shared FIFO queue (Quint `q3_runtime_deadline_small.qnt` proved that `4` hung + `1` responsive sandbox with `W=1, T=4` or `14` hung + `1` with `W=2, T=2` still violates the 60s runtime deadline!).
  - Instead, allow **at most one destroy in flight per sandbox**, with total concurrent destroys bounded naturally by `limits.max_sandboxes` and **no shared FIFO queue**.
  - First pass commits `state = 'destroying'` in SQLite for all due sandboxes (meeting the 5s record deadline even if Docker is hung).
  - Bound each `driver.Destroy` call with a per-call timeout, retry on subsequent ticks, mark the server unhealthy while retries are failing, and recover health once the last retry succeeds.

### V3 — False Idle Destroy on Concurrent Activity or Running User Command (INV-3, NEW — Not in PRD)
- **Severity:** Medium (destroys active user sandboxes mid-command or right after keepalive/activity)
- **Location:** `internal/orchestrator/maintenance.go:126-135` (`Reap` -> `Destroy` -> `UpdateSandboxState WHERE id = ? AND state = 'running'`)
- **Short trace:**
  - **V3a (activity race):** `Reap` reads `last_activity_at` from `ListActiveSandboxes` -> sees idle -> concurrent `Activity`/`Keepalive` updates `last_activity_at` -> `Reap` calls `Destroy(..., "idle")` which only checks `WHERE state = 'running'` and destroys the active sandbox.
  - **V3b (running user work):** A user command runs longer than `idle_timeout_seconds` (`30s`). `Reap` checks only `last_activity_at` (set at command start), ignores the unfinished user exec, and destroys the sandbox with `state="expired", end_reason="idle"` while the command is still running.
- **Failing Go tests:** `TestAudit_V3a_INV3_FalseIdleDestroyOnConcurrentActivity` and `TestAudit_V3b_INV3_IdleDestroyDuringRunningUserExec` in [audit_v3_inv3_test.go](../internal/orchestrator/audit_v3_inv3_test.go)
- **Fix:** migration `00007_exec_kind` adds `execs.kind` (`user`, `file`, `watchdog`) and `ExpireIdleSandbox` decides and records idle expiry in one statement. Fixing it exposed one more gap: a finished exec closed its row before recording its activity, leaving a moment with neither. `finishExec` now records activity first. The cross-review found a second one: the idle clock ran during the create and while a restore hashed its archive. It now starts at `running`, and a snapshot sandbox whose transfer has not started counts as busy. If the server stops at that point, startup reconciliation removes the half-restored sandbox as `lost`. The tests are in [audit_v3_inv3_test.go](../internal/orchestrator/audit_v3_inv3_test.go) and run in `make check`.
- **Smallest design change (as proposed by the audit):** Make the idle-expiry state transition atomic in SQLite: only transition `running -> destroying` for reason `"idle"` when `last_activity_at + idle_timeout_seconds <= now` **AND** no unfinished user command or file transfer is active. **Important:** Do **not** filter by `execs.internal = 0` alone, because both file transfers (which count as user activity) and workspace watchdog scans (which must not) currently set `internal = 1`. Track user work vs. watchdog scans explicitly (e.g., an `exec_kind` column or explicit `counts_as_activity` flag).

### V4 — Unowned Resource Leaks & Missing 2-Minute Create Deadline (INV-4)
- **Severity:** High (confirmed PRD "not met": leaked containers/volumes/networks/proxies persist until server restart; hung creates have no deadline)
- **Location:** `internal/orchestrator/lifecycle.go:122-190` (`Service.create`) and `internal/runtime/docker/reconcile.go` (`PruneOrphans` called only at startup)
- **Short trace:**
  - **V4a (reply-lost create):** `driver.Create` creates a container in Docker, then loses the reply / returns error. `Service.create` marks the DB row `failed`. Because `PruneOrphans` only runs at startup, the container stays leaked past 5 minutes (indefinitely until restart).
  - **V4b (no 2m create deadline):** `Service.create` passes the caller's `ctx` directly to `s.driver.Create(ctx, plan.spec)` with no 2-minute deadline timer; a hung Docker call holds the `createGate` and `creating` row past 2 minutes.
  - **V4 Docker (partial create cleanup failure):** `ContainerStart` fails and the best-effort `VolumeRemove` transiently fails; the managed volume stays leaked in Docker Engine with no running sweep to reclaim it.
- **Failing Go tests:**
  - `TestAudit_V4a_INV4_ReplyLostCreateLeaksPast5Minutes` and `TestAudit_V4b_INV4_NoTwoMinuteCreateDeadline` in [audit_violations_test.go](../internal/orchestrator/audit_violations_test.go)
  - `TestAudit_V4_Docker_PartialCreateCleanupFailureLeaksVolume` in [sweep_docker_test.go](../internal/runtime/docker/sweep_docker_test.go)
- **Fix:** Every sandbox ID has an owner in memory from before its first resource until a database row or a destroy takes over (`claims.go`). A create ends after two minutes (`deadline.go`). A sweep runs every minute and at startup (`sweep.go`): it lists the resources, then reads the owners (memory first, then the database), and asks again immediately before each delete. An error, an unclear owner or unexpected labels mean that nothing is deleted. The sweep does not call `PruneOrphans` as proposed below, because that restarted the proxy of every running sandbox; for Docker the method is gone. containerd and Firecracker have no running sweep yet.
- **Smallest design change (as proposed by the audit):**
  1. Wrap `driver.Create` in `Service.create` with a 2-minute deadline (`min(ctx deadline, now + 2m)`).
  2. Add a periodic background orphan sweep (e.g., every 60s) calling `PruneOrphans` with a safe ownership snapshot (see Future-Sweep Requirement below), deleting only resources whose `sandbox_id` is absent from DB, pool, active creates, and active pool handovers, and marking health degraded if sweep deletions fail repeatedly.

### V5 — `netpolicy.Public` Accepts RFC 9637 IPv6 Documentation Prefix `3fff::/20` (INV-7)
- **Severity:** Low (documentation-only prefix, not routable on the public internet and not a local host/metadata address, though IANA marks `Globally Reachable: False`)
- **Location:** `internal/netpolicy/policy.go:34-45` (`Public`)
- **Short trace:** `netpolicy.Public(netip.MustParseAddr("3fff::1"))` returns `true`, whereas the live IANA IPv6 Special-Purpose Address Registry (read 2026-12-15) lists `3fff::/20` (RFC 9637, "Documentation") as `Globally Reachable: False`.
- **Failing Go test:** `TestAudit_V5_INV7_PublicAcceptsRFC9637Doc3fff` in [audit_v5_inv7_test.go](../internal/netpolicy/audit_v5_inv7_test.go)
- **Smallest design change:** Add `3fff::/20` to `blockedPrefixes` in `internal/netpolicy/policy.go`.

---

## 3. Future-Sweep Design Requirement (Not a Current Bug)

**Built with the fix of V4.** A handover moves the ID from the pool to a claim in one step, and the claim ends only after the row is saved. `TestSweep_OwnerMovesBetweenTheTwoReads` and `TestSweep_WhatStartsDuringAPassIsKept` cover it. The text below describes the audited commit.

- **Pool-to-DB handover window (`internal/orchestrator/lifecycle.go:140-159`):** `acquirePool` pops a warm container out of `s.pool` **before** `s.reserve` inserts the row into SQLite. Today this is harmless because `PruneOrphans` only runs at startup. Once a periodic running orphan sweep is added (to fix V4), a sweep that runs between `acquirePool` and `s.reserve` would see the container as neither in `s.pool` nor in SQLite and delete a live sandbox.
- **Requirement:** Register the sandbox ID in an in-flight handover set (or keep it protected under the pool/create ownership set) **before** popping from `s.pool`, and release it only after `s.reserve` commits or cleans up. Similarly, register in-flight cold creates and pool fills before invoking `driver.Create`.

---

## 4. Model-Only Findings & Trace Replay Notes

1. **Fixed worker pool with FIFO queue fails INV-3 (model finding):** In `specs/quint/q3_runtime_deadline_small.qnt`, an earlier candidate fix using a fixed worker pool + FIFO queue violated `inv3_runtime_gone_on_time` when `#hung >= W * (60/T)` (e.g., 4 hung + 1 responsive with `W=1, T=4`, or 14 hung + 1 with `W=2, T=2`). Switching to per-sandbox concurrent destroy with no shared FIFO queue resolved this.
2. **Clock-blocking assumption in `Q4` fixed & `q4_create_deadline_small` (model finding):** Blocking `tick` while due work is pending makes `inv4_no_unowned_past_deadline` and `inv4_create_deadline` hold even when sweep/cancel actions are deleted. Both are therefore labeled **"assumed by the clock rule, not verified"**; Go injectable-clock tests provide the real evidence. **Changed with the fix of V4:** `q4_resource_ownership_fixed.qnt` no longer stops time while work is due. It assumes only that one complete pass without an error ends in each minute, and that the create timer fires. With either assumption switched off its property fails, as do the mutations of the ownership rules; they are listed at the top of the model. Result: **holds within bounds** (simulation). `q4_create_deadline_small` is unchanged.
3. **Quint ITF trace replay limitations (`internal/orchestrator/audit_quint_replay_test.go`):**
   - Replay is **not** claimed as evidence for `INV-1`, `INV-3`, or `INV-4`. The replay test only loads **7 of the 8** trace files (`q4_ordinary.itf.json` is not loaded):
     - **`Q1` (`q1_ordinary.itf.json`):** covers only an empty reconcile and one create (no destroy or crash-with-active-sandbox). Go also executes `Reconcile` as one synchronous loop (no pause between `reconcileRow` steps) and transitions DB to `running` immediately after `driver.Create` returns.
     - **`Q2` (`q2_ordinary.itf.json`, `q2_v1_counterexample.itf.json`):** replays step-by-step and reproduces V1; `userAdmitTouch` maps to `svc.Activity` because calling `svc.Exec` with `fake.Driver`'s default empty stdout triggers INV-5 (`s.Destroy(..., "cleanup_failed")`).
     - **`Q3` (`q3_ordinary.itf.json`, `q3_v2_counterexample.itf.json`, `q3_v3_counterexample.itf.json`):** is **not** compared per step (only the final `s1`/`s2` states are checked for V2), and the `v3_false_idle_destroy` subtest makes **no assertion** (the real V3 evidence is `TestAudit_V3a_*` and `TestAudit_V3b_*`).
     - **`Q4` (`q4_v4_counterexample.itf.json`):** is **not** replayed step by step (it only reads the final clock span and runs a single reply-lost `Create` + `Reap` check; the real V4 evidence is `TestAudit_V4a_*`, `TestAudit_V4b_*`, and `TestAudit_V4_Docker_*`).

---

## 5. PRD Rules That Are Unclear, Wrong, or Need Updating (Not Edited)

1. **`FR-LC-5` (idle timeout vs. active work) — unclear:** The PRD does not specify whether a long-running user command or file transfer counts as activity for idle expiry. **Resolved product decision (to be added to `FR-LC-5`):** A running user command or file transfer counts as activity; the workspace watchdog scan (`du -sb /workspace`) does not. Absolute TTL and exec timeout limits still apply.
2. **`INV-3` status in PRD — incomplete:** PRD notes `INV-3` is "not met" due to sequential reaping (V2), but does not mention the non-atomic idle-check race and running-command idle destruction (V3).
3. **`INV-7` status & intentional over-blocking:**
   - PRD marks `INV-7` as met, but `3fff::/20` (RFC 9637, IANA `Globally Reachable: False`) is currently accepted (V5).
   - Conversely, Go intentionally blocks several small IANA sub-ranges that IANA marks `Globally Reachable: True` (e.g., `192.0.0.9/32`, `192.0.0.10/32`, `192.0.0.170/32`, `192.0.0.171/32` inside `192.0.0.0/24`; `2001:1::1/128`, `2001:1::2/128`, `2001:1::3/128`, `2001:3::/32`, `2001:4:112::/48`, `2001:20::/28`, `2001:30::/28` inside `2001::/23`) as whole-prefix defense-in-depth. (`2620:4f:8000::/48` is inside `2000::/3` and outside `blockedPrefixes`, so it is **accepted** by `Public`.) This is a safe, deliberate tightening and should be documented if strict IANA parity is ever expected.

---

## 6. Baseline Integration/Escape, Fuzzing, and Mutation Evidence

- **Baseline `make check`:** PASS (`verify-generated` clean, `golangci-lint` 0 issues, all unit tests pass with `-race`).
- **Baseline integration (`TMPDIR=/tmp ARCANA_REQUIRE_RUNSC=1 GOFLAGS=-p=1 make test-integration`):** PASS 100% on `runsc` (`examples/fix-agent` 271.5s, `test/integration` 144.6s including `TestAllowlist_ProxyAllowedDeniedAndIsolation` & `TestSnapshot_ForkRestoresInstalledPackageAndIsolatesChanges`). Confirmed container kernel `4.19.0-gvisor` vs host `6.8.0-142-generic`.
- **Baseline escape (`TMPDIR=/tmp ARCANA_REQUIRE_RUNSC=1 GOFLAGS=-p=1 make test-escape`):** PASS 100% on `runsc` (`test/escape` 88.1s including `TestEscapeV2_NetworkPublicAPI` / `ESC-15`..`ESC-19`).
- **Raw-input Go fuzzing (5s each):**
  - `FuzzAudit_Clean`: 141,090 execs, 0 failures.
  - `FuzzAudit_Host`: 14,364 execs, 0 failures.
  - `FuzzAudit_ParseStatus`: 23,423 execs, 0 failures.
- **Mutation checks:**
  - Bend: 7/7 per-group semantic mutations caught.
  - Quint: 11/11 per-property mutations caught.
  - Go (temporary copy `/tmp/arcana_mut`, real mechanisms broken, deleted afterward): **11/11 caught** (`M1_Step_TerminalTransition`, `M2_ExecStep_PersistOnHelperFail`, `M3_Reconcile_KeepMissingContainer`, `M4_Expiry_IdleBeforeTTL`, `M5_ParseStatus_DropCleanupCheck`, `M6_PathClean_DropSlashBoundary`, `M7_Public_DropUnmap`, `M8_ProxyTarget_DropPublicCheck`, `M9_Host_DropIPLiteralCheck`, `M10_INV6_DropOwnerCheck`, `M11_Docker_DropKeepGuard`).

---

## 7. What Remains Unproven

1. **Docker daemon, gVisor (`runsc`), Linux kernel, and host networking internals:** Formal models and fake drivers abstract away Docker Engine locks, `runsc` syscall filtering, Linux namespaces/cgroups, iptables/bridge isolation, and proxy container networking. Only real integration and escape tests provide evidence here (and they are finite test cases, not proofs).
2. **SQLite schema/query constraints outside tested paths:** Direct raw SQL mutations, SQLite WAL corruption, disk-full mid-transaction behavior, and OS-level process crashes (`SIGKILL` between SQLite commit and response flush).
3. **Boundedness of Quint checks:** Apalache (`quint verify`) checks finite step/object bounds (2–3 sandboxes, 10–12 steps); `quint run` is statistical simulation. Neither is an unbounded proof.
4. **Bend reference gap:** Bend proofs (`ALL PROOFS CHECK`) prove properties of `specs/bend/model.bend`, **not** of the Go implementation. Conformance tests compare Go against the Bend reference on exhaustive/boundary inputs.
5. **Unbuilt features (`NOT AUDITED`):** `INV-8` through `INV-15` and the verification-gate portions of `INV-4` and `INV-7`.

---

## 8. Tool Versions, Host Resources, and Rerun Commands

- **Tools:**
  - `quint`: `0.25.1` (Apalache `0.47.2` cached at `~/.quint/apalache-dist-0.47.2`)
  - `bend`: `2.0.40` (Lean-verified BendTT kernel via `--verdict`)
  - `java`: `openjdk 17.0.21.1`
  - `go`: `go1.27.3 linux/amd64`
  - `docker`: `29.8.1`, `runsc`: `release-20261026.0`
- **Host resources during `quint verify`:** ~3.6 GiB total RAM (~2.1–2.2 GiB free), `JVM_ARGS="-Xmx1536m"`, run serially alone.
- **Exact rerun commands:**
  ```bash
  # 1. Verify Bend proofs (Lean kernel) and regenerate reference vectors
  bend specs/bend/PROOF.bend --verdict
  bend specs/bend/vectors.bend > specs/bend/vectors.txt

  # 2. Run Quint simulations (current + fixed models)
  for f in specs/quint/*.qnt; do quint typecheck "$f"; done
  quint run specs/quint/q2_admission_destroy_current.qnt --invariant=inv2_no_admit_after_destroy --max-samples=500 --max-steps=15 --seed=42
  quint run specs/quint/q3_reaper_deadline_current.qnt --invariant=inv3_record_on_time --max-samples=2000 --max-steps=25 --seed=7
  quint run specs/quint/q3_reaper_deadline_current.qnt --invariant=inv3_no_false_idle_destroy --max-samples=500 --max-steps=20 --seed=42
  quint run specs/quint/q4_resource_ownership_current.qnt --invariant=inv4_no_unowned_past_deadline --max-samples=500 --max-steps=20 --seed=42
  quint run specs/quint/q4_resource_ownership_fixed.qnt --backend=rust --invariant=safety --max-samples=20000 --max-steps=80 --seed=42

  # 3. Standard check (MUST PASS: includes all conformance, property, clock, Docker fault, INV-6 route matrix, and ITF replay tests)
  TMPDIR=/tmp make check

  # 4. Run failing reproduction tests for V1-V5 (MUST FAIL on the audited commit; since the fixes they
  #    have no tag, run in step 3 and pass)
  TMPDIR=/tmp go test -race -tags=audit -v -run '^TestAudit_' ./internal/orchestrator ./internal/runtime/docker ./internal/netpolicy

  # 5. Run raw-input fuzzers
  TMPDIR=/tmp go test -fuzz=^FuzzAudit_Clean$ -fuzztime=5s ./internal/pathutil
  TMPDIR=/tmp go test -fuzz=^FuzzAudit_Host$ -fuzztime=5s ./internal/netpolicy
  TMPDIR=/tmp go test -fuzz=^FuzzAudit_ParseStatus$ -fuzztime=5s ./internal/orchestrator

  # 6. Full Docker + runsc integration & escape suites (serial)
  TMPDIR=/tmp make templates proxy-image
  TMPDIR=/tmp ARCANA_REQUIRE_RUNSC=1 GOFLAGS=-p=1 make test-integration
  TMPDIR=/tmp ARCANA_REQUIRE_RUNSC=1 GOFLAGS=-p=1 make test-escape
  ```

---

## 9. Verdict

**Is the sandbox solid enough to build the verification gate on?**

**Almost — the core isolation, state machine, exec supervision, and multi-tenant ownership (`INV-1`, `INV-5`, `INV-6`, `INV-7`, `FR-FS-3`) are solid and passed every formal conformance, fuzzing, route-matrix, integration, and `runsc` escape check. However, do NOT build the verification gate on top of the orchestrator until the three lifecycle/reaper/leak defects (`V2`, `V3`, `V4`) are fixed first:**

1. **Fix first (blockers before the verification gate):**
   - **V2 (High, INV-3):** Decouple `Reap` from sequential blocking destroys — commit `destroying` first, run at most one destroy in flight per sandbox (bounded by `limits.max_sandboxes`, no shared FIFO queue) with per-call timeouts, retry, and health degradation/recovery.
   - **V4 (High, INV-4):** Enforce the 2-minute `Create` deadline and add a periodic running orphan sweep (`PruneOrphans`) with an explicit pool-handover and in-flight-create ownership set so leaked containers/volumes/networks/proxies are reclaimed within 5 minutes without restarting the server.
   - **V3 (Medium, INV-3):** Make idle expiry atomic in SQLite so concurrent activity or an active user command/file transfer cannot be falsely destroyed as idle (and clarify `FR-LC-5` in `docs/PRD.md`).
2. **Fix soon (non-blocking, Low severity):**
   - **V1 (Low, INV-2):** Make watchdog exec admission atomic (`WHERE state = 'running'`) in SQLite.
   - **V5 (Low, INV-7):** Add `3fff::/20` (RFC 9637 documentation) to `blockedPrefixes` in `internal/netpolicy/policy.go`.
