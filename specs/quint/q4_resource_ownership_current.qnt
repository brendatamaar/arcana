// Q4 (current design): Resource ownership, create deadline, pool handover, and leaks (INV-4).
// Covers: internal/orchestrator/lifecycle.go (create), pool.go (FillPool, acquirePool, makePoolRoom),
// maintenance.go (Reconcile), internal/runtime/docker/docker.go (Create, Destroy), reconcile.go (PruneOrphans).
//
// Time scaling (exact PRD ratio 120s : 300s = 2 : 5):
// - 1 tick = 60 seconds (1 minute).
// - CREATE_DEADLINE = 2 ticks (2 minutes).
// - ORPHAN_DEADLINE = 5 ticks (5 minutes), starting when ownership ends.
//
// Current design lacks:
// - Any running orphan sweep (Reconcile runs only once at startup).
// - Any 2-minute create deadline (driver.Create has no orchestrator deadline).
// - Atomic pool-to-DB handover ownership (acquirePool pops from s.pool before reserve writes DB).
//
// Clock assumption (no fairness required):
// - tick advances freely when no immediate local transition is forced.
module q4_resource_ownership_current {
  pure val S = Set("s1", "p1")
  pure val KINDS = Set("volume", "network", "proxy", "container")
  pure val CREATE_DEADLINE = 2
  pure val ORPHAN_DEADLINE = 5
  pure val MAX_CLOCK = 9

  type ActionParams = { sbx: str, kind: str, arg: str }

  var clock: int
  // DB phase: "none" | "creating" | "running" | "destroying" | "destroyed" | "failed"
  var dbPhase: str -> str
  // In-flight create stage: "none" | "waiting_gate" | "reserved" | "creating_res" | "stopped"
  var createStage: str -> str
  var createStartedAt: str -> int
  var createCancelled: str -> bool
  var createStuck: str -> bool
  // Warm pool membership (in-memory only, no DB row)
  var inPool: Set[str]
  // Pool handover: popped from s.pool (acquirePool) before s.reserve commits DB row
  var poolHandover: Set[str]
  // Docker resources: sandbox -> set of existing kinds
  var resExists: str -> Set[str]
  // Tick when ownership ended for sandbox (-1 if currently owned or no resources exist)
  var ownerEndedAt: str -> int
  var healthy: bool
  var lastAction: str
  var lastParams: ActionParams

  pure def hasOwner(
    s: str,
    phase: str -> str,
    cStage: str -> str,
    pool: Set[str]
  ): bool =
    phase.get(s) == "running" or
    phase.get(s) == "destroying" or
    phase.get(s) == "creating" or
    (cStage.get(s) != "none" and cStage.get(s) != "stopped") or
    pool.contains(s)

  action init = all {
    clock' = 0,
    dbPhase' = Map("s1" -> "none", "p1" -> "none"),
    createStage' = Map("s1" -> "none", "p1" -> "none"),
    createStartedAt' = Map("s1" -> -1, "p1" -> -1),
    createCancelled' = Map("s1" -> false, "p1" -> false),
    createStuck' = Map("s1" -> false, "p1" -> false),
    inPool' = Set("p1"),
    poolHandover' = Set(),
    // p1 starts as a warm-pool member with all 4 resources; s1 has none yet
    resExists' = Map("s1" -> Set(), "p1" -> KINDS),
    ownerEndedAt' = Map("s1" -> -1, "p1" -> -1),
    healthy' = true,
    lastAction' = "init",
    lastParams' = { sbx: "", kind: "", arg: "" },
  }

  // Cold create starts and reserves DB row in "creating".
  action createReserve(s: str): bool = all {
    dbPhase.get(s) == "none",
    createStage.get(s) == "none",
    not(inPool.contains(s)),
    not(poolHandover.contains(s)),
    dbPhase' = dbPhase.set(s, "creating"),
    createStage' = createStage.set(s, "reserved"),
    createStartedAt' = createStartedAt.set(s, clock),
    clock' = clock,
    createCancelled' = createCancelled,
    createStuck' = createStuck,
    inPool' = inPool,
    poolHandover' = poolHandover,
    resExists' = resExists,
    ownerEndedAt' = ownerEndedAt,
    healthy' = healthy,
    lastAction' = "createReserve",
    lastParams' = { sbx: s, kind: "", arg: "" },
  }

  // Docker creates one sub-resource (volume, network, proxy, container) during driver.Create.
  action createDockerResource(s: str, k: str): bool = all {
    createStage.get(s) == "reserved" or createStage.get(s) == "creating_res",
    not(resExists.get(s).contains(k)),
    createStage' = createStage.set(s, "creating_res"),
    resExists' = resExists.set(s, resExists.get(s).union(Set(k))),
    clock' = clock,
    dbPhase' = dbPhase,
    createStartedAt' = createStartedAt,
    createCancelled' = createCancelled,
    createStuck' = createStuck,
    inPool' = inPool,
    poolHandover' = poolHandover,
    ownerEndedAt' = ownerEndedAt,
    healthy' = healthy,
    lastAction' = "createDockerResource",
    lastParams' = { sbx: s, kind: k, arg: "" },
  }

  // Create fails or Docker reply is lost after partial resources were created; DB transitions to "failed",
  // cleanup fails -> resources are left behind with NO owner and NO running sweep!
  action createFailLeak(s: str, arg: str): bool = {
    val nextPhase = dbPhase.set(s, "failed")
    val nextStage = createStage.set(s, "stopped")
    all {
      createStage.get(s) == "creating_res",
      resExists.get(s) != Set(),
      dbPhase' = nextPhase,
      createStage' = nextStage,
      ownerEndedAt' = ownerEndedAt.set(s, clock),
      clock' = clock,
      createStartedAt' = createStartedAt,
      createCancelled' = createCancelled,
      createStuck' = createStuck,
      inPool' = inPool,
      poolHandover' = poolHandover,
      resExists' = resExists,
      healthy' = healthy,
      lastAction' = "createFailLeak",
      lastParams' = { sbx: s, kind: "", arg: arg },
    }
  }

  // Pool handover: acquirePool pops p1 from s.pool BEFORE s.reserve runs (lifecycle.go:140-159).
  action poolAcquirePop(s: str): bool = all {
    inPool.contains(s),
    dbPhase.get(s) == "none",
    inPool' = inPool.exclude(Set(s)),
    poolHandover' = poolHandover.union(Set(s)),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createCancelled' = createCancelled,
    createStuck' = createStuck,
    resExists' = resExists,
    ownerEndedAt' = ownerEndedAt,
    healthy' = healthy,
    lastAction' = "poolAcquirePop",
    lastParams' = { sbx: s, kind: "", arg: "" },
  }

  // Pool reserve fails (e.g. ErrQuota) and cleanup driver.Destroy fails -> pooled container leaked!
  action poolReserveFailLeak(s: str): bool = all {
    poolHandover.contains(s),
    poolHandover' = poolHandover.exclude(Set(s)),
    ownerEndedAt' = ownerEndedAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createCancelled' = createCancelled,
    createStuck' = createStuck,
    inPool' = inPool,
    resExists' = resExists,
    healthy' = healthy,
    lastAction' = "poolReserveFailLeak",
    lastParams' = { sbx: s, kind: "", arg: "quota_cleanup_failed" },
  }

  action tick: bool = all {
    clock < MAX_CLOCK,
    clock' = clock + 1,
    dbPhase' = dbPhase,
    createStage' = createStage,
    createStartedAt' = createStartedAt,
    createCancelled' = createCancelled,
    createStuck' = createStuck,
    inPool' = inPool,
    poolHandover' = poolHandover,
    resExists' = resExists,
    ownerEndedAt' = ownerEndedAt,
    healthy' = healthy,
    lastAction' = "tick",
    lastParams' = { sbx: "", kind: "", arg: "" },
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      createReserve(s),
      nondet k = KINDS.oneOf()
      createDockerResource(s, k),
      nondet arg = Set("docker_failed", "docker_reply_lost").oneOf()
      createFailLeak(s, arg),
      poolAcquirePop(s),
      poolReserveFailLeak(s),
    },
    tick,
  }

  // INV-4a: No managed resource stays unowned for > ORPHAN_DEADLINE (5 ticks = 5m).
  val inv4_no_unowned_past_deadline =
    S.forall(s =>
      (resExists.get(s) != Set() and ownerEndedAt.get(s) != -1) implies
        (clock - ownerEndedAt.get(s) <= ORPHAN_DEADLINE)
    )

  // INV-4b: No create holds ownership past CREATE_DEADLINE (2 ticks = 2m) without being stopped or reporting unhealthy.
  val inv4_create_deadline =
    S.forall(s =>
      (createStage.get(s) != "none" and createStage.get(s) != "stopped" and createStartedAt.get(s) != -1) implies
        (clock - createStartedAt.get(s) <= CREATE_DEADLINE or not(healthy))
    )

  val witness_past_deadlines = clock > CREATE_DEADLINE + ORPHAN_DEADLINE
}
