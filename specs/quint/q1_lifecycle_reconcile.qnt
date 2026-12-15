// Q1: Sandbox lifecycle & startup reconciliation (INV-1, INV-4 startup).
// Covers: internal/orchestrator/core.go, lifecycle.go, maintenance_core.go, maintenance.go.
//
// Models:
// - DB CAS transitions (UpdateSandboxState WHERE id=? AND state=previous_state)
// - Separate Docker outcomes: success, failure (no side effect), and reply-lost (work done, caller sees error)
// - Container dying on its own, server crash (wiping in-memory state), startup reconciliation
// - Explicit lastAction / lastParams in state for ITF replay (quint verify has no --mbt).
module q1_lifecycle_reconcile {
  const SANDBOXES: Set[str]
  pure val S = Set("s1", "s2")

  type ActionParams = { sbx: str, arg: str }

  var dbPhase: str -> str
  var dbContainer: str -> str
  var dbUnfinishedExec: str -> bool
  var dbEndReason: str -> str
  var dockerExists: str -> bool
  var dockerStopped: str -> bool
  var inFlightCreate: str -> str
  var everTerminal: Set[str]
  var serverState: str
  var reconcilePending: Set[str]
  var reconcileKeep: Set[str]
  var reconciledOnce: bool
  var lastAction: str
  var lastParams: ActionParams

  pure def isTerminal(p: str): bool =
    p == "destroyed" or p == "failed" or p == "expired"

  // Pure Step from internal/orchestrator/core.go
  pure def stepPhase(phase: str, ev: str): str =
    if (phase == "creating" and ev == "created") "running"
    else if (phase == "creating" and (ev == "create_failed" or ev == "lost")) "failed"
    else if (phase == "running" and ev == "destroy_requested") "destroying"
    else if (phase == "running" and ev == "lost") "failed"
    else if (phase == "destroying" and ev == "destroyed") "destroyed"
    else if (phase == "destroying" and ev == "expired") "expired"
    else if (phase == "destroying" and ev == "lost") "failed"
    else phase

  // Pure reconcileDecision from internal/orchestrator/maintenance_core.go
  pure def reconcileDecision(phase: str, presentRunning: bool, interrupted: bool): str =
    if (isTerminal(phase)) "remove_orphan"
    else if (phase == "destroying") "resume_destroy"
    else if (phase == "creating" or not(presentRunning)) "mark_lost"
    else if (interrupted) "remove_interrupted"
    else "keep"

  action init = all {
    dbPhase' = S.mapBy(_ => "none"),
    dbContainer' = S.mapBy(_ => ""),
    dbUnfinishedExec' = S.mapBy(_ => false),
    dbEndReason' = S.mapBy(_ => ""),
    dockerExists' = S.mapBy(_ => false),
    dockerStopped' = S.mapBy(_ => false),
    inFlightCreate' = S.mapBy(_ => "none"),
    everTerminal' = Set(),
    serverState' = "up",
    reconcilePending' = Set(),
    reconcileKeep' = Set(),
    reconciledOnce' = false,
    lastAction' = "init",
    lastParams' = { sbx: "", arg: "" },
  }

  action createReserve(s: str): bool = all {
    serverState == "up",
    dbPhase.get(s) == "none",
    inFlightCreate.get(s) == "none",
    dbPhase' = dbPhase.set(s, "creating"),
    inFlightCreate' = inFlightCreate.set(s, "reserved"),
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "createReserve",
    lastParams' = { sbx: s, arg: "" },
  }

  // Docker creates container and replies OK.
  action createDockerOk(s: str): bool = all {
    serverState == "up",
    inFlightCreate.get(s) == "reserved",
    not(dockerExists.get(s)),
    dockerExists' = dockerExists.set(s, true),
    dockerStopped' = dockerStopped.set(s, false),
    inFlightCreate' = inFlightCreate.set(s, "docker_ok"),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "createDockerOk",
    lastParams' = { sbx: s, arg: "" },
  }

  // Docker creates container, but reply is lost: orchestrator observes createErr != nil.
  action createDockerReplyLost(s: str): bool = all {
    serverState == "up",
    inFlightCreate.get(s) == "reserved",
    not(dockerExists.get(s)),
    dockerExists' = dockerExists.set(s, true),
    dockerStopped' = dockerStopped.set(s, false),
    inFlightCreate' = inFlightCreate.set(s, "docker_reply_lost"),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "createDockerReplyLost",
    lastParams' = { sbx: s, arg: "" },
  }

  // Docker create fails without creating container.
  action createDockerFail(s: str): bool = all {
    serverState == "up",
    inFlightCreate.get(s) == "reserved",
    inFlightCreate' = inFlightCreate.set(s, "docker_failed"),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "createDockerFail",
    lastParams' = { sbx: s, arg: "" },
  }

  action createTransitionRunning(s: str): bool = {
    val nextP = stepPhase(dbPhase.get(s), "created")
    all {
      serverState == "up",
      inFlightCreate.get(s) == "docker_ok",
      dbPhase.get(s) == "creating",
      dbPhase' = dbPhase.set(s, nextP),
      dbContainer' = dbContainer.set(s, s),
      inFlightCreate' = inFlightCreate.set(s, "none"),
      dbUnfinishedExec' = dbUnfinishedExec,
      dbEndReason' = dbEndReason,
      dockerExists' = dockerExists,
      dockerStopped' = dockerStopped,
      everTerminal' = everTerminal,
      serverState' = serverState,
      reconcilePending' = reconcilePending,
      reconcileKeep' = reconcileKeep,
      reconciledOnce' = reconciledOnce,
      lastAction' = "createTransitionRunning",
      lastParams' = { sbx: s, arg: "" },
    }
  }

  action createTransitionFailed(s: str): bool = {
    val nextP = stepPhase(dbPhase.get(s), "create_failed")
    all {
      serverState == "up",
      inFlightCreate.get(s) == "docker_failed" or inFlightCreate.get(s) == "docker_reply_lost",
      dbPhase.get(s) == "creating",
      dbPhase' = dbPhase.set(s, nextP),
      dbEndReason' = dbEndReason.set(s, "create_failed"),
      inFlightCreate' = inFlightCreate.set(s, "none"),
      everTerminal' = everTerminal.union(Set(s)),
      dbContainer' = dbContainer,
      dbUnfinishedExec' = dbUnfinishedExec,
      dockerExists' = dockerExists,
      dockerStopped' = dockerStopped,
      serverState' = serverState,
      reconcilePending' = reconcilePending,
      reconcileKeep' = reconcileKeep,
      reconciledOnce' = reconciledOnce,
      lastAction' = "createTransitionFailed",
      lastParams' = { sbx: s, arg: inFlightCreate.get(s) },
    }
  }

  action execStart(s: str): bool = all {
    serverState == "up",
    dbPhase.get(s) == "running",
    not(dbUnfinishedExec.get(s)),
    dbUnfinishedExec' = dbUnfinishedExec.set(s, true),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "execStart",
    lastParams' = { sbx: s, arg: "" },
  }

  action execFinish(s: str): bool = all {
    serverState == "up",
    dbUnfinishedExec.get(s),
    dbUnfinishedExec' = dbUnfinishedExec.set(s, false),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "execFinish",
    lastParams' = { sbx: s, arg: "" },
  }

  action destroyRequest(s: str, reason: str): bool = {
    val nextP = stepPhase(dbPhase.get(s), "destroy_requested")
    all {
      serverState == "up",
      dbPhase.get(s) == "running",
      dbPhase' = dbPhase.set(s, nextP),
      dbEndReason' = dbEndReason.set(s, reason),
      dbContainer' = dbContainer,
      dbUnfinishedExec' = dbUnfinishedExec,
      dockerExists' = dockerExists,
      dockerStopped' = dockerStopped,
      inFlightCreate' = inFlightCreate,
      everTerminal' = everTerminal,
      serverState' = serverState,
      reconcilePending' = reconcilePending,
      reconcileKeep' = reconcileKeep,
      reconciledOnce' = reconciledOnce,
      lastAction' = "destroyRequest",
      lastParams' = { sbx: s, arg: reason },
    }
  }

  // Docker destroys container and returns ok, then orchestrator persists terminal state.
  action destroyDockerOkAndFinish(s: str): bool = {
    val ev = if (dbEndReason.get(s) == "ttl" or dbEndReason.get(s) == "idle") "expired" else "destroyed"
    val nextP = stepPhase(dbPhase.get(s), ev)
    all {
      serverState == "up",
      dbPhase.get(s) == "destroying",
      dbContainer.get(s) != "",
      dockerExists' = dockerExists.set(s, false),
      dockerStopped' = dockerStopped.set(s, false),
      dbPhase' = dbPhase.set(s, nextP),
      everTerminal' = everTerminal.union(Set(s)),
      dbContainer' = dbContainer,
      dbUnfinishedExec' = dbUnfinishedExec,
      dbEndReason' = dbEndReason,
      inFlightCreate' = inFlightCreate,
      serverState' = serverState,
      reconcilePending' = reconcilePending,
      reconcileKeep' = reconcileKeep,
      reconciledOnce' = reconciledOnce,
      lastAction' = "destroyDockerOkAndFinish",
      lastParams' = { sbx: s, arg: ev },
    }
  }

  // Docker destroys container, but reply is lost: DB stays "destroying" until retry or reconcile.
  action destroyDockerReplyLost(s: str): bool = all {
    serverState == "up",
    dbPhase.get(s) == "destroying",
    dockerExists.get(s),
    dockerExists' = dockerExists.set(s, false),
    dockerStopped' = dockerStopped.set(s, false),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "destroyDockerReplyLost",
    lastParams' = { sbx: s, arg: "" },
  }

  // Container dies on its own (OOM/crash).
  action containerDie(s: str): bool = all {
    dockerExists.get(s),
    not(dockerStopped.get(s)),
    dockerStopped' = dockerStopped.set(s, true),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    serverState' = serverState,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    reconciledOnce' = reconciledOnce,
    lastAction' = "containerDie",
    lastParams' = { sbx: s, arg: "" },
  }

  // Server crash wipes in-memory state; DB and Docker persist.
  // May happen while server is "up" OR mid-reconciliation ("reconciling").
  action serverCrash: bool = all {
    serverState == "up" or serverState == "reconciling",
    serverState' = "crashed",
    inFlightCreate' = S.mapBy(_ => "none"),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    everTerminal' = everTerminal,
    reconcilePending' = Set(),
    reconcileKeep' = Set(),
    reconciledOnce' = reconciledOnce,
    lastAction' = "serverCrash",
    lastParams' = { sbx: "", arg: "" },
  }

  // Startup reconciliation begins before API listener opens.
  action reconcileStart: bool = all {
    serverState == "crashed",
    serverState' = "reconciling",
    reconcilePending' = S,
    reconcileKeep' = Set(),
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    reconciledOnce' = reconciledOnce,
    lastAction' = "reconcileStart",
    lastParams' = { sbx: "", arg: "" },
  }

  action reconcileRow(s: str): bool = {
    val p = dbPhase.get(s)
    val presentRunning = dockerExists.get(s) and not(dockerStopped.get(s))
    val dec = if (p == "none") "remove_orphan" else reconcileDecision(p, presentRunning, dbUnfinishedExec.get(s))
    val ev = if (dec == "resume_destroy") (if (dbEndReason.get(s) == "ttl" or dbEndReason.get(s) == "idle") "expired" else "destroyed") else "lost"
    val nextP = if (dec == "keep" or p == "none" or isTerminal(p)) p else stepPhase(p, ev)
    all {
      serverState == "reconciling",
      reconcilePending.contains(s),
      reconcilePending' = reconcilePending.exclude(Set(s)),
      reconcileKeep' = if (dec == "keep") reconcileKeep.union(Set(s)) else reconcileKeep,
      dockerExists' = if (dec == "keep") dockerExists else dockerExists.set(s, false),
      dockerStopped' = if (dec == "keep") dockerStopped else dockerStopped.set(s, false),
      dbUnfinishedExec' = if (dec == "keep") dbUnfinishedExec else dbUnfinishedExec.set(s, false),
      dbPhase' = dbPhase.set(s, nextP),
      dbEndReason' = if (dec == "mark_lost" or dec == "remove_interrupted") dbEndReason.set(s, "lost") else dbEndReason,
      everTerminal' = if (isTerminal(nextP)) everTerminal.union(Set(s)) else everTerminal,
      dbContainer' = dbContainer,
      inFlightCreate' = inFlightCreate,
      serverState' = serverState,
      reconciledOnce' = reconciledOnce,
      lastAction' = "reconcileRow",
      lastParams' = { sbx: s, arg: dec },
    }
  }

  action reconcileFinish: bool = all {
    serverState == "reconciling",
    reconcilePending == Set(),
    serverState' = "up",
    reconciledOnce' = true,
    dbPhase' = dbPhase,
    dbContainer' = dbContainer,
    dbUnfinishedExec' = dbUnfinishedExec,
    dbEndReason' = dbEndReason,
    dockerExists' = dockerExists,
    dockerStopped' = dockerStopped,
    inFlightCreate' = inFlightCreate,
    everTerminal' = everTerminal,
    reconcilePending' = reconcilePending,
    reconcileKeep' = reconcileKeep,
    lastAction' = "reconcileFinish",
    lastParams' = { sbx: "", arg: "" },
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      createReserve(s),
      createDockerOk(s),
      createDockerReplyLost(s),
      createDockerFail(s),
      createTransitionRunning(s),
      createTransitionFailed(s),
      execStart(s),
      execFinish(s),
      nondet r = Set("requested", "ttl", "idle").oneOf()
      destroyRequest(s, r),
      destroyDockerOkAndFinish(s),
      destroyDockerReplyLost(s),
      containerDie(s),
      reconcileRow(s),
    },
    serverCrash,
    reconcileStart,
    reconcileFinish,
  }

  // INV-1: A finished sandbox never comes back.
  val inv1_no_resurrection =
    everTerminal.forall(s => isTerminal(dbPhase.get(s)))

  // Startup reconciliation leaves no orphan containers for non-running sandboxes or interrupted execs
  // right after reconcileFinish (a kept running container may still die asynchronously on its own).
  val inv1_reconcile_clean =
    (lastAction == "reconcileFinish") implies
      S.forall(s => dockerExists.get(s) implies (dbPhase.get(s) == "running" and not(dbUnfinishedExec.get(s))))

  // Reachability witness: a sandbox reached terminal state, crashed, and reconciled back to "up".
  val witness_reconciled =
    reconciledOnce and serverState == "up" and everTerminal != Set()
}
