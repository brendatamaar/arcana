# V4 design: create deadline and running resource sweep (INV-4)

Status: approved, with changes A to E and the network check from 2026-12-16 included here. Built in three PRs (§8.5). Based on main at `c293156`.

Markers:

- `file:line` is something read in the code.
- **[A]** is an assumption about the Docker daemon. They were measured (§8.4.1), and tests in §7.4 keep checking them.

## 0. Summary

1. **Ownership is one in-memory set plus the database row.** Every sandbox ID is registered before any Docker resource exists. Ownership only ever moves from memory to the database, never back. A reader that checks memory first and the database second therefore cannot miss an owner.
2. **An ID that has lost ownership never gets it back.** IDs are random and never reused, and finished rows never revive (INV-1). If a resource was listed first and its ID is unowned afterwards, it stays unowned. This is what makes the sweep safe. The second check before each delete is an extra guard.
3. **The 2 minute deadline covers the whole create.** When it passes, the row fails with `create_timeout` and the caller gets a 503 at once. The Docker call keeps its ownership until it returns.
4. **The running sweep is a new optional driver capability.** It must not call `PruneOrphans` periodically, because that would restart the live egress proxy of every healthy allowlist sandbox (§3.1).
5. **Only the Docker driver opts in** to the deadline and the sweep. Startup (§5.3) uses the V2 destroy path for every driver.
6. **Four stuck deletes do not block the sweep.** A delete gives its place back after 20 seconds, whether or not it has returned (§3.6).
7. **One stuck container does not block startup**, and a shared proxy problem never ends all sandboxes. `Reconcile` starts destroys through the V2 path, waits at most 20 seconds for all of them together and leaves the rest to the reaper (§5.3).
8. **One server per data folder**, enforced by an OS lock (§5.4).
9. **INV-4 will be "met for the server on Docker" only.** The gate part (run ID and liveness check) is not built. The status changes only after the tests in §7.0 pass in CI.

### Answers to the owner's questions

| Question | Answer | Section |
|---|---|---|
| Can four stuck deletes block the sweep? | No. The earlier draft had this flaw: a call that ignored cancellation kept one of four places for good. | §3.6, test T14 |
| Should `Reconcile` use the V2 destroy path? | Yes, for every driver. | §5.3, tests R1 to R7, S1 to S3 and P1 to P7 |
| What happens to a create that cannot be stopped? | The caller gets an error and the row fails at 2 minutes. The create keeps owning its resources and its capacity until the call returns. Nothing is deleted before that, and Arcana reports itself unhealthy after 30 more seconds. | §1.3, §1.4, test T3 |
| What happens when an old database backup is restored? | Sandboxes created after the backup have no row and are deleted at the next start. This cannot be prevented, only documented. | §5.5 |
| The data folder lock | `flock` on `data_dir/serve.lock`, taken before the database is opened. CLI commands do not take it. | §5.4, test T17 |

### Facts in the code that shape the design

| # | Fact | Where |
|---|---|---|
| F1 | `Service.createGate` is released before a cold `driver.Create`. The audit says a hung create holds "the createGate"; for a cold create that is the **driver's** gate, not the service's. | `lifecycle.go:165`, `lifecycle.go:180`, `docker.go:251-256` |
| F2 | `FillPool` does hold `Service.createGate` across `driver.Create`, with a 30 s wall-clock timeout. | `pool.go:53-58`, `pool.go:86-88` |
| F3 | `PruneOrphans` calls `startProxy` for every **kept** network, and `startProxy` first removes the existing proxy. | `reconcile.go:48-60`, `network.go:98-101` |
| F4 | Fixed by V2 for every driver: an evicted member never returns to the pool. It counts as capacity through `destroys.unrecorded` until it is gone, and the reaper retries it. | `pool.go:138-184` |
| F5 | If the `Created` transition fails, V2 destroys the instance and keeps retrying, but the row stays `creating` until restart and keeps using quota. The same happens if the `CreateFailed` transition fails. | `lifecycle.go:186`, `lifecycle.go:189-192` |
| F6 | If `ContainerCreate` returns an error after the daemon created the container, the driver cleans up the network and volume but never the container. | `docker.go:275-283`, `docker.go:303-309`, `docker.go:324-327` |
| F7 | The workspace mount names the volume but sets no labels on it. If the volume is removed and a late container create then needs it, Docker creates it again **without our labels** [A], so no label filter would ever find it. | `docker.go:241` |
| F8 | Driver cleanup after a failed create can take up to 60 s after cancellation (three separate 20 s budgets). | `docker.go:277`, `docker.go:305`, `docker.go:329`, `network.go:80` |
| F9 | `List` and `PruneOrphans` fail outright above 1000 objects, so a large leak would disable a sweep built on them. | `docker.go:32`, `docker.go:406`, `reconcile.go:21`, `reconcile.go:40` |
| F10 | SQLite has exactly one connection. | `store.go:71` |
| F11 | The lifecycle test clock panics on `NewTimer`, and the exec test clock hands timers to the test through a channel. | `lifecycle_test.go:22-24`, `exec_test.go:37-41` |
| F13 | V2 allows one destroy per sandbox ID (`startDestroy`). Its 20 s timeout is a clock comparison made by the 1 s reaper pass, not a timer. The total is capped at `max_sandboxes`. A start never blocks: over the cap it fails with `errDestroyBusy` and is tried again later. | `destroy.go`, `maintenance.go:138` |
| F14 | `Reconcile` calls `driver.List`, `driver.Destroy` and `PruneOrphans` one after another with the server's context and no timeout. One hung call stops startup for good, and one failed call ends it. The API is not open yet. | `maintenance.go:71-112`, `serve.go:103` |
| F15 | `arcana doctor` creates its probe sandbox with the **server's** installation ID and no database row. A running sweep would take it for an orphan and delete it during the check. | `doctor/live.go:246-254`, `doctor/live.go:320-328` |
| F16 | A second `serve` migrates the database and replaces the helper before it lists anything, so a lock taken just before `Reconcile` would be too late. | `serve.go:53`, `serve.go:80`, `store.go:93` |
| F12 | Nothing stops two `arcana serve` processes from using one `data_dir`. I found no file lock in the repo. | `store.go:35-79`; search for `flock` |

## 1. The create deadline

### 1.1 Constants

| Name | Value | Reason |
|---|---|---|
| `createDeadline` | 2 min | INV-4 |
| `fillDeadline` | 30 s | Same as today (`pool.go:86`), stricter than INV-4 |
| `createStopGrace` | 30 s | Time a cancelled create may take to stop before health turns false. Normal cleanup takes milliseconds; F8's 60 s happens only when Docker is not answering |

These are code constants, not configuration, so PRD §13 does not change.

### 1.2 What the deadline covers

The timer starts on entry to `Service.create`, before `createGate`. It uses `s.clock.NewTimer`.

| Phase | Held by this create | What the deadline does |
|---|---|---|
| Waiting for `Service.createGate` | Nothing | Returns `ErrCreateTimeout`. No row, no ownership, no resource. There is no row to fail. |
| `makePoolRoom` destroying an evicted member | `createGate` | Stops waiting and releases the gate. The destroy continues in the V2 registry (V2 already waits at most 10 s here). |
| `reserve` (database) | `createGate`, claim | The transaction is cancelled. `settle` (§2.5) decides whether the row exists. |
| Waiting for the Docker driver's gate | Claim, `creating` row | The context is cancelled and the driver returns without creating anything (`docker.go:251-255`). |
| Docker calls | Claim, `creating` row, driver gate | See §1.3. |
| Saving `running` | Claim, row | Not cut off. The create has already stopped, and this write has its own 10 s limit (`lifecycle.go:183`). |

The deadline ends when the row becomes `running`. Extracting a snapshot happens after that (`lifecycle.go:116-120`) and is limited by its exec timeout and the TTL (Q2).

Each member of a fork has its own deadline, because each is a separate `Create` call (`snapshot.go:362-367`).

### 1.3 When the deadline passes during the Docker call

`driver.Create` runs in its own goroutine, tracked by a `WaitGroup` on `Service`. Both sides take `ownMu` to decide who finishes the create, so exactly one does.

```go
// Caller side, only when the driver has the sweep capability.
select {
case r := <-done:
    return s.finishCreate(claim, r)          // normal path
case <-deadline.Chan():
    if !s.abandon(claim) {                   // the result got there first
        return s.finishCreate(claim, <-done)
    }
    cancel(ErrCreateTimeout)
    s.failRow(claim, "create_timeout")       // own 10 s limit, not the caller's context
    return ErrCreateTimeout
}

// Goroutine side, after driver.Create returns.
if s.deliver(claim) { done <- r; return }    // buffered, never blocks
s.finishAbandoned(claim, r)
```

**Both sides may write the row.** After `cancel`, the driver can return at once, so `finishAbandoned` and `failRow` can run at the same time. Three rules make the order irrelevant:

- `abandon` sets `claim.unsettled = "create_timeout"` in the same `ownMu` section that decides the race. Whoever writes first uses that reason.
- Both write with the same compare-and-set from `creating` to `failed`. The second one finds a finished row and treats that as success.
- Only `finishAbandoned` removes the claim. `failRow` never does, and the caller gets `ErrCreateTimeout` whether its own write won or not.

If the **client** disconnects, the context is cancelled but the caller still waits for the driver, as today. The existing rule "cancellation must not discard an already-created instance" (`lifecycle.go:182`) is kept. The deadline still applies to that wait.

`finishAbandoned` does these steps in order:

1. Make sure the row is terminal (`settle`, §2.5). If the database cannot confirm it, stop here and keep ownership.
2. If the driver returned an instance anyway, hand it to `startInstanceDestroy`. It then counts as capacity through `destroys.unrecorded`.
3. Remove the claim. In this order the instance never drops out of the capacity count.
4. Wake the sweep, which removes anything left over.

### 1.4 When Docker ignores cancellation

There are two different cases.

**Case A: `driver.Create` does not return.** The Docker client uses Go's HTTP client, which returns when its context is cancelled, so this should be rare. The design does not rely on that.

| Question | Answer |
|---|---|
| Who owns the resources? | The claim, held by the goroutine. The sweep will not touch that ID. |
| What does the caller get? | `ErrCreateTimeout` at 2 minutes. It wraps `ErrRuntime`, so the API returns 503 `runtime_unavailable` (`api/lifecycle.go:43-44`). No API change. |
| What happens to the row? | `failed` with reason `create_timeout`, at the deadline. |
| What stays held? | The **driver's** gate, held by the driver itself. `Service.createGate` is free. |
| What about later cold creates? | Each waits for the driver's gate and fails with `create_timeout` at its own deadline. They leave no resources. |
| What about pooled creates? | They still work while members remain. |
| Can goroutines pile up? | No. An abandoned create still counts against `max_sandboxes` and the key's limit (§2.4). |
| Health | False once the create has been abandoned for longer than `createStopGrace`. True again when it returns. |

**Case B: `driver.Create` returns, but the daemon keeps working.** Arcana cannot see this. Ownership ends, and a container may appear later. The sweep runs every minute and has no memory of earlier passes, so it finds the container whenever it appears. F7 must be fixed for this to hold (§3.5).

### 1.5 Pool fill

- `FillPool` still holds `Service.createGate` while it creates, so capacity rules do not change.
- The fill runs through the same goroutine split with `fillDeadline`. At 30 s `FillPool` returns and **releases both gates** even if the driver call is stuck.
- `FillPool` does nothing while an abandoned fill exists, so there is at most one.

**Result: `Service.createGate` is never held by a stuck Docker call.** It is held for at most 30 s plus database time. A user create that waits behind a fill spends that time from its own 2 minutes.

## 2. Ownership

### 2.1 Data

```go
type claimKind uint8
const (
    claimCreate   claimKind = iota // cold or snapshot create
    claimFill                      // pool fill
    claimHandover                  // member popped from the pool, row not yet running
)

type claim struct {
    id, keyID   string
    kind        claimKind
    rowCounted  bool       // an active row already counts this ID
    running     bool       // the driver call has not returned; the claim cannot end before that
    abandonedAt time.Time  // zero while the create is live
    instance    string     // must be destroyed when the claim ends without a running row
    unsettled   string     // end reason still to be written, if a database write failed
}
```

V2's `destroys.unrecorded` is **not** an owner. It lists instances that must go: evicted, drained, refused or late. They only count as capacity, and the sweep may remove them.

`Service.claims map[string]*claim` and `Service.pool` share **one** mutex. It is today's `poolMu`, renamed `ownMu`. Moving a member between the pool and a claim is therefore one atomic step. `s.pool` keeps its type, because `snapshot_test.go:265` writes to it directly.

An ID is owned if any of these is true:

- it has a claim;
- it is a pool member;
- its row is `creating`, `running` or `destroying`.

### 2.2 The two rules

**R1. Register first.** An ID is in `claims` before anything can create a Docker resource for it.

**R2. Overlap on handover.** The next owner is recorded before the previous one is removed. Moves go only from memory to the database, or within `ownMu`.

Why the sweep is then safe:

1. The resource was in a Docker list, so by R1 its ID was registered before the list was read.
2. The check reads memory, then the database. If memory has no owner, ownership has either ended or already moved to the database. It cannot move back.
3. If the database then has no active row, ownership has ended.
4. An ended ID never gets an owner again: IDs are random (PRD §9.6), each is used once, and finished rows do not revive (INV-1).

**The read order matters.** Reading the database first is wrong: the row may not exist yet at the first read, and the claim may be gone by the second. A live sandbox would be deleted. Test T9 covers this.

### 2.3 Every path

| Path | Steps, in order |
|---|---|
| **Cold create** | Take gate. Add `claimCreate`. `makePoolRoom`. `reserve` inserts the `creating` row. Release gate. `driver.Create`. Row becomes `running`. Remove claim. |
| **Snapshot restore** | Same as cold, and never uses the pool (`lifecycle.go:140`). Once the row is `running` the row is the owner. A failed restore goes through `Service.Destroy` (`snapshot.go:288`), so V2 handles it. |
| **Pool fill** | Take fill lock and gate. Add `claimFill`. `driver.Create`. In one `ownMu` section: add to `s.pool` and remove the claim. |
| **Pool handover** | Take gate. In one `ownMu` section: pop from `s.pool` and add `claimHandover`. `reserve`. Release gate. Row becomes `running`. Remove claim. This closes the gap in `lifecycle.go:141-160`. |
| **Handover, `reserve` fails** | Before the gate opens: `settle` confirms there is no active row, `startInstanceDestroy` registers the member as unrecorded, then the claim is removed. After the gate opens: wait for the destroy, as V2 does today. If `settle` cannot confirm, keep the claim and destroy nothing. |
| **Pool eviction** | As in V2 (F4): pop, then `startInstanceDestroy`, all under the gate. Only new: the wait also ends at the create deadline. |
| **`drainPool`** | As in V2. Only new: waiting for the fill lock respects the context. |
| **Failed create** | Row becomes `failed` first. Then the claim is removed and the sweep is woken. |

A claim is released only by an explicit call after the steps above, never by a bare `defer`. A bug or panic then leaves a claim behind, which is a visible leak, and never removes one too early, which would be a wrong delete.

### 2.4 Capacity

`reserve`, `makePoolRoom` and `FillPool` all run under `createGate`. They count:

`active rows + pool members + destroys.unrecorded + claims where rowCounted is false`

The rows are read first, then memory. An ID that moves in between counts twice, never not at all. `reserve` checks the sum (`admit`) before it opens its transaction, because `ownMu` is never taken inside one.

V2 already counts the first three. Only the claims are new.

- The per-key count includes that key's abandoned creates, so a key cannot retry its way past its limit while Docker hangs.
- The claim a create holds for itself is excluded from its own check.
- When a row is about to become terminal while its create is still running, `rowCounted` is cleared **before** the database write. For a moment the ID counts twice, which can refuse a create but never admits one too many.

### 2.5 `settle`: when a database write is uncertain

A failed write may still have been committed. `settle` re-reads the row, with its own 10 s limit, and decides from the state it finds:

| Row state | Action |
|---|---|
| No row | Ownership ends. Destroy the instance if there is one. |
| `creating` | Compare-and-set to `failed` with the pending reason. Then ownership ends. |
| `running` | The commit did succeed. Keep the sandbox and return it as a success. Today it would be destroyed (F5). |
| `destroying` or ended with a recorded container | The row owns the instance, and its own destroy records the result. Only remove the claim. |
| `failed` without a container | Ownership may end. If the driver returned an instance, `startInstanceDestroy` comes first, then the claim is removed (§1.3). |
| Read fails | Keep the claim with its instance and set `unsettled`. Delete nothing. Each reaper pass tries again, and in PR C the sweep pass. |

### 2.6 Lock order

Outer locks first:

1. `sweepSem`: one sweep pass at a time
2. `fillSem`: today's `poolFillMu`, changed to a channel so waiting respects the context
3. `Service.createGate`
4. Waiting for a V2 destroy attempt (starting one never blocks)
5. The Docker driver's `createGate`
6. The single SQLite connection

Short locks: `ownMu`, the V2 registry mutex `destroys.mu`, `networkMu`, `sessionsMu`. Code holding one does no database or Docker I/O. The only allowed nesting is `ownMu` then `destroys.mu`, which `FillPool` uses today; never the other way round.

- A destroy attempt never waits for `createGate`, `fillSem` or `ownMu`. This matters because `makePoolRoom` waits for a destroy while holding `createGate`.
- `ownMu` is never taken inside a SQLite transaction.

## 3. The sweep

### 3.1 Why not call `PruneOrphans` every minute

The audit suggests this (§2, V4, step 2). It would be wrong for three reasons:

- it restarts the live proxy of every kept allowlist sandbox (F3);
- its `keep` set is computed before its lists, so a create that starts in between would be deleted;
- it stops at the first error and fails above 1000 objects (F9).

For Docker, `PruneOrphans` is split (§5.3): its proxy restart becomes a separate startup step in PR A, and PR C replaces its deletes with the sweep. containerd keeps its own.

### 3.2 Optional capability

In `internal/runtime/runtime.go`, next to `Checker`:

```go
// Sweeper is implemented by drivers that support removing leaked resources while serving.
type Sweeper interface {
    // ListManaged returns the sandbox ID of every managed resource of any kind.
    // An error means the listing is unusable.
    ListManaged(ctx context.Context) (Managed, error)
    // Reclaim removes all resources of one sandbox. It calls allow immediately before
    // each removal and stops if allow returns an error.
    Reclaim(ctx context.Context, sandboxID string, allow func(context.Context) error) ([]string, error)
}

type Managed struct {
    SandboxIDs   []string
    Undetermined []string // our labels, but the owner cannot be determined
    Truncated    bool
}
```

The orchestrator checks `s.driver.(runtime.Sweeper)` at the point of use, not in `New`, because tests replace `service.driver` after construction (`exec_test.go:122`).

| Driver | Implements `Sweeper` | Effect |
|---|---|---|
| Docker | Yes | Deadline and running sweep |
| containerd, Firecracker | No | `driver.Create` is called directly with the caller's context, as today. No timer, no sweep, no change from V4. |
| `fake.Driver` | **No** | Existing tests keep working. The panicking test clock (F11) then proves that a driver without the capability never starts a deadline timer. |
| `faultDriver` (tests) | Yes | Used by V4a, V4b and the new tests |

The claim bookkeeping is the same for all drivers. `settle` (§2.5) runs only with `Sweeper`; without it, failed writes are handled as they are today.

### 3.3 One pass

```text
Sweep(ctx):
  take sweepSem
  if dirtySince is zero, set dirtySince = now
  1. retry unsettled claims; settle `creating` rows that have no claim (§4.4)
  2. listed = ListManaged()             any list error: stop, delete nothing
  2b. doctor running?                   try data_dir/doctor.lock; held: stop, delete nothing
  3. mem    = owned IDs in memory       read AFTER step 2
  4. rows   = IDs with an active row    read AFTER step 3; any error: stop, delete nothing
  5. candidates = listed - mem - rows   IDs that failed longest ago go first
  6. for each candidate, at most 4 at once:
       wait for a free place (§3.6), then
       startReclaim(id): join the V2 attempt already running for that ID, or start one that
       calls Reclaim(ctx, id, confirmUnowned) instead of driver.Destroy; then wait for it
  if everything succeeded, clear dirtySince

confirmUnowned(id):
  owned in memory?                      errOwned
  GetSandbox(id):
     sql.ErrNoRows or terminal state    allow
     active state                       errOwned
     any other error                    errUnknown
```

- Only `errOwned` or `errUnknown` for one ID skips that ID. The others continue.
- By §2.2, `errOwned` after step 5 should be impossible. It is logged at ERROR, because it means R1 or R2 is broken.
- **`arcana doctor` (F15).** Doctor holds a shared `flock` on `data_dir/doctor.lock` around each probe sandbox, from before it is created until after it is removed. The sweep tries to take the lock exclusively after listing and releases it at once. If it gets the lock, no probe was running then, so every doctor sandbox in the list is a leftover. A probe that starts later uses a new ID that is not in the list. If the lock is held, the pass ends without deleting and the next pass tries again. Doctor is limited to about 100 seconds, well within the 5 minutes. The kernel releases the lock if doctor crashes. Like `serve.lock`, the file is never deleted. If someone runs doctor back to back for minutes, the sweep waits and health turns false after 4 minutes; nothing is deleted wrongly.
  - **The pass at startup must respect `doctor.lock` too.** PR C replaces the deletes of `PruneOrphans` with a sweep pass (§5.3), and step 5 of `Reconcile` destroys containers without a row. Both must skip what doctor may be using, as the running sweep does. Until then a doctor that runs while the server starts can lose its test sandbox: its check fails and can be repeated, and no user data is involved. `docs/operations.md` says so.
- **Who creates `doctor.lock` (change B).** Doctor is often run as root, `serve` as a normal user. A file created by root with mode `0600` could not be opened by `serve`.
  - Only `serve` creates it, at startup, with mode `0600`. It keeps the file open until it ends, and the sweep uses that open file. The sweep can therefore never fail to open it later and silently stop deleting. If `serve` cannot create or open it, **startup fails** with an error that names the file.
  - Doctor opens it read-only and never creates it. `flock` needs no write access on a local file system.
  - **If the file is missing**, doctor continues without the lock. That is safe: the file is never deleted, so no server with a sweep has ever run on this `data_dir`. If one starts during the check, the worst result is that it removes the test sandbox, as it does today. That sandbox holds no user data, and doctor reports a failed check that can be repeated.
  - If the file exists but doctor cannot open or lock it, the check fails with that error and creates no sandbox.
- Candidates that failed before go last, so a few stuck IDs do not block the rest.
- **Separate budget.** The V2 registry marks sweep attempts. They do not count towards its `max_sandboxes` cap, so leaks cannot use up the slots that expired sandboxes need (INV-3). §3.6 describes the sweep's own limits.
- **Same timeout.** V2's `cancelLateDestroys` also cancels sweep attempts after 20 s.
- **Separate health.** A failed sweep attempt is not written to `destroys.failing`. Otherwise health would turn false at the first failed try and flip back at the next reaper pass, because `forgetFailures` drops IDs without a row. The sweep uses `dirtySince` instead. Two places in V2 must therefore skip sweep attempts: `cancelLateDestroys`, which writes `failing` (`destroy.go:195`), and `Healthy()`, which looks for any attempt older than 20 s (`destroy.go:212-216`). `cancelLateDestroys` still cancels them and marks them late.
- If an ID is also in `destroys.unrecorded`, a successful reclaim removes that entry, as a V2 destroy does.

**Timing.** The sweep is its own loop in `Maintain`, never part of `Reap`. It runs every 60 s and also when woken by a failed create, with at most one pass queued. Each Docker list has a 15 s limit. All limits use the injected clock. With a responsive Docker a leak is gone in little more than a minute, leaving time for about three more attempts within 5 minutes.

**Health.** The sweep makes `Healthy()` false when `dirtySince` is more than 4 minutes old. This covers failing lists, failing deletes, a failing database and a pass that hangs. It exposes no IDs. `Service.Healthy()` from V2 combines all reasons and feeds the metric `arcana_healthy`. `/v1/health` keeps returning 200, because the Helm liveness probe uses it (`deployment.yaml:65-69`).

### 3.4 Deleting each resource

`Destroy` and `Reclaim` share one function. `Destroy` passes an `allow` that always agrees, so its behaviour does not change.

The order is container, proxy, network, volume. Each step is: inspect, compare labels, call `allow`, delete at once. An error stops that ID, so nothing is removed from under a container that may still be running.

| Resource | Must match before deleting | Deleted by | What limits a race between check and delete |
|---|---|---|---|
| Sandbox container `sbx-<id>` | `managed`, `instance`, `sandbox_id` equal to `<id>`, not a proxy | Immutable container ID, with force | A new container with the same name would have a different ID |
| Proxy `sbx-<id>-proxy` | Same, plus `arcana.proxy=true` | Immutable container ID, with force | Same |
| Network `sbx-<id>-net` | `managed`, `instance`, `sandbox_id`, and no container of this sandbox left | Immutable network ID | Our own check, below. Docker refuses only while a container on it is **running** (§8.4.1) |
| Volume `sbx-<id>-ws` | `managed`, `instance`, `sandbox_id` | Name, because volumes have no ID. **Never with force** | Docker refuses while any container uses it, also a stopped or created one (§8.4.1) |

Today `ownsResource` does not compare `sandbox_id` with the ID being removed (`reconcile.go:93-95`). The shared function does.

A 404 at any step counts as already gone. `removeProxy` returns an error today if the proxy disappears between inspect and remove (`network.go:205-206`); that needs the same 404 handling.

**The network check.** Docker deletes the network of a container that is stopped, or created but not started. So Arcana checks itself, immediately before it deletes a sandbox network:

1. List all containers, whatever their state, with our `managed` and `instance` labels and this `sandbox_id`. Ignore the proxy (`arcana.proxy=true`).
2. If one exists, keep the network, stop for this sandbox and try again later.
3. If the list fails, do the same. An error never leads to a delete.

The same check also runs before the proxy is removed, so a list error or a container that is already there leaves the proxy alone too.

| Used in | What "later" means |
|---|---|
| `Destroy` | It returns an error, and V2 retries at the next reaper pass. `Destroy` starts with the container, so a late one is removed first and the network after it. Sandboxes without a network are not checked. |
| Startup cleanup (`PruneOrphans`) | The next start |
| `Reclaim` (PR C) | The next pass. The sandbox counts as not finished, so health turns false only after the normal 4 minutes. |

**Not used in the cleanup inside a failed create.** The only container that can exist for that ID belongs to the create that just failed. It was never started and nobody will use it. If the check kept the network because of it, nothing would retry before PR C, and the network would hold its subnet until the next start. The owner of the ID is the create itself, so it may remove everything it made.

**The owner rule (§2.2) stays the main protection.** This check is only a second one, against a bug in the first. Listing and deleting are two steps, so a container can still appear in between.

**Undetermined resources are never deleted.** A resource with our `managed` and `instance` labels is undetermined if:

- its sandbox ID is missing or invalid;
- its name does not match its ID and kind;
- it has an `arcana.*` label this version does not know. This protects future gate runs, which INV-4 says will carry a run ID.

It is logged once at WARN and does not stop the rest of the pass (Q4).

**Large lists.** The sweep uses its own limit of 10,000 per kind, the same number as `network.go:51`. A truncated list is safe, because the list only proposes candidates. The pass is then not counted as clean.

**Records.** An audit event `reconcile.orphan` and the existing metric are written only when something was really removed. Metric labels stay `container`, `volume` and `network` (PRD §15), and proxies stay uncounted as today.

### 3.5 Driver fix needed for late containers (F7)

Set `VolumeOptions.Labels` to `d.labels(spec)` on the workspace mount. The field exists in the pinned API module (`mount.go:99-104`). If the daemon recreates the volume, it then carries our labels [A], and the sweep finds it. A real-Docker test must confirm this (I2). Hardening options do not change.

Without this fix, the following leaks a volume forever:

1. The create is cancelled while the daemon is still working.
2. Cleanup removes the volume.
3. The daemon finishes the container and recreates the volume without labels.

### 3.6 Four stuck deletes

Two separate limits:

| Limit | Value | Counts |
|---|---|---|
| Working places | 4 | Deletes younger than 20 seconds |
| Stuck deletes | 64 | Deletes past their 20 seconds whose call has still not returned, even though it was cancelled |

After 20 seconds a delete is cancelled and **gives its working place back**. V2 already marks this moment (`attempt.late`), so a waiting pass continues at once. There are two cases:

- **The call returns after the cancellation.** This is the normal case, because Docker's Go client returns when its context is cancelled. The ID goes to the end of the order and the next pass tries it again.
- **The call ignores the cancellation.** It keeps its **ID**, so no second delete for the same sandbox starts beside it. It no longer holds a working place. It counts as stuck until it returns.

Example: IDs A to D hang and ignore cancellation, and E to H are normal leaks.

| Time | Working places | Stuck | Result |
|---|---|---|---|
| 0 s | A, B, C, D | none | E to H wait |
| 20 s | E, F, G, H | A, B, C, D | E to H are deleted within seconds |
| 60 s, next pass | New leaks, if any | A, B, C, D | A to D are still in flight and take no place |
| 4 min | | A, B, C, D | Arcana reports itself unhealthy |
| The calls return | A to D are tried again | none | Healthy after a clean pass |

**How long can a normal leak wait?** At most 20 seconds for every four hanging deletes ahead of it. The time available is 5 minutes, minus 60 seconds until the next pass and 45 seconds for the three lists at 15 seconds each. The remaining 195 seconds are enough for nine rounds of four, so the 5 minutes hold with up to 36 hanging deletes. IDs that failed before go last, so in later passes they delay nobody. A leak that appears while a long pass is running is first in line in the next one.

**The limit on stuck deletes** stops goroutines and connections from piling up. It is a fixed number and does not depend on `max_sandboxes`, which an operator may set very low. When it is reached, the sweep starts no new delete until one returns. That takes 64 different deletes that all ignore cancellation at the same time. Docker is then not responsive, which INV-4 assumes, and health has long been false. Expired sandboxes are not affected, because V2's own limit does not count sweep deletes.

## 4. Failures

### 4.1 Crash

| Crash during | After restart |
|---|---|
| Create, any step | Row `creating` becomes `failed` with reason `lost` (`maintenance_core.go:42-43`). `Reconcile` starts the cleanup (§5.3). |
| Pool fill, handover before `reserve`, idle pool member | No row, so it is an orphan and is removed (`maintenance.go:105-112`). |
| Handover after `reserve` | Same as a create. |
| Abandoned create | Row already `failed`, so it is an orphan. |
| Sweep delete | Deletes can be repeated. The rest goes at startup. |
| The daemon finishes a create **after** `Reconcile` read its list | Missed today until the next restart. The running sweep removes it within about a minute. |

No claims are stored on disk. Everything that held a claim is dead after a crash, so an empty set is correct.

### 4.2 Lost Docker reply

| Call | What is left | Who removes it |
|---|---|---|
| `VolumeCreate` | Labelled volume; `volumeCreated` is still false (`docker.go:292-295`) | Sweep |
| `NetworkCreate` | Labelled network (`network.go:74-77`) | Sweep |
| Proxy create or start | Proxy | `createNetwork` cleanup (`network.go:82`), then sweep |
| `ContainerCreate` (F6) | Container, and the volume it uses | Sweep |
| `ContainerStart` | Container | Driver cleanup by ID (`docker.go:331`), then sweep |
| Any remove | Nothing, or the resource | V2 retry or sweep; 404 counts as done |
| **Container appears after the create was cancelled** | Container, perhaps a recreated volume | The next sweep pass after it appears. It is at most an idle `sleep infinity`: no exec was admitted, because the row never became `running`. |

### 4.3 Failed delete

- Rows in `destroying`: V2 retries them. The row is the owner, so the sweep does nothing.
- Evicted, drained or late instances: V2 retries them from `unrecorded`. The sweep is a second route for the same ID and shares the attempt.
- Sweep deletes: tried again on the next pass, ordered by last failure. Health turns false after 4 minutes without a clean pass.

### 4.4 A stuck `creating` row

| Cause | Result |
|---|---|
| Docker hangs | Row fails at the deadline. The claim stays until the call stops. |
| Writing `failed` or `running` fails | The claim stays `unsettled`. `settle` retries on each pass. |
| `reserve` commits but reports an error | `settle` finds the row and fails it. |
| `creating` row with no claim (a bug) | Step 1 of the pass fails it with `create_timeout`, if it is also more than 2 minutes old. |
| Crash | `Reconcile`, reason `lost`. |

In the fourth case the row is read first and memory second. That is the opposite of §2.2 but safe here, because the action is a compare-and-set from `creating`. If the create finished in between, nothing changes. No Docker resource is touched in this step.

## 5. Working with V2 and startup

### 5.1 What V4 uses from V2, and what it adds

| V2 has | V4 uses it for |
|---|---|
| `startInstanceDestroy`: a destroy that needs no row, retried by the reaper | Late instances and refused handovers |
| One attempt per ID; a second caller joins and may leave | A sweep and a destroy never work on the same ID at once |
| `destroys.unrecorded` counted as capacity | §2.4 |
| `Healthy()` and `arcana_healthy` | Two more reasons: an abandoned create and a dirty sweep |
| `stopDestroys` at shutdown, with its own 2 s limit | Also ends sweep attempts still in flight |

V4 adds two things to the registry:

- `startReclaim`, an attempt that runs `Reclaim`, is left out of the cap, does not write to `failing`, and is skipped by the 20 s check in `Healthy()` (§3.3).
- The end event for a row comes from one function: reason `lost` ends as `failed`, `ttl` and `idle` as `expired`, anything else as `destroyed`. Today `startRowDestroy` and `Reconcile` each have their own copy without `lost`.

### 5.2 Races

| Situation | Result |
|---|---|
| Destroy in flight, row `destroying` | Owned by the row. Not a candidate. |
| The destroy finishes after the sweep listed the container | The ID becomes a candidate. `Reclaim` finds 404 everywhere. No audit event or metric. |
| An evicted member is being destroyed when the sweep finds it | The sweep joins the same attempt. |
| `startInstanceDestroy(X)` while the sweep is deleting X | It joins the sweep attempt. If that fails, X stays in `unrecorded` and the next reaper pass retries it. |
| The sweep is deleting X and someone calls `Destroy(X)` | X has a terminal row or no row. `Destroy` returns before any Docker call (`lifecycle.go:364-369`). |
| A sweep delete ignores cancellation | It keeps its ID but gives its place back after 20 s (§3.6). Health turns false after 4 minutes. Reaping is unaffected. |

### 5.3 Startup and shutdown

**Should `Reconcile` use the V2 path? Yes.** Today one hung `driver.Destroy` keeps the API closed for good (F14). V2 already has what is missing: a timeout, retries, one attempt per sandbox and a health signal. All drivers use the V2 path, so this part is not limited to Docker.

New order in `Reconcile`, still before the API opens. Nothing is changed before step 3, and no sandbox is ended before step 4.

| Step | What happens | If it hangs or fails |
|---|---|---|
| 1 | `driver.List`, limited to 15 s | Startup fails with a clear error. Without the list Arcana cannot know which sandboxes are alive. |
| 2 | Decide per row, as today (`reconcileDecision`), **in memory only** | A database error stops startup, as today |
| 3 | Docker only: restart the egress proxy of each sandbox that step 2 keeps. Rule below. | Rule below |
| 4 | **Write the decisions**, then close unfinished exec records. Interrupted or missing `running` rows, and sandboxes that lost their proxy: `destroying`, reason `lost`. `creating` rows: `failed`, reason `lost`; what they left is then an orphan. `destroying` rows stay as they are, but their open exec records are closed too: an earlier start may have crashed between the two writes. `creating` rows: the exec records first, because nothing looks at a `failed` row again. | A database error stops startup, as today |
| 5 | Start a V2 destroy for every `destroying` row (`startRowDestroy`) and every orphan container (`startInstanceDestroy`). What V2's limit refuses is started in a next round, after every destroy of the round before has ended. If one hangs, the refused ones are `busy` and the reaper starts them. | Never blocks |
| 6 | Wait for all of them together, at most 20 s | **Startup continues.** Unfinished ones are cancelled now; the reaper retries them and reports unhealthy. |
| 7 | `PruneOrphans`: volumes, networks and proxies without an owner | Docker: at most 20 s in total, then startup continues. containerd: at most 60 s; an error stops startup, as today. |

**Proxy rule (step 3).** A cause that all sandboxes share, such as a missing image or a wrong setting, must never end them all.

1. If no kept sandbox has an allowlist network, the step does nothing.
2. Before any proxy is removed, check that the proxy image exists in Docker. If it is missing or the check fails, startup fails with a clear error. No sandbox, proxy or row has been changed.
3. Round 1: restart every proxy once, at most four at once and 20 s each.
4. If any failed, ask Docker whether it still answers, with a limit of 5 s. If it does not, startup fails and no row is changed. The question is a container list, not a ping: the daemon may answer a ping when it can do nothing else. An error and a timeout both count as "does not answer".
5. Round 2: try only the failed ones again, after round 1 has completely finished. If any still fail, ask Docker once more, with the same result.
6. If startup itself was cancelled meanwhile, for example by a signal, stop here and end nothing.
7. Decide only when **all** results are known (`proxyDecision`, a pure function):

| Result | What happens |
|---|---|
| All work | Continue |
| Docker did not answer after round 1 or round 2 | Startup fails. No row is written and no sandbox ends. The error says that Docker stopped answering. |
| Some failed, and Docker answers | Only those sandboxes end, reason `lost` |
| All failed, also when there is only one | Startup fails. No row is written and no sandbox ends. The error names the sandboxes. Their proxies are gone, so they have no network until a later start succeeds; every workspace still exists. |

Two cases remain in which a shared problem can still end some sandboxes, because the check cannot see it:

- Docker fails for a proxy in round 2 and answers again before the last check. It needs a failure in both rounds and a working Docker after each.
- Docker answers, but can no longer start containers, and this begins after at least one proxy has restarted. Examples are a full disk, a broken `runsc`, or the image being removed at that moment. If it was so from the beginning, every proxy fails and no sandbox ends.

**`busy` (step 7).** A sandbox whose destroy had **not succeeded** by the end of step 6 is busy: still running, failed, or not started because V2's limit was reached. `PruneOrphans(ctx, keep, busy)` skips its network, proxy and files completely in both drivers. It is not put into `keep`: for containerd, `keep` restarts the proxy (`containerd/network.go:305`). Its own destroy removes the rest.

**Docker's `PruneOrphans` until PR C.** It keeps its deletes, with three changes. It no longer restarts proxies (step 3 does). One resource that cannot be deleted is logged and skipped, and does not stop the others or startup. The whole call takes at most 20 s: up to four sandboxes at once, 10 s each, so one that hangs does not use up the time of the others. What it skips stays until the **next start**, because there is no sweep yet. **PR C replaces these deletes with one sweep pass**, and the running sweep then retries what is left.

Why this is safe:

- Nothing uses a sandbox whose destroy is still running. Its row is `destroying` or `failed` before the API opens, so no exec is admitted (INV-2).
- A crash at any step loses nothing. `destroying` rows are resumed at the next start, with `lost` still ending as `failed`. A `failed` row's container is an orphan at the next start. A crash in step 3 has only restarted proxies.
- Unfinished deletes count as capacity through the row or `destroys.unrecorded`, as in V2.
- Step 6 uses its own 20 s limit, because the reaper that normally cancels late attempts is not running yet. When it ends, `Reconcile` marks its unfinished attempts as late and cancels them itself, as `cancelLateDestroys` does. The reaper starts only after the startup checks, which can take more than a minute.
- In the normal case nothing changes: healthy deletes finish within the 20 s, so leftovers are gone before the API opens, as today. ESC-20 stays as it is.
- The limits in `Reconcile` use the wall clock (`context.WithTimeout`), as `makePoolRoom` does today. They limit calls, they never decide what is deleted.

**Helm (change C).** The liveness probe would restart a pod that is still starting after about 90 seconds. The chart gets a `startupProbe` on the same address; liveness and readiness begin only after it succeeds. The liveness probe stays as it is. The time it allows is the worst case:

| Part | Seconds |
|---|---|
| Locks, database with migrations, helper (allowance) | 30 |
| Step 1 | 15 |
| Step 3: list networks and check the image | 15 |
| Step 3: ask Docker after each of the two rounds | 10 |
| Step 3: proxies, two rounds of 20 s for every four sandboxes | 40 × ⌈`max_sandboxes` / 4⌉ |
| Step 6 | 20 |
| Step 7 | 20 |
| Startup doctor: 90 s in total, plus 10 s to remove its last test sandbox | 100 |

That is 210 + 40 × ⌈`max_sandboxes` / 4⌉, so 410 seconds with the default of 20. The chart computes it from `config.limits.max_sandboxes`, with `periodSeconds: 10` and `failureThreshold: 21 + 4 × ⌈max_sandboxes / 4⌉`. A healthy start is not slowed down, because the probe succeeds at the first answer.

**If startup fails after step 5** (doctor, bootstrap or listener), destroys may still be running. `serve` therefore registers `stopDestroys` with `defer` before it calls `Reconcile`, so it runs before the driver and the database close. Today only a running server does this.

**Running and shutdown**

- `Reconcile` still finishes before `Maintain` starts (`serve.go:103`, `serve.go:120`). The sweep loop starts inside `Maintain`, so the two never overlap.
- `Maintain` joins the sweep loop on shutdown like its other loops (`maintenance.go:238-240`).
- `Shutdown` runs after `Maintain` has ended, so no sweep can start during it. It cancels remaining creates and waits for them within `shutdown_timeout_seconds`. A create that does not stop is left for the next start. If the database is already closed, its writes fail and nothing is deleted.

### 5.4 One server per `data_dir` (approved)

Claims and pool members live in one process. If two servers shared a `data_dir`, each would see the other's pool members and early creates as orphans. This already happens once at each startup. With a running sweep it would happen every minute.

**Design.** `serve` opens `data_dir/serve.lock` (mode `0600`) and takes an exclusive, non-blocking `flock` **before it opens the database** (F16). It holds the lock until the process ends. It uses only the standard library.

| Point | Answer |
|---|---|
| Crash, `kill -9`, OOM | The kernel releases the lock when the process dies. There is no stale lock and nothing to clean up. The file itself stays and is never deleted, because deleting it would let two servers hold two different files. |
| Error text | `another arcana serve is already using data_dir /var/lib/arcana (lock file /var/lib/arcana/serve.lock). Stop it first, or give this server its own data_dir.` Exit code 1. The file holds the PID and host name of the owner, for the log only. |
| CLI while the server runs | `arcana keys` and `arcana doctor` open the database but do not take this lock, so they work as today. Doctor has its own lock against the sweep (§3.3), which `serve` creates. The other commands use the API. |
| Child processes | Go opens files close-on-exec, so no child keeps the lock. |
| Helm upgrade | The chart has one replica with strategy `Recreate` (`deployment.yaml:10-12`): the old pod ends before the new one starts. If both exist anyway, for example after a forced pod deletion or a manual scale to 2, the lock decides. Both pods run on the same node (`nodeName`) and mount the same `hostPath`, so `flock` works between them. The second pod exits with the error and Kubernetes restarts it until the first has ended. |
| systemd restart | The old process has ended before the new one starts. |

**What the lock does not cover.** A **copy** of `data_dir` has the same installation ID but its own lock file. Two servers started from the original and a copy on the same Docker Engine would delete each other's sandboxes. Network file systems may not support `flock` between machines. Both go into `docs/operations.md`.

### 5.5 Restoring an old database backup

The database is the record of who owns what. After a restore it describes an earlier moment.

| Since the backup | After the restore and the next start |
|---|---|
| A sandbox was created | It has no row, so its container, workspace and network are **deleted** |
| A sandbox ended | Its row says `running` but the container is gone: `failed`, reason `lost` |
| A snapshot was created | Its file has no record and is deleted |
| A snapshot was deleted | The record is back, but the file is gone unless the backup includes it |
| An API key was revoked | **The key is valid again** |
| An API key was created | It no longer works |

This is how startup works today. V4 does not make it worse, as long as the database is replaced while the server is stopped. Replacing it under a running server was never supported. With V4 it would make live sandboxes look unowned within a minute.

Arcana cannot detect this case: an old database looks like a valid one, and a container without a row looks the same as a leak. Refusing to delete unknown containers would bring back the leaks that INV-4 forbids.

**Text for `docs/operations.md`, section Backups:**

> Stop Arcana before you restore a backup, and never replace the database while it runs. A restored database does not know anything that happened after the backup. At the next start Arcana **deletes** sandboxes, workspaces and snapshots that were created since then, because nothing records who owns them. API keys that were revoked since then are valid again, so revoke them once more. If you need a sandbox that is newer than the backup, download its files before you restore.
>
> Never start a second server from a copy of `data_dir` on the same Docker Engine. Both would treat each other's sandboxes as leftovers and delete them.

## 6. Every way the sweep could delete something in use

| # | Danger | Prevented by | Test |
|---|---|---|---|
| 1 | A create starts after owners were read, and its resources appear in the list | Owners are read after the list; R1 | T7 |
| 2 | A member popped from the pool has no row yet | Pop and `claimHandover` in one `ownMu` section | T8 |
| 3 | The owner moves from memory to the database between two reads | Memory is read first, then the database | T9 |
| 4 | A finished fill is not yet in the pool | Adding to the pool and removing the claim is one step | T10 |
| 5 | A create or fill is past its deadline but still running | The claim stays until the driver returns | T3, T10 |
| 6 | The row is `failed` but Docker is still creating | Same claim; a terminal row does not end it | T3 |
| 7 | The create finishes exactly at the deadline | One decision under `ownMu`, then a compare-and-set on the row | T4 |
| 8 | The commit succeeded but returned an error, so a `running` row is treated as failed | `settle` re-reads before anything is destroyed | T5 |
| 9 | A database error is taken for "no row" | Only `sql.ErrNoRows` means absent; anything else deletes nothing | T11 |
| 10 | A Docker list fails or is incomplete | An error stops the pass; a missing entry only means one candidate fewer | T12 |
| 11 | Labels are missing, invalid or belong to another installation | Filter on installation ID, strict ID and name match, labels checked again before deleting | T13, D2 |
| 12 | A live proxy is restarted or removed | The sweep never calls `PruneOrphans` or `startProxy`; a proxy has the same owner as its sandbox | D3 |
| 13 | A sandbox is being destroyed by V2 | Its `destroying` row is the owner | T14 |
| 14 | A snapshot is being restored | The row is already `running` | T15 |
| 15 | An object is replaced between check and delete | Containers and networks are deleted by immutable ID; volumes without force | D1 |
| 16 | A volume or network is used by a container | Volumes: Docker refuses, force is never used. Networks: our own check, because Docker refuses only for a running container | N1 to N5, D1, I3 |
| 29 | A shared proxy problem at startup ends every sandbox | The proxy rule in §5.3 | P1 to P7 |
| 17 | A delete that timed out takes effect later | The ID is never used again | §2.2 |
| 18 | A finished row comes back to life | INV-1: `Step` ignores events in finished states (`core.go:69`) and updates compare the old state | Existing INV-1 tests |
| 19 | An evicted member is put back in the pool while its destroy continues (F4) | V2: it never returns to the pool | `TestPool_FailedEvictionNeverReturnsToThePool` (exists) |
| 20 | A sweep overlaps `Reconcile` | The loop starts only after `Reconcile`. The pass inside `Reconcile` runs after every decision is written | T16, R3 |
| 27 | `arcana doctor` checks the runtime while the server runs (F15) | `doctor.lock` | T20 |
| 28 | At startup, files are removed from under a container whose destroy hangs | Its `destroying` row is the owner; containerd: `busy` skips it | R5 |
| 21 | A second server uses the same `data_dir` | `serve.lock` | T17 |
| 22 | A gate run's resources look like orphans | A standalone gate has its own installation ID; unknown `arcana.*` labels are never deleted | T13 |
| 23 | The clock jumps | No delete decision uses time | By design |
| 24 | A bug or panic loses track of a claim | Release is explicit, so the failure is a leak | Review |
| 26 | The sweep joins or starts an attempt for an ID that gets an owner afterwards | Impossible by §2.2: an ID without an owner never gets one | T8, T9 |
| 25 | An operator restores an old database; live sandboxes have no rows | **Not prevented.** The same happens at every startup today. Documented, see §5.5 | None |

Row 25 and a copied `data_dir` (§5.4) are the known gaps. Both are documented and cannot be detected.

## 7. Tests

### 7.0 What is written first, and what each test proves

INV-4 split into its parts:

| Part | Claim |
|---|---|
| **a** | The 2 minute deadline covers the whole create, waiting included |
| **b** | At the deadline the create is cancelled and the row fails with `create_timeout` |
| **c** | A create keeps its ownership until it has really stopped; if it cannot be stopped, Arcana reports itself unhealthy |
| **d** | While the server runs, nothing stays without an owner for more than 5 minutes |
| **e** | The same at startup |
| **f** | Nothing that has an owner is ever removed: rows, creates, fills, handovers, pool members |
| **g** | Resources of other installations or of unknown kind are left alone |
| **h** | Gate runs have a run ID and a liveness check. **Not built, not part of V4** |

**Group 1: tests that fail on today's main because the bug is there.** They are written and shown failing before any V4 code.

| Test | Fails today because | Proves |
|---|---|---|
| V4a, `TestAudit_V4a_INV4_…` (exists) | A container whose create reply was lost is still there after 6 minutes | d |
| V4b, `TestAudit_V4b_INV4_…` (exists) | A hung create never ends | a, b |
| `TestAudit_V4_Docker_…` (exists, fake Engine) | A volume whose cleanup failed is never removed | d |
| T1, T2 | There is no deadline while waiting for a gate | a |
| T3 | The caller waits forever, and health stays true | b, c |
| T5 | A sandbox whose commit succeeded but reported an error is destroyed; a failed write leaves the row `creating` | c, f |
| T17 | A second server starts | f |
| R1, R2, R4, S1, S2, S3 | One hung or failing call stops startup | e |
| P1 to P7 | A failing proxy stops startup after old proxies were already removed, and there is no second try. P2 fails on main only because the error does not name the sandboxes | e, f |
| N1, N2, N4 | Docker deletes the network of a stopped or created container | f |
| D5, D6 | Nothing removes a container that appears after a failed create | d |
| D7 | The mount has no labels | d |
| I1, I2, I4, I5 | The same leaks on real Docker | d, e |
| I6 | A create has no deadline on real Docker | a, b |

**Group 2: tests against a wrong delete.** Main has no running sweep, so it cannot delete anything wrongly and these tests cannot fail there. To show that they work, they first run in a temporary copy against the simple sweep from the audit (`PruneOrphans` every minute with only database rows in `keep`), where each must fail. If one passes there, it is made stricter before the real sweep is written. The mutations below are the second proof.

| Test | Proves |
|---|---|
| T7, T9 | f: a create or handover that starts or finishes during a pass |
| T8, T10 | f: handover, pool fill and pool members |
| T13, D2 | g |
| T15, I1 | f: snapshot restore; live sandboxes on real Docker |
| T20 | f: `arcana doctor` |
| D3 | f: the proxy of a live sandbox |

**Group 3: tests of the new mechanism itself.** There is nothing on main that they could test, so only the mutations in §7.2 and §7.3 show that they can fail: T4 (b, c), T6 (a; the wait for an eviction already ends after 10 seconds today), T11 and T12 (f), T14 and T18 (d, with stuck deletes), T16 (d), T19 (no change for other drivers), R3 and R7 (e), R5 (e, f), N3 and N5 (d), L1 and L2 (f), H1 (e), D1, D4 and D8 (d, f), I3 (f).

**INV-4 status.** PRD §19 changes from "not met" to **"met for the server on Docker; gate part not built"**, only in PR C, in its last commit, and only after every test above has passed in CI on an earlier commit of that PR. Part h stays open and is named in the INV-4 text.

The mutation column names the change each test must catch. All mutations are made in a temporary copy.

### 7.1 Changes to the existing audit tests

| Test | Change | Why the test is not weaker |
|---|---|---|
| V4a (`audit_violations_test.go:13`) | Call `s.Sweep(ctx)` next to `Reap` and `Watch`. The final check stays. | The sweep is a separate loop. If it ran inside `Reap`, a hung list would stop the reaper and bring V2 back. |
| V4b (`audit_violations_test.go:38`) | Replace the non-blocking `select` with the existing 5 s `waitErr`. Also require `create_timeout` on the row. | As written it checks at once after firing the timers, so a correct fix would fail or pass by chance. |
| V4 Docker (`audit_v4_docker_test.go:21`) | None. It already looks for `Sweep(context.Context) error`. | Not applicable |

### 7.2 Orchestrator: fake driver, injected clock

| # | Test | Mutation it must catch |
|---|---|---|
| T1 | The deadline fires while waiting for `Service.createGate`: 503 error, no row, no claim | Start the timer after the gate |
| T2 | The deadline fires while waiting in the driver's gate: row `create_timeout`, no resources | Start the timer after the driver's gate is taken |
| T3 | The driver ignores cancellation: caller returns, sweep deletes nothing, capacity still counted, health false after 30 s; after release the resource is gone and health is true | Release the claim at the deadline |
| T4 | Result and deadline arrive together, both orders: one outcome, no leak. After the deadline, the driver returns before and after `failRow`: same row, reason and error, and capacity never drops while an instance is left | Drop the `abandon`/`deliver` decision, set `unsettled` later, or remove the claim before `startInstanceDestroy` |
| T5 | The `running` commit succeeds but returns an error: the sandbox survives. A real write failure: row later `failed`, instance gone | Destroy without re-reading the row |
| T6 | A cold create evicts a member whose destroy hangs: the create ends at its deadline and the gate is free. (V2 tests already show that the member is never handed out.) | Wait for the eviction without the deadline |
| T7 | A create starts between list and owner read: untouched | Read owners before listing |
| T8 | Sweep while a handover is paused just before `reserve`: untouched | Pop without a claim |
| T9 | A hook lets the handover finish between the two owner reads: untouched | Read the database first |
| T10 | Sweep during a fill, at the pool insert, and with an abandoned fill: untouched; no second fill starts | Remove the fill claim |
| T11 | A database error at step 4, and at the second check: nothing deleted | Treat any error as "no row" |
| T12 | A list error for each resource type: nothing deleted | Continue after a list error |
| T13 | Undetermined resources are kept, and a normal orphan in the same pass is removed | Delete on an invalid or unknown label |
| T14 | **Four stuck deletes.** Sweep during a V2 destroy: one driver call per sandbox. Four deletes hang and ignore cancellation: after 20 s a fifth leak is removed, an expired sandbox is still destroyed, and no second call starts for the four. At the limit for stuck deletes no new one starts | Keep the place until the call returns; skip the registry; count sweeps in the V2 cap; no limit on stuck deletes |
| T15 | Sweep during a snapshot restore: untouched | Ignore `running` rows |
| T16 | `Maintain` runs and joins the sweep; a hung list does not delay `Reap` | Call `Sweep` from `Reap` |
| T17 | A second `serve` process on the same `data_dir` is refused with the error text and has not touched the database; `arcana keys create` works meanwhile; after `kill -9` of the first, a new one starts | Remove the lock, or take it after the database is opened |
| T18 | Five stuck orphans and one good one: the good one is removed; health stays true at 20 s, is false after 4 minutes, then true, without flipping in between | Stop at the first error, use a fixed order, write to `destroys.failing`, or let `Healthy()` count sweep attempts |
| T19 | A driver without `Sweeper`: no create timer, no sweep, same create calls as before | Enable the deadline for every driver |
| T20 | `doctor.lock` is held: the sweep deletes nothing. After release, a leftover doctor sandbox is removed | Ignore the lock |
| R1 | Startup with one hung destroy and two healthy ones: `Reconcile` returns after 20 s, the healthy ones are gone, the hung row is `destroying` and admits no exec. After the call is released the row is `failed`, reason `lost` | Wait without a limit |
| R2 | Startup with a hung orphan container: `Reconcile` returns, the instance counts as capacity and the reaper removes it later | Call `driver.Destroy` directly |
| R3 | Crash after each step of §5.3, then start again: same end state and reason `lost` | Destroy before the decision is written, or drop the `lost` case from the end event |
| R4 | `driver.List` hangs: startup fails within 15 s with a clear error | Remove the limit |
| R5 | containerd: a sandbox whose destroy hangs at startup gets no new proxy and loses no file or network before the destroy ends. The same if the destroy failed at once or could not start. Cases: its container still exists, and its container is already gone | Put it into `keep`, leave it out of both sets, or count only running destroys as `busy` |
| R7 | Startup fails after `Reconcile` left a destroy running: the attempt is cancelled and has ended before the driver and database close | Remove the `defer` |
| R6 | Replaced by P1 to P7 | None |
| P1 | The proxy image is missing: startup fails with a clear error; every sandbox, proxy, row and workspace is unchanged | Check the image after the first removal, or not at all |
| P2 | Every proxy fails, with three sandboxes and with one: startup fails, the error names them, no row changed, every workspace exists | End the failed ones without looking at the total |
| P3 | One of three fails twice: only that one ends, reason `lost`; the others keep running with a proxy | Fail startup on any error, or write the row before all results are known |
| P4 | One fails once and then works: nothing ends | No second try |
| P5 | Docker stops answering after the first of three proxies restarted, by refusing and by hanging: startup fails, all rows still `running`, every workspace exists. Also on real Docker | No check after round 1 |
| P6 | Docker fails in round 1 and is back for round 2: nothing ends | Retry each one right after its own failure |
| P7 | Docker stops answering in round 2: nothing ends | No check after round 2 |
| N1 | `Destroy` with a created, not started container that appears after the container step: the network stays; the next try removes the container, then the network. Also on real Docker | Skip the check, or list only running containers |
| N2 | The same with a stopped container. Also on real Docker | As N1 |
| N3 | Only a proxy is left: the network is deleted | Count the proxy |
| N4 | The container list fails: nothing is deleted | Treat an error as "none" |
| N5 | A failed create still removes its own network | Use the check there |
| S1 | Docker: a destroy that hangs at startup keeps its network, proxy and volume; others are cleaned; startup continues | Ignore `busy` |
| S2 | Docker: a late container makes Docker refuse the volume delete: logged, the other leftovers are removed, startup continues | Stop at the first error |
| S3 | Docker: one delete hangs: the others are removed and the call ends within its limit | One limit for all, one at a time |
| L1 | Doctor as root and `serve` as UID 1000, in both orders, as real processes | Let doctor create the file |
| L2 | `doctor.lock` exists but `serve` cannot open it: startup fails and names the file | Ignore the error |
| H1 | `check_helm.py`: the startup probe allows 410 s by default and follows `max_sandboxes`; the liveness probe is unchanged | A fixed number |

### 7.3 Docker driver: fake Engine

| # | Test | Mutation it must catch |
|---|---|---|
| D1 | `Reclaim` deletes containers and networks by ID and volumes without force; the order is container, proxy, network, volume; a failed step stops the rest | Delete by name, use force, or change the order |
| D2 | The label changes between list and inspect, or belongs to another installation or sandbox: no delete | Skip the label check in `Reclaim` |
| D3 | A sweep with a healthy allowlist sandbox sends **no** write request for its proxy or network | Call `PruneOrphans` from the sweep |
| D4 | `allow` is called before each delete, and refusing at step *n* leaves steps *n* and later untouched | Check only once |
| D5 | `ContainerCreate` succeeds but returns 500: container and volume are gone after one pass | List volumes only |
| D6 | The container appears after the cancelled create, between two passes: removed by the second | Remember IDs already swept |
| D7 | The mount carries our volume labels | Remove `VolumeOptions.Labels` |
| D8 | A 404 at each step counts as success; more than 1000 objects does not stop the pass | Remove the 404 handling, or reuse `List` |

The fake Engine needs network create and inspect, container names in its list, object IDs that differ from names, and controls to delay or drop a reply.

### 7.4 Real Docker with `runsc`

These use a small proxy on a Unix socket in front of Docker that can delay, drop or fail single requests. The host's daemon is never paused.

| # | Test |
|---|---|
| I1 | Leak a volume, a network, a proxy and a container, then sweep. All are gone. A live sandbox, a pool member, an allowlist sandbox's egress and a create in progress all still work. |
| I2 | Cancel a create while the daemon is working, and remove the volume. The late container and the recreated volume are both labelled and both removed. This tests the [A] in F7 and §3.5. |
| I3 | Try to delete a volume and a network in use: Docker refuses. A stopped and a created container: Docker would delete the network, our check keeps it. |
| I4 | Drop the `ContainerCreate` reply. Nothing is left after the sweep. |
| I5 | Kill the server in the middle of a create, restart it, and let the daemon finish late. Nothing is left. |
| I6 | Hold a request past a shortened deadline. The row is `create_timeout`, and the cancellation happens before any cleanup. |

I1 to I6 run in the CI job `security`, which has Docker and `runsc`.

The escape suite is not changed. ESC-20 already covers orphans at startup.

### 7.5 Quint

The current fixed model has gaps that hide the risks this design depends on:

| Gap in `q4_resource_ownership_fixed.qnt` | Change | Mutation it must catch |
|---|---|---|
| The owner check is one step (`:355-373`) | Split into `checkMemory`, then `checkDb` | Swap the two |
| `createFinishRunning` and `poolHandoverCommit` change the database and release the claim together (`:135-155`, `:314-333`) | Two steps: write the row, then release | Release first |
| Handover goes straight to `running` (`:317`) | Add the `creating` step | Pop without a claim |
| The row fails only when the create stops (`:269-275`) | Fail the row at the deadline and keep the claim | Release at the deadline |
| `sweepDelete` removes everything in one step with no second check (`:375-380`) | One delete per resource, each with a check | Not needed for safety by §2.2; keep it as a check that the claim holds |
| Nothing appears after a create has stopped | Add `dockerLateAppear` | A sweep that runs only once |
| No eviction, no V2 destroy attempt, no `destroying` step | Add them | Return an evicted member to the pool |
| The clock stops while work is due (`:395-411`), so the deadline properties hold even without a sweep | Let time pass freely, and state the assumption "one clean pass per tick" as a switch | Turn the switch off: the property **must** fail |

After the last change, the audit's label "assumed by the clock rule, not verified" can be replaced with "holds within bounds, assuming one clean pass per minute". Go tests remain the evidence that the pass really runs.

A new safety property, `unowned_is_permanent`, states §2.2 directly: an ID with resources and no owner never becomes owned.

## 8. Alternatives and open questions

### 8.1 Alternatives rejected

| Alternative | Why not |
|---|---|
| Call `PruneOrphans` every minute | §3.1 |
| Delete only resources older than some age | INV-4 forbids relying on a grace period alone. It would also delete a stuck but live create. |
| Hold `createGate` during the whole sweep | A stuck delete would block every create. |
| Store pool members and claims in SQLite | PRD §11 says pool members are not stored. It needs a migration and gives nothing after a crash, when all of them are dead anyway. |
| Keep the row `creating` until the Docker call stops | The caller sees an unexplained state, and PRD INV-4 says the row fails at the deadline. |
| Use Docker events instead of listing | Events can be missed during a reconnect, so a full list would still be needed. |
| Refuse new cold creates at once while one is stuck | A possible later improvement. It needs its own recovery rule. |

### 8.2 Decided by the owner

| Topic | Decision |
|---|---|
| INV-4 | "met for the server on Docker; gate part not built", only in PR C, after its tests pass in CI |
| Data folder lock | Yes |
| Does the 2 minute limit include extracting a snapshot? (Q2) | No |
| Does an undetermined resource make the server unhealthy? (Q4) | No, log it at WARN |
| A create that times out at the first gate has no row (Q6) | Acceptable |
| FR-LC-8 and NFR-REL-1 change (Q7) | Yes, see below |
| A proxy that cannot be restarted ends only its sandbox (Q8) | Yes, but only with the proxy rule in §5.3 |
| Networks of stopped or created containers | Arcana checks itself (§3.4) |

**PRD text in PR A.** It must match what PR A does: only *destroys* continue in the background. Volumes, networks and proxies that could not be removed wait for the next start until PR C.

- **FR-LC-8:** the first paragraph stays: startup still lists and removes everything labelled `arcana.managed=true` without an owner, pool members included. In the second, the part about reason `lost` becomes: "Interrupted creates, missing or stopped containers and sandboxes with unfinished exec records fail closed with reason `lost`. Startup waits at most 20 seconds for their cleanup; destroys that take longer continue in the background. Other leftovers that cannot be removed are logged and tried again at the next start."
- **NFR-REL-1:** "After a restart Arcana removes orphaned containers, volumes and networks (FR-LC-8). Startup waits at most 20 seconds for destroys, and the rest continues in the background. Other leftovers that cannot be removed are logged and tried again at the next start."

PR C changes the last sentence of both: the running sweep retries them.

### 8.3 Dependencies, schema and API

- No new dependency.
- No migration.
- No change to the OpenAPI file. `end_reason` is a free string (`api/openapi.yaml:664-666`).
- No new configuration key.
- No security default is loosened.

### 8.4 Not verified

- The [A]s were measured on one Docker version only (§8.4.1). I2 and I3 check them in CI.
- The proxy image is assumed to declare no volumes. An anonymous volume would have no labels, and the sweep could not see it.
- No V4 code exists, so no V4 test was run.

### 8.4.1 Measured on real Docker

Docker Engine 29.8.1 (API 1.56), Linux 6.8.0, `runsc`, with a throwaway script on 2026-12-16.

| Assumption | Result |
|---|---|
| A volume that a container create brings back gets the labels of the mount | **Right.** With mount labels the volume has them; without them it has no labels. An existing volume keeps its own labels. |
| Docker refuses to delete a volume in use | **Right** for a running, a stopped and a created container (409). It is allowed once the container is gone. |
| Docker refuses to delete a network in use | **Partly wrong.** Refused only while a container on it is running (403). **Allowed** if the container is stopped or created but not started. That container then cannot start, because its network is missing. |
| A container can still appear after a cancelled create | **Right.** In 120 cancelled creates, 72 containers appeared after the call had returned, up to 52 ms later. |
| The volume comes back after a cancelled create (F7) | Not seen in 300 further tries, 108 of them cancelled in time. When the container appeared, Docker had refused to delete the volume (75 of 75). The case needs the delete to land before the daemon looks the volume up; the first row shows what happens then. |

The design relied on the third row as a second protection for networks. Arcana now checks this itself (§3.4).

### 8.5 Three PRs

Each PR leaves main correct on its own.

| PR | Contents | Tests |
|---|---|---|
| **A** | `serve.lock`, `doctor.lock`, `Reconcile` on the V2 path, proxy rule, `busy`, network check in `Destroy` and startup cleanup, Helm startup probe | T17, T20 (only the lock), R1 to R5, R7, P1 to P7, N1 to N5, S1 to S3, L1, L2, H1 |
| **B** | Claims, `settle`, create deadline, health for a create that does not stop, and a small capability that opts a driver in to the deadline (Docker and `faultDriver`). `Sweeper` replaces that capability in PR C | T1 to T6, V4b, without their sweep parts |
| **C** | Shared delete function, `Sweeper`, sweep loop, health, volume labels on the mount, Quint model | T7 to T16, T18, T19, the sweep parts of T3, T5 and T20, V4a, V4 Docker, D1 to D8, I1 to I6 |

What is still missing in between:

- **After PR A:** `serve` creates `doctor.lock` and keeps the file open, without locking it. Nothing uses it for a delete yet. A volume, network or proxy that startup could not remove stays until the next start. A container that appears late while the server runs stays until the next start, as today.
- **Built in PR B, different from the text above:** the marker is `runtime.BoundedCreator`, and it also switches `settle` on. `abandon` only records the time: both sides pass `create_timeout` to `settle` themselves. Failed writes are retried by the reaper, because there is no sweep yet. At shutdown Arcana first requests its destroys, then waits for creates, so a create that hangs does not use up the time of the destroys. One test on real Docker that holds a create past its deadline (the first half of I6) is already part of PR B.
- **After PR B:** a create cancelled at its deadline can still leave a late container until the next start, as today. Its row is `failed`, so nobody uses it, but it holds memory and is **not** counted as capacity once the driver call has returned. PR C fixes this.
- **INV-4 stays "not met"** until the last commit of PR C.
- **Built in PR C, different from the text above:**
  - Running and pending V2 destroys count as owners. The sweep leaves them alone instead of joining them.
  - If one resource of a sandbox has unexpected labels, the whole sandbox ID is left out, not only that resource.
  - The owner is looked up per ID, not with one read of all rows. Each ID is still read from memory first.
  - The limits of the lists use the wall clock and live in the driver.
  - Claims that could not be settled are retried only by the reaper, as in PR B.
  - The metric for leftovers is fed by the audit event. The `OnOrphan` hook is gone.
  - `Destroy` also deletes containers and networks by ID, because it shares the delete function.
  - Step 5 of startup follows the rules of the sweep (doctor.lock, unexpected labels) for Docker only.

Within each PR: the group 1 tests first, shown failing on main.
