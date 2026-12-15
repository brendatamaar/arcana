// Q4 (smallest fix): Resource ownership with 2m create deadline, atomic pool handover
// tracking, and split running orphan sweep (list -> checkOwner -> delete) (INV-4).
//
// Smallest design change:
// 1. Track every active create & pool handover in activeCreates from BEFORE acquirePool /
//    driver.Create until the create goroutine has actually stopped.
// 2. Enforce CREATE_DEADLINE (2m = 2 ticks) over the entire create (including createGate wait):
//    when exceeded, cancel create; once stopped, fail row with create_timeout and release ownership.
//    If create cannot be stopped, keep ownership and report healthy=false.
// 3. Periodic running sweep split into 3 interleavable steps:
//    - sweepList: snapshots sandboxes with existing Docker resources.
//    - sweepCheckOwner: checks DB (running/destroying/creating) + activeCreates + inPool.
//    - sweepDelete: removes resources for sandboxes confirmed unowned.
//
// Resources per sandbox are encoded as resCount (0=none, 1=volume, 2=+network, 3=+proxy, 4=+container)
// matching Docker driver's sequential creation order (docker.go:284-337), avoiding nested sets-in-maps
// for Apalache/Z3 tractability.
//
// Time scaling (exact PRD ratio 120s : 300s = 2 : 5):
// - 1 tick = 60s; CREATE_DEADLINE = 2 ticks; ORPHAN_DEADLINE = 5 ticks.
//
// Clock assumption (no fairness required):
// - tick is blocked when a create hit CREATE_DEADLINE and is not yet cancelled/stopped (for
//   cancellable creates), or when a sweep step is due for an unowned resource.
module q4_resource_ownership_fixed {
  pure val S = Set("s1", "p1")
  pure val CREATE_DEADLINE = 2
  pure val ORPHAN_DEADLINE = 5
  pure val MAX_CLOCK = 9

  type ActionParams = { sbx: str, resCount: int, arg: str }

  var clock: int
  var dbPhase: str -> str
  // createStage: "none" | "reserved" | "creating_res" | "cancelling" | "stopped"
  var createStage: str -> str
  var createStartedAt: str -> int
  var createUncancellable: str -> bool
  var activeCreates: Set[str]
  var inPool: Set[str]
  // 0=none, 1=volume, 2=+network, 3=+proxy, 4=+container
  var resCount: str -> int
  var ownerEndedAt: str -> int
  var sweepStage: str
  var sweepListed: Set[str]
  var sweepToDelete: Set[str]
  var sweepDeletedOwned: Set[str]
  var healthy: bool
  var lastAction: str
  var lastParams: ActionParams

  pure def isOwned(
    s: str,
    phase: str -> str,
    active: Set[str],
    pool: Set[str]
  ): bool =
    phase.get(s) == "running" or
    phase.get(s) == "destroying" or
    phase.get(s) == "creating" or
    active.contains(s) or
    pool.contains(s)

  action init = all {
    nondet uncanc = Set(false, true).oneOf()
    all {
      clock' = 0,
      dbPhase' = Map("s1" -> "none", "p1" -> "none"),
      createStage' = Map("s1" -> "none", "p1" -> "none"),
      createStartedAt' = Map("s1" -> -1, "p1" -> -1),
      createUncancellable' = Map("s1" -> uncanc, "p1" -> false),
      activeCreates' = Set(),
      inPool' = Set("p1"),
      resCount' = Map("s1" -> 0, "p1" -> 4),
      ownerEndedAt' = Map("s1" -> -1, "p1" -> -1),
      sweepStage' = "idle",
      sweepListed' = Set(),
      sweepToDelete' = Set(),
      sweepDeletedOwned' = Set(),
      healthy' = true,
      lastAction' = "init",
      lastParams' = { sbx: "", resCount: 0, arg: "" },
    }
  }

  action createStart(s: str): bool = all {
    dbPhase.get(s) == "none",
    createStage.get(s) == "none",
    resCount.get(s) == 0,
    not(inPool.contains(s)),
    not(activeCreates.contains(s)),
    dbPhase' = dbPhase.set(s, "creating"),
    createStage' = createStage.set(s, "reserved"),
    createStartedAt' = createStartedAt.set(s, clock),
    activeCreates' = activeCreates.union(Set(s)),
    clock' = clock,
    createUncancellable' = createUncancellable,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "createStart",
    lastParams' = { sbx: s, resCount: resCount.get(s), arg: "" },
  }

  action createNextDockerResource(s: str): bool = {
    val nextN = resCount.get(s) + 1
    all {
      createStage.get(s) == "reserved" or createStage.get(s) == "creating_res",
      resCount.get(s) < 4,
      createStage' = createStage.set(s, "creating_res"),
      resCount' = resCount.set(s, nextN),
      clock' = clock,
      dbPhase' = dbPhase,
      createStartedAt' = createStartedAt,
      createUncancellable' = createUncancellable,
      activeCreates' = activeCreates,
      inPool' = inPool,
      ownerEndedAt' = ownerEndedAt,
      sweepStage' = sweepStage,
      sweepListed' = sweepListed,
      sweepToDelete' = sweepToDelete,
      sweepDeletedOwned' = sweepDeletedOwned,
      healthy' = healthy,
      lastAction' = "createNextDockerResource",
      lastParams' = { sbx: s, resCount: nextN, arg: "" },
    }
  }

  // Cold create succeeds: transitions DB to running and releases activeCreates.
  action createFinishRunning(s: str): bool = all {
    createStage.get(s) == "creating_res",
    resCount.get(s) == 4,
    dbPhase.get(s) == "creating",
    dbPhase' = dbPhase.set(s, "running"),
    createStage' = createStage.set(s, "stopped"),
    activeCreates' = activeCreates.exclude(Set(s)),
    clock' = clock,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "createFinishRunning",
    lastParams' = { sbx: s, resCount: 4, arg: "" },
  }

  // Pool fill in progress: resources are created BEFORE pool membership, tracked in activeCreates.
  action poolFillStart(s: str): bool = all {
    dbPhase.get(s) == "none",
    createStage.get(s) == "none",
    resCount.get(s) == 0,
    not(inPool.contains(s)),
    not(activeCreates.contains(s)),
    createStage' = createStage.set(s, "reserved"),
    createStartedAt' = createStartedAt.set(s, clock),
    activeCreates' = activeCreates.union(Set(s)),
    clock' = clock,
    dbPhase' = dbPhase,
    createUncancellable' = createUncancellable,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "poolFillStart",
    lastParams' = { sbx: s, resCount: resCount.get(s), arg: "" },
  }

  action poolFillCommit(s: str): bool = all {
    dbPhase.get(s) == "none",
    createStage.get(s) == "creating_res",
    resCount.get(s) == 4,
    activeCreates.contains(s),
    inPool' = inPool.union(Set(s)),
    activeCreates' = activeCreates.exclude(Set(s)),
    createStage' = createStage.set(s, "stopped"),
    clock' = clock,
    dbPhase' = dbPhase,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "poolFillCommit",
    lastParams' = { sbx: s, resCount: 4, arg: "" },
  }

  // Failed sweep delete: resources stay, sweep returns to idle to retry.
  action sweepDeleteFail: bool = all {
    sweepStage == "checked",
    sweepToDelete != Set(),
    sweepStage' = "idle",
    sweepListed' = Set(),
    sweepToDelete' = Set(),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "sweepDeleteFail",
    lastParams' = { sbx: "", resCount: 0, arg: "delete_failed" },
  }

  // Server crash during create: wipes in-memory activeCreates & inPool; resources become unowned for restart reconcile.
  action serverCrashDuringCreate: bool = all {
    activeCreates != Set(),
    activeCreates' = Set(),
    inPool' = Set(),
    createStage' = S.mapBy(s => if (createStage.get(s) != "none") "stopped" else "none"),
    dbPhase' = S.mapBy(s => if (dbPhase.get(s) == "creating") "failed" else dbPhase.get(s)),
    ownerEndedAt' = S.mapBy(s => if (resCount.get(s) > 0 and dbPhase.get(s) != "running" and dbPhase.get(s) != "destroying" and ownerEndedAt.get(s) == -1) clock else ownerEndedAt.get(s)),
    sweepStage' = "idle",
    sweepListed' = Set(),
    sweepToDelete' = Set(),
    clock' = clock,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    resCount' = resCount,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "serverCrashDuringCreate",
    lastParams' = { sbx: "", resCount: 0, arg: "crash" },
  }

  action createCancelDeadline(s: str): bool = all {
    createStage.get(s) == "reserved" or createStage.get(s) == "creating_res",
    clock - createStartedAt.get(s) >= CREATE_DEADLINE,
    createStage' = createStage.set(s, "cancelling"),
    healthy' = if (createUncancellable.get(s)) false else healthy,
    clock' = clock,
    dbPhase' = dbPhase,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    lastAction' = "createCancelDeadline",
    lastParams' = { sbx: s, resCount: resCount.get(s), arg: "create_timeout" },
  }

  action createStopAndRelease(s: str, arg: str): bool = {
    val finalN = if (arg == "finished_while_cancelling") 4 else resCount.get(s)
    all {
      createStage.get(s) == "cancelling" or createStage.get(s) == "creating_res",
      not(createStage.get(s) == "cancelling" and createUncancellable.get(s)),
      createStage' = createStage.set(s, "stopped"),
      dbPhase' = dbPhase.set(s, "failed"),
      activeCreates' = activeCreates.exclude(Set(s)),
      resCount' = resCount.set(s, finalN),
      ownerEndedAt' = if (finalN > 0) ownerEndedAt.set(s, clock) else ownerEndedAt,
      clock' = clock,
      createStartedAt' = createStartedAt,
      createUncancellable' = createUncancellable,
      inPool' = inPool,
      sweepStage' = sweepStage,
      sweepListed' = sweepListed,
      sweepToDelete' = sweepToDelete,
      sweepDeletedOwned' = sweepDeletedOwned,
      healthy' = healthy,
      lastAction' = "createStopAndRelease",
      lastParams' = { sbx: s, resCount: finalN, arg: arg },
    }
  }

  action poolHandoverStart(s: str): bool = all {
    inPool.contains(s),
    dbPhase.get(s) == "none",
    inPool' = inPool.exclude(Set(s)),
    activeCreates' = activeCreates.union(Set(s)),
    createStage' = createStage.set(s, "reserved"),
    createStartedAt' = createStartedAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    createUncancellable' = createUncancellable,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "poolHandoverStart",
    lastParams' = { sbx: s, resCount: resCount.get(s), arg: "" },
  }

  action poolHandoverCommit(s: str): bool = all {
    activeCreates.contains(s),
    dbPhase.get(s) == "none",
    dbPhase' = dbPhase.set(s, "running"),
    activeCreates' = activeCreates.exclude(Set(s)),
    createStage' = createStage.set(s, "stopped"),
    clock' = clock,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "poolHandoverCommit",
    lastParams' = { sbx: s, resCount: resCount.get(s), arg: "" },
  }

  action sweepList: bool = all {
    sweepStage == "idle",
    sweepStage' = "listed",
    sweepListed' = S.filter(s => resCount.get(s) > 0),
    sweepToDelete' = Set(),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "sweepList",
    lastParams' = { sbx: "", resCount: 0, arg: "" },
  }

  action sweepCheckOwner: bool = all {
    sweepStage == "listed",
    sweepStage' = "checked",
    sweepToDelete' = sweepListed.filter(s => not(isOwned(s, dbPhase, activeCreates, inPool))),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepListed' = sweepListed,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "sweepCheckOwner",
    lastParams' = { sbx: "", resCount: 0, arg: "" },
  }

  action sweepDelete: bool = all {
    sweepStage == "checked",
    sweepStage' = "idle",
    sweepDeletedOwned' = sweepDeletedOwned.union(sweepToDelete.filter(s => isOwned(s, dbPhase, activeCreates, inPool))),
    resCount' = S.mapBy(s => if (sweepToDelete.contains(s)) 0 else resCount.get(s)),
    ownerEndedAt' = S.mapBy(s => if (sweepToDelete.contains(s)) -1 else ownerEndedAt.get(s)),
    sweepListed' = Set(),
    sweepToDelete' = Set(),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    healthy' = healthy,
    lastAction' = "sweepDelete",
    lastParams' = { sbx: "", resCount: 0, arg: "" },
  }

  pure def dueWork(
    clk: int,
    cStage: str -> str,
    cStart: str -> int,
    cUncanc: str -> bool,
    rc: str -> int,
    ownEnd: str -> int,
    swStage: str
  ): bool =
    S.exists(s => (cStage.get(s) == "reserved" or cStage.get(s) == "creating_res") and clk - cStart.get(s) >= CREATE_DEADLINE) or
    S.exists(s => cStage.get(s) == "cancelling" and not(cUncanc.get(s))) or
    (swStage != "idle") or
    S.exists(s => rc.get(s) > 0 and ownEnd.get(s) != -1 and clk - ownEnd.get(s) >= 1)

  action tick: bool = all {
    clock < MAX_CLOCK,
    not(dueWork(clock, createStage, createStartedAt, createUncancellable, resCount, ownerEndedAt, sweepStage)),
    clock' = clock + 1,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createUncancellable' = createUncancellable,
    activeCreates' = activeCreates,
    inPool' = inPool,
    resCount' = resCount,
    ownerEndedAt' = ownerEndedAt,
    sweepStage' = sweepStage,
    sweepListed' = sweepListed,
    sweepToDelete' = sweepToDelete,
    sweepDeletedOwned' = sweepDeletedOwned,
    healthy' = healthy,
    lastAction' = "tick",
    lastParams' = { sbx: "", resCount: 0, arg: "" },
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      createStart(s),
      createNextDockerResource(s),
      createFinishRunning(s),
      poolFillStart(s),
      poolFillCommit(s),
      createCancelDeadline(s),
      nondet arg = Set("docker_failed", "docker_reply_lost", "finished_while_cancelling").oneOf()
      createStopAndRelease(s, arg),
      poolHandoverStart(s),
      poolHandoverCommit(s),
    },
    sweepList,
    sweepCheckOwner,
    sweepDelete,
    sweepDeleteFail,
    serverCrashDuringCreate,
    tick,
  }

  val inv4_no_unowned_past_deadline =
    S.forall(s =>
      (resCount.get(s) > 0 and ownerEndedAt.get(s) != -1) implies
        (clock - ownerEndedAt.get(s) <= ORPHAN_DEADLINE)
    )

  val inv4_create_deadline =
    S.forall(s =>
      (createStage.get(s) != "none" and createStage.get(s) != "stopped" and createStartedAt.get(s) != -1) implies
        (clock - createStartedAt.get(s) <= CREATE_DEADLINE or not(healthy))
    )

  val inv4_sweep_never_deletes_owned = sweepDeletedOwned == Set()

  val witness_past_deadlines =
    clock > CREATE_DEADLINE + ORPHAN_DEADLINE and dbPhase.get("p1") == "running" and resCount.get("s1") == 0
}
