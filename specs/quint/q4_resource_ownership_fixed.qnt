// Q4 (as built): who owns a sandbox ID, the create deadline and the running sweep (INV-4).
// Go: internal/orchestrator/{claims,deadline,pool,destroy,sweep}.go and internal/runtime/docker/remove.go.
//
// What the model keeps from the code, each as its own step, so that everything can happen in between:
// - Ownership moves claim -> database, pool -> claim, claim -> pool, pool -> destroy, claim -> destroy.
//   Writing the row and releasing the claim are two steps.
// - At the deadline the row fails, and the claim stays until the driver has returned.
// - The sweep lists, reads memory, reads the database, and reads both again before every single delete.
//   It deletes one resource at a time: container, proxy, network, volume.
// - A container can appear after its create has ended (dockerLateAppear).
// - Evictions, destroys of rows, a failed delete and a crash of the server.
//
// Resources are a count: 0 none, 1 volume, 2 +network, 3 +proxy, 4 +container, which is the order in
// which they are created. Deletes go the other way.
//
// Time: 1 tick = 60 s, CREATE_DEADLINE = 2, ORPHAN_DEADLINE = 5. Time passes freely except for two
// assumptions, each with its own switch:
// - CLEAN_PASS_PER_TICK: between two ticks one pass started and removed everything it found.
// - TIMERS_FIRE: a create does not stay past its deadline without being given up.
// With a switch off, the matching deadline property must fail. Go tests show that passes really run.
//
// The M_ constants are mutations. All are false here. With any one of them true, the named property must
// fail, except for M_NO_CONFIRM: the second check only protects against a bug in the ownership rules.
module q4_resource_ownership_fixed {
  pure val CLEAN_PASS_PER_TICK = true
  pure val TIMERS_FIRE = true

  pure val M_DATABASE_FIRST = false      // inv4_sweep_never_deletes_owned
  pure val M_OWNERS_BEFORE_LIST = false  // inv4_sweep_never_deletes_owned
  pure val M_RELEASE_BEFORE_ROW = false  // unowned_is_permanent
  pure val M_POP_WITHOUT_CLAIM = false   // unowned_is_permanent
  pure val M_RELEASE_AT_DEADLINE = false // inv4_sweep_never_deletes_owned or unowned_is_permanent
  pure val M_EVICTED_TO_POOL = false     // pool_members_exist
  pure val M_SWEEP_ONCE = false          // inv4_no_unowned_past_deadline
  pure val M_NO_CONFIRM = false          // nothing

  pure val S = Set("s1", "p1")
  pure val CREATE_DEADLINE = 2
  pure val ORPHAN_DEADLINE = 5
  pure val MAX_CLOCK = 8

  type State = {
    clock: int,
    // "none" | "creating" | "running" | "destroying" | "ended"
    row: str -> str,
    // "none" | "waiting" | "driver" | "abandoned" | "created" | "failed" | "handover" | "over"
    stage: str -> str,
    fill: Set[str],
    startedAt: str -> int,
    deaf: Set[str], // their driver call ignores its cancellation
    claims: Set[str],
    pool: Set[str],
    destroys: Set[str], // running or pending destroys of V2
    res: str -> int,
    late: Set[str], // Docker may still finish a container for them
    unownedSince: str -> int,
    healthy: bool,
    // "idle" | "listed" | "memory" | "ready"
    sweep: str,
    found: Set[str],
    target: str, // the sandbox of the next delete, or ""
    confirm: str, // "first" | "second" | "delete"
    cleanPass: bool, // a pass that started after the last tick has removed all it found
    failedPass: bool,
    passes: int,
  }

  var st: State
  // Ghosts: what the sweep deleted although it had an owner, what had no owner while it had resources,
  // and whether such a sandbox ever got an owner again.
  var deletedOwned: Set[str]
  var everUnowned: Set[str]
  var regained: bool
  var lastAction: str

  pure def inMemory(x: State, s: str): bool =
    x.claims.contains(s) or x.pool.contains(s) or x.destroys.contains(s)

  pure def inDatabase(x: State, s: str): bool =
    Set("creating", "running", "destroying").contains(x.row.get(s))

  pure def owned(x: State, s: str): bool = inMemory(x, s) or inDatabase(x, s)

  // Every action ends here, so the ghosts see every state.
  action advance(after: State, name: str): bool = all {
    st' = { ...after, unownedSince: S.mapBy(s =>
      if (after.res.get(s) == 0 or owned(after, s)) -1
      else if (st.unownedSince.get(s) == -1) after.clock
      else st.unownedSince.get(s)) },
    everUnowned' = everUnowned.union(S.filter(s => after.res.get(s) > 0 and not(owned(after, s)))),
    regained' = (regained or everUnowned.exists(s => owned(after, s))),
    lastAction' = name,
  }

  action init = all {
    nondet deaf = Set(Set(), Set("s1")).oneOf()
    st' = {
      clock: 0,
      row: Map("s1" -> "none", "p1" -> "none"),
      stage: Map("s1" -> "none", "p1" -> "over"),
      fill: Set(),
      startedAt: Map("s1" -> 0, "p1" -> 0),
      deaf: deaf,
      claims: Set(),
      pool: Set("p1"),
      destroys: Set(),
      res: Map("s1" -> 0, "p1" -> 4),
      late: Set(),
      unownedSince: Map("s1" -> -1, "p1" -> -1),
      healthy: true,
      sweep: "idle",
      found: Set(),
      target: "",
      confirm: "first",
      cleanPass: false,
      failedPass: false,
      passes: 0,
    },
    deletedOwned' = Set(),
    everUnowned' = Set(),
    regained' = false,
    lastAction' = "init",
  }

  // --- Creates, fills and handovers -------------------------------------------------------------

  action createStart(s: str, fill: bool): bool = all {
    st.stage.get(s) == "none", // an ID is used once
    advance({ ...st,
      claims: st.claims.union(Set(s)),
      stage: st.stage.set(s, if (fill) "driver" else "waiting"),
      fill: if (fill) st.fill.union(Set(s)) else st.fill,
      startedAt: st.startedAt.set(s, st.clock) }, "createStart"),
  }

  // reserve: the creating row. A handover goes straight on to running.
  action reserve(s: str): bool = all {
    st.stage.get(s) == "waiting" or st.stage.get(s) == "handover",
    st.row.get(s) == "none",
    advance({ ...st,
      row: st.row.set(s, "creating"),
      stage: st.stage.set(s, if (st.stage.get(s) == "handover") "created" else "driver") }, "reserve"),
  }

  action dockerCreatesNext(s: str): bool = all {
    st.stage.get(s) == "driver" or st.stage.get(s) == "abandoned",
    st.res.get(s) < 4,
    advance({ ...st, res: st.res.set(s, st.res.get(s) + 1) }, "dockerCreatesNext"),
  }

  action driverReturns(s: str, ok: bool, late: bool): bool = all {
    st.stage.get(s) == "driver",
    ok implies (st.res.get(s) == 4 and not(late)),
    advance({ ...st,
      stage: st.stage.set(s, if (ok) "created" else "failed"),
      late: if (late) st.late.union(Set(s)) else st.late }, "driverReturns"),
  }

  // A create that succeeded: the row first, then the claim.
  action recordRunning(s: str): bool = all {
    st.stage.get(s) == "created",
    st.row.get(s) == "creating",
    st.claims.contains(s) or M_RELEASE_BEFORE_ROW or M_POP_WITHOUT_CLAIM,
    advance({ ...st, row: st.row.set(s, "running") }, "recordRunning"),
  }

  action releaseAfterRunning(s: str): bool = all {
    st.stage.get(s) == "created",
    st.row.get(s) == "running" or st.row.get(s) == "destroying" or st.row.get(s) == "ended",
    st.claims.contains(s),
    advance({ ...st, claims: st.claims.exclude(Set(s)), stage: st.stage.set(s, "over") }, "releaseAfterRunning"),
  }

  // A fill that succeeded: claim -> pool in one step.
  action fillDone(s: str): bool = all {
    st.stage.get(s) == "created",
    st.fill.contains(s),
    st.row.get(s) == "none",
    advance({ ...st,
      claims: st.claims.exclude(Set(s)),
      pool: st.pool.union(Set(s)),
      stage: st.stage.set(s, "over"),
      fill: st.fill.exclude(Set(s)) }, "fillDone"),
  }

  // A create that failed: the row first, then the claim.
  action recordFailed(s: str): bool = all {
    st.stage.get(s) == "failed",
    st.row.get(s) == "creating",
    advance({ ...st, row: st.row.set(s, "ended") }, "recordFailed"),
  }

  action releaseAfterFailed(s: str): bool = all {
    st.stage.get(s) == "failed",
    st.row.get(s) == "ended" or st.row.get(s) == "none",
    st.claims.contains(s),
    advance({ ...st, claims: st.claims.exclude(Set(s)), stage: st.stage.set(s, "over") }, "releaseAfterFailed"),
  }

  // At the deadline the caller leaves and the row fails. The claim stays with the driver call.
  action deadline(s: str): bool = all {
    st.stage.get(s) == "waiting" or st.stage.get(s) == "driver",
    st.clock - st.startedAt.get(s) >= CREATE_DEADLINE,
    val called = st.stage.get(s) == "driver"
    advance({ ...st,
      row: if (st.row.get(s) == "creating") st.row.set(s, "ended") else st.row,
      stage: st.stage.set(s, if (called) "abandoned" else "failed"),
      claims: if (M_RELEASE_AT_DEADLINE) st.claims.exclude(Set(s)) else st.claims,
      healthy: st.healthy and not(called and st.deaf.contains(s)) }, "deadline"),
  }

  // The abandoned call returns. An instance goes to a destroy in the same step as the claim ends.
  action abandonedReturns(s: str, ok: bool, late: bool): bool = all {
    st.stage.get(s) == "abandoned",
    not(st.deaf.contains(s)),
    ok implies (st.res.get(s) == 4 and not(late)),
    advance({ ...st,
      stage: st.stage.set(s, "over"),
      claims: st.claims.exclude(Set(s)),
      destroys: if (ok) st.destroys.union(Set(s)) else st.destroys,
      late: if (late) st.late.union(Set(s)) else st.late }, "abandonedReturns"),
  }

  // Docker finishes a create that ended long ago: the container is back, and its volume with it.
  action dockerLateAppear(s: str): bool = all {
    st.late.contains(s),
    st.stage.get(s) == "over",
    advance({ ...st, res: st.res.set(s, 4), late: st.late.exclude(Set(s)) }, "dockerLateAppear"),
  }

  // Pool -> claim in one step.
  action handoverStart(s: str): bool = all {
    st.pool.contains(s),
    advance({ ...st,
      pool: st.pool.exclude(Set(s)),
      claims: if (M_POP_WITHOUT_CLAIM) st.claims else st.claims.union(Set(s)),
      stage: st.stage.set(s, "handover"),
      startedAt: st.startedAt.set(s, st.clock) }, "handoverStart"),
  }

  // A handover that is refused: claim -> destroy in one step.
  action handoverRefused(s: str): bool = all {
    st.stage.get(s) == "handover",
    st.row.get(s) == "none",
    st.claims.contains(s),
    advance({ ...st,
      claims: st.claims.exclude(Set(s)),
      destroys: st.destroys.union(Set(s)),
      stage: st.stage.set(s, "over") }, "handoverRefused"),
  }

  action mutantReleaseBeforeRow(s: str): bool = all {
    M_RELEASE_BEFORE_ROW,
    st.stage.get(s) == "handover",
    advance({ ...st, claims: st.claims.exclude(Set(s)) }, "mutantReleaseBeforeRow"),
  }

  // --- Destroys (V2) ----------------------------------------------------------------------------

  // Pool -> destroy in one step.
  action evict(s: str): bool = all {
    st.pool.contains(s),
    advance({ ...st, pool: st.pool.exclude(Set(s)), destroys: st.destroys.union(Set(s)) }, "evict"),
  }

  action requestDestroy(s: str): bool = all {
    st.row.get(s) == "running",
    advance({ ...st, row: st.row.set(s, "destroying"), destroys: st.destroys.union(Set(s)) }, "requestDestroy"),
  }

  action destroyDeletes(s: str): bool = all {
    st.destroys.contains(s),
    st.res.get(s) > 0,
    advance({ ...st, res: st.res.set(s, st.res.get(s) - 1) }, "destroyDeletes"),
  }

  action destroyRecords(s: str): bool = all {
    st.destroys.contains(s),
    st.res.get(s) == 0,
    advance({ ...st,
      row: if (st.row.get(s) == "destroying") st.row.set(s, "ended") else st.row,
      destroys: st.destroys.exclude(Set(s)) }, "destroyRecords"),
  }

  action mutantEvictedToPool(s: str): bool = all {
    M_EVICTED_TO_POOL,
    st.destroys.contains(s),
    st.row.get(s) == "none",
    advance({ ...st, pool: st.pool.union(Set(s)) }, "mutantEvictedToPool"),
  }

  // A crash loses everything in memory. Reconcile ends creating rows and resumes destroying ones.
  action crash: bool = all {
    st.clock > 0,
    st.claims.union(st.pool).union(st.destroys) != Set(),
    advance({ ...st,
      claims: Set(),
      pool: Set(),
      fill: Set(),
      destroys: S.filter(s => st.row.get(s) == "destroying"),
      row: S.mapBy(s => if (st.row.get(s) == "creating") "ended" else st.row.get(s)),
      late: st.late.union(S.filter(s => st.stage.get(s) == "driver" or st.stage.get(s) == "abandoned")),
      stage: S.mapBy(s => if (st.stage.get(s) == "none") "none" else "over"),
      healthy: true,
      sweep: "idle", found: Set(), target: "", confirm: "first", cleanPass: false }, "crash"),
  }

  // --- The sweep --------------------------------------------------------------------------------

  pure def unownedBy(x: State, ids: Set[str], database: bool): Set[str] =
    ids.filter(s => not(if (database) inDatabase(x, s) else inMemory(x, s)))

  action sweepList: bool = all {
    st.sweep == "idle",
    not(M_SWEEP_ONCE and st.passes > 0),
    val listed = S.filter(s => st.res.get(s) > 0)
    advance({ ...st,
      sweep: "listed",
      // The mutant keeps the owners of this moment and lists only after that.
      found: if (M_OWNERS_BEFORE_LIST) S.filter(s => not(owned(st, s))) else listed,
      failedPass: false }, "sweepList"),
  }

  action sweepReadsFirst: bool = all {
    st.sweep == "listed",
    advance({ ...st,
      sweep: "memory",
      found: if (M_OWNERS_BEFORE_LIST) st.found.filter(s => st.res.get(s) > 0)
        else unownedBy(st, st.found, M_DATABASE_FIRST) }, "sweepReadsFirst"),
  }

  action sweepReadsSecond: bool = all {
    st.sweep == "memory",
    advance({ ...st,
      sweep: "ready",
      found: if (M_OWNERS_BEFORE_LIST) st.found else unownedBy(st, st.found, not(M_DATABASE_FIRST)) }, "sweepReadsSecond"),
  }

  action sweepPicks(s: str): bool = all {
    st.sweep == "ready",
    st.target == "",
    st.found.contains(s),
    st.res.get(s) > 0,
    advance({ ...st,
      target: s,
      confirm: if (M_NO_CONFIRM or M_OWNERS_BEFORE_LIST or M_DATABASE_FIRST) "delete" else "first" }, "sweepPicks"),
  }

  // The two reads immediately before a delete. An owner ends the work on this sandbox.
  action sweepConfirms: bool = all {
    st.sweep == "ready",
    st.target != "",
    st.confirm != "delete",
    val has = if (st.confirm == "first") inMemory(st, st.target) else inDatabase(st, st.target)
    advance(
      if (has) { ...st, target: "", confirm: "first", found: st.found.exclude(Set(st.target)), failedPass: true }
      else { ...st, confirm: if (st.confirm == "first") "second" else "delete" }, "sweepConfirms"),
  }

  action sweepDeletes(ok: bool): bool = all {
    st.sweep == "ready",
    st.target != "",
    st.confirm == "delete",
    deletedOwned' = if (ok and owned(st, st.target)) deletedOwned.union(Set(st.target)) else deletedOwned,
    advance(
      if (ok) { ...st, res: st.res.set(st.target, if (st.res.get(st.target) > 0) st.res.get(st.target) - 1 else 0), target: "", confirm: "first" }
      else { ...st, target: "", confirm: "first", found: st.found.exclude(Set(st.target)), failedPass: true }, "sweepDeletes"),
  }

  action sweepEnds: bool = all {
    st.sweep == "ready",
    st.target == "",
    st.found.forall(s => st.res.get(s) == 0),
    advance({ ...st, sweep: "idle", found: Set(), cleanPass: not(st.failedPass), passes: if (st.passes == 0) 1 else st.passes }, "sweepEnds"),
  }

  // --- Time ------------------------------------------------------------------------------------

  pure def pastDeadline(x: State, s: str): bool =
    (x.stage.get(s) == "waiting" or x.stage.get(s) == "driver") and x.clock - x.startedAt.get(s) >= CREATE_DEADLINE

  action tick: bool = all {
    st.clock < MAX_CLOCK,
    not(CLEAN_PASS_PER_TICK) or (st.cleanPass and st.sweep == "idle") or (M_SWEEP_ONCE and st.passes > 0),
    not(TIMERS_FIRE) or not(S.exists(s => pastDeadline(st, s))),
    advance({ ...st, clock: st.clock + 1, cleanPass: false }, "tick"),
  }

  action step = any {
    all {
      deletedOwned' = deletedOwned,
      any {
        nondet s = S.oneOf()
        nondet ok = Set(false, true).oneOf()
        nondet late = Set(false, true).oneOf()
        any {
          createStart(s, ok),
          reserve(s),
          dockerCreatesNext(s),
          driverReturns(s, ok, late),
          recordRunning(s),
          releaseAfterRunning(s),
          fillDone(s),
          recordFailed(s),
          releaseAfterFailed(s),
          deadline(s),
          abandonedReturns(s, ok, late),
          dockerLateAppear(s),
          handoverStart(s),
          handoverRefused(s),
          evict(s),
          requestDestroy(s),
          destroyDeletes(s),
          destroyRecords(s),
          mutantReleaseBeforeRow(s),
          mutantEvictedToPool(s),
        },
        sweepList,
        nondet s = (if (st.found == Set()) S else st.found).oneOf()
        sweepPicks(s),
        sweepReadsFirst,
        sweepReadsSecond,
        sweepConfirms,
        sweepEnds,
        crash,
        tick,
        advance(st, "nothing"), // a random choice that is not possible does not end the trace
      },
    },
    nondet ok = Set(false, true).oneOf()
    sweepDeletes(ok),
  }

  // --- Properties ------------------------------------------------------------------------------

  val inv4_sweep_never_deletes_owned = deletedOwned == Set()

  // The rule that makes the sweep safe: what has no owner never gets one again.
  val unowned_is_permanent = not(regained)

  // A pool member is complete: nobody has begun to remove it.
  val pool_members_exist = st.pool.forall(s => st.res.get(s) == 4)

  // A running sandbox has all its resources.
  val running_sandboxes_exist = S.forall(s => st.row.get(s) == "running" implies st.res.get(s) == 4)

  val inv4_no_unowned_past_deadline = S.forall(s =>
    st.unownedSince.get(s) == -1 or st.clock - st.unownedSince.get(s) <= ORPHAN_DEADLINE)

  // Past the deadline no caller waits and no row is creating. A call that cannot be stopped is unhealthy.
  val inv4_create_deadline = S.forall(s => and {
    (st.stage.get(s) == "waiting" or st.stage.get(s) == "driver") implies st.clock - st.startedAt.get(s) <= CREATE_DEADLINE,
    st.stage.get(s) == "abandoned" implies (st.row.get(s) != "creating" and (st.deaf.contains(s) implies not(st.healthy))),
  })

  val safety = and {
    inv4_sweep_never_deletes_owned,
    unowned_is_permanent,
    pool_members_exist,
    running_sandboxes_exist,
    inv4_no_unowned_past_deadline,
    inv4_create_deadline,
  }

  // Reachable, so the properties are not true only because nothing happens.
  val witness_late_container_removed =
    st.row.get("s1") == "ended" and st.clock >= CREATE_DEADLINE and everUnowned.contains("s1") and st.res.get("s1") == 0
  val witness_handover_beside_sweep = st.row.get("p1") == "running" and st.sweep != "idle"
}
