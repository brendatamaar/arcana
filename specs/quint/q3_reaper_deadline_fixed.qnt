// Q3 (smallest fix, corrected): Decoupled destroy recording + per-sandbox destroy concurrency
// (at most one destroy in flight per sandbox, total concurrency bounded by limits.max_sandboxes,
// NO shared queue) + slow responsive calls + health recovery + atomic idle guard covering
// BOTH recent activity AND unfinished user work (INV-3).
//
// Why NO fixed worker pool / FIFO queue:
// A fixed pool of W workers with per-call timeout T violates INV-3 whenever >= W * (60/T)
// sandboxes are hung (e.g. 4 hung + 1 responsive with W=1, T=4 ticks). Using at most one
// in-flight destroy per sandbox (bounded by limits.max_sandboxes) ensures NO number of hung
// sandboxes can ever starve a responsive sandbox.
//
// Time scaling (exact PRD ratio 5s : 60s = 1 : 12):
// - 1 tick = 5s; RECORD_DEADLINE = 1 tick (5s); RUNTIME_DEADLINE = 12 ticks (60s).
// - CALL_TIMEOUT = 4 ticks (20s); slow responsive call finishes in 2 ticks (10s).
module q3_reaper_deadline_fixed {
  pure val S = Set("s1", "s2", "s3")
  pure val RECORD_DEADLINE = 1
  pure val CALL_TIMEOUT = 4
  pure val SLOW_DURATION = 2
  pure val RUNTIME_DEADLINE = 12
  pure val MAX_CLOCK = 16

  type ActionParams = { sbx: str, arg: str }

  var clock: int
  var dbPhase: str -> str
  var dbEndReason: str -> str
  var expiresAt: str -> int
  var lastActivity: str -> int
  var idleSec: str -> int
  // activeUserWork is the unfinished `execs` row of kind user or file. Watchdog scans are not modelled
  // as work because the guard ignores them. A restore counts from the moment the sandbox runs.
  var activeUserWork: str -> bool
  // Ghost: when the command really ended (-1 = still running or never ran). Go then writes twice:
  // activity first, closing the row second. The reverse order violates inv3_no_false_idle_destroy.
  var workEndedAt: str -> int
  var endTouched: str -> bool
  var expiredAt: str -> int
  var destroyRecordedAt: str -> int
  var runtimeExists: str -> bool
  var runtimeGoneAt: str -> int
  // dockerBehavior: "fast" | "slow" | "hung" | "deaf" (hung and deaf may later recover to "fast").
  // "hung" returns when its call is cancelled at the timeout; "deaf" ignores that and keeps its slot.
  var dockerBehavior: str -> str
  // At most one destroy in flight per sandbox: -1 = idle, >= 0 = tick started
  var inFlightAt: str -> int
  // Sandboxes currently experiencing failing/timed-out destroy retries
  var failingSet: Set[str]
  var healthy: bool
  // Ghost: sandboxes whose Docker was ever unresponsive. INV-3 promises them retries, not 60 seconds.
  var everStuck: Set[str]
  var falseIdleDestroyed: Set[str]
  var lastAction: str
  var lastParams: ActionParams

  pure def isDueIdle(now: int, act: int, idle: int, userWork: bool): bool =
    not(userWork) and idle > 0 and now >= act + idle

  pure def isExpiredAt(now: int, exp: int, act: int, idle: int, userWork: bool): bool =
    now >= exp or isDueIdle(now, act, idle, userWork)

  pure def computeReason(now: int, exp: int, act: int, idle: int, userWork: bool): str =
    if (now >= exp) "ttl"
    else if (isDueIdle(now, act, idle, userWork)) "idle"
    else ""

  action init = all {
    nondet b1 = Set("fast", "slow", "hung", "deaf").oneOf()
    nondet b2 = Set("fast", "slow", "hung", "deaf").oneOf()
    nondet b3 = Set("fast", "slow", "hung", "deaf").oneOf()
    all {
      clock' = 0,
      dbPhase' = S.mapBy(_ => "running"),
      dbEndReason' = S.mapBy(_ => ""),
      expiresAt' = Map("s1" -> 1, "s2" -> 10, "s3" -> 1),
      lastActivity' = S.mapBy(_ => 0),
      idleSec' = Map("s1" -> 0, "s2" -> 1, "s3" -> 0),
      activeUserWork' = S.mapBy(_ => false),
      workEndedAt' = S.mapBy(_ => -1),
      endTouched' = S.mapBy(_ => false),
      expiredAt' = S.mapBy(_ => -1),
      destroyRecordedAt' = S.mapBy(_ => -1),
      runtimeExists' = S.mapBy(_ => true),
      runtimeGoneAt' = S.mapBy(_ => -1),
      dockerBehavior' = Map("s1" -> b1, "s2" -> b2, "s3" -> b3),
      inFlightAt' = S.mapBy(_ => -1),
      failingSet' = Set(),
      healthy' = true,
      everStuck' = Map("s1" -> b1, "s2" -> b2, "s3" -> b3).keys().filter(s => Map("s1" -> b1, "s2" -> b2, "s3" -> b3).get(s).in(Set("hung", "deaf"))),
      falseIdleDestroyed' = Set(),
      lastAction' = "init",
      lastParams' = { sbx: "", arg: "" },
    }
  }

  action recordActivity(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock < expiresAt.get(s),
    lastActivity.get(s) < clock,
    lastActivity' = lastActivity.set(s, clock),
    expiredAt' = if (clock < expiresAt.get(s)) expiredAt.set(s, -1) else expiredAt,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    endTouched' = endTouched,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "recordActivity",
    lastParams' = { sbx: s, arg: "" },
  }

  action startUserWork(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock < expiresAt.get(s),
    not(activeUserWork.get(s)),
    activeUserWork' = activeUserWork.set(s, true),
    workEndedAt' = workEndedAt.set(s, -1),
    endTouched' = endTouched.set(s, false),
    lastActivity' = lastActivity.set(s, clock),
    expiredAt' = if (clock < expiresAt.get(s)) expiredAt.set(s, -1) else expiredAt,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "startUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  // The command ends; nothing is written yet.
  action endUserWork(s: str): bool = all {
    activeUserWork.get(s),
    workEndedAt.get(s) == -1,
    workEndedAt' = workEndedAt.set(s, clock),
    endTouched' = endTouched,
    activeUserWork' = activeUserWork,
    lastActivity' = lastActivity,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "endUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  // First write: TouchSandbox.
  action touchEndedWork(s: str): bool = all {
    workEndedAt.get(s) != -1,
    activeUserWork.get(s),
    not(endTouched.get(s)),
    endTouched' = endTouched.set(s, true),
    lastActivity' = if (dbPhase.get(s) == "running") lastActivity.set(s, workEndedAt.get(s)) else lastActivity,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "touchEndedWork",
    lastParams' = { sbx: s, arg: "" },
  }

  // Second write: FinishExec closes the row.
  action finishUserWork(s: str): bool = all {
    activeUserWork.get(s),
    endTouched.get(s),
    activeUserWork' = activeUserWork.set(s, false),
    endTouched' = endTouched,
    workEndedAt' = workEndedAt,
    lastActivity' = lastActivity,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "finishUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  // Step 1: Atomically record Destroying (guarding idle on last_activity_at AND activeUserWork).
  action reaperRecordDestroy(s: str): bool = {
    val r = computeReason(clock, expiresAt.get(s), lastActivity.get(s), idleSec.get(s), activeUserWork.get(s))
    // Judged by what really happened (work running, or ended too recently), not by the guard itself.
    val reallyWorking = activeUserWork.get(s) and workEndedAt.get(s) == -1
    val isFalseIdle = r == "idle" and (reallyWorking or (workEndedAt.get(s) != -1 and clock < workEndedAt.get(s) + idleSec.get(s)))
    all {
      dbPhase.get(s) == "running",
      r != "",
      dbPhase' = dbPhase.set(s, "destroying"),
      dbEndReason' = dbEndReason.set(s, r),
      destroyRecordedAt' = destroyRecordedAt.set(s, clock),
      falseIdleDestroyed' = if (isFalseIdle) falseIdleDestroyed.union(Set(s)) else falseIdleDestroyed,
      clock' = clock,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      workEndedAt' = workEndedAt,
      endTouched' = endTouched,
      expiredAt' = expiredAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerBehavior' = dockerBehavior,
      inFlightAt' = inFlightAt,
      failingSet' = failingSet,
      everStuck' = everStuck,
      healthy' = healthy,
      lastAction' = "reaperRecordDestroy",
      lastParams' = { sbx: s, arg: r },
    }
  }

  // Step 2: Launch per-sandbox destroy directly (no shared queue; bounded by max_sandboxes).
  action destroyStart(s: str): bool = all {
    dbPhase.get(s) == "destroying",
    inFlightAt.get(s) == -1,
    inFlightAt' = inFlightAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    endTouched' = endTouched,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "destroyStart",
    lastParams' = { sbx: s, arg: "" },
  }

  // Fast or slow responsive Docker call completes; if this was the last failing sandbox, health recovers!
  action destroyFinishOk(s: str): bool = {
    val beh = dockerBehavior.get(s)
    val elapsed = clock - inFlightAt.get(s)
    val nextFailing = failingSet.exclude(Set(s))
    all {
      inFlightAt.get(s) != -1,
      beh == "fast" or (beh == "slow" and elapsed >= SLOW_DURATION),
      inFlightAt' = inFlightAt.set(s, -1),
      runtimeExists' = runtimeExists.set(s, false),
      runtimeGoneAt' = if (runtimeGoneAt.get(s) == -1) runtimeGoneAt.set(s, clock) else runtimeGoneAt,
      dbPhase' = dbPhase.set(s, "expired"),
      failingSet' = nextFailing,
      everStuck' = everStuck,
      healthy' = (nextFailing == Set()),
      clock' = clock,
      dbEndReason' = dbEndReason,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      workEndedAt' = workEndedAt,
      endTouched' = endTouched,
      expiredAt' = expiredAt,
      destroyRecordedAt' = destroyRecordedAt,
      dockerBehavior' = dockerBehavior,
      falseIdleDestroyed' = falseIdleDestroyed,
      lastAction' = "destroyFinishOk",
      lastParams' = { sbx: s, arg: beh },
    }
  }

  // Docker did the work, reply lost: runtime is gone, DB stays destroying for next retry.
  action destroyReplyLost(s: str): bool = all {
    inFlightAt.get(s) != -1,
    dockerBehavior.get(s) == "fast",
    runtimeExists.get(s),
    inFlightAt' = inFlightAt.set(s, -1),
    runtimeExists' = runtimeExists.set(s, false),
    runtimeGoneAt' = runtimeGoneAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    endTouched' = endTouched,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    dockerBehavior' = dockerBehavior,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "destroyReplyLost",
    lastParams' = { sbx: s, arg: "" },
  }

  // Hung call times out after CALL_TIMEOUT: marks unhealthy and releases slot for next retry.
  action destroyTimeout(s: str): bool = {
    val nextFailing = failingSet.union(Set(s))
    all {
      inFlightAt.get(s) != -1,
      dockerBehavior.get(s) == "hung",
      clock - inFlightAt.get(s) >= CALL_TIMEOUT,
      inFlightAt' = inFlightAt.set(s, -1),
      failingSet' = nextFailing,
      everStuck' = everStuck,
      healthy' = false,
      clock' = clock,
      dbPhase' = dbPhase,
      dbEndReason' = dbEndReason,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      workEndedAt' = workEndedAt,
      endTouched' = endTouched,
      expiredAt' = expiredAt,
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerBehavior' = dockerBehavior,
      falseIdleDestroyed' = falseIdleDestroyed,
      lastAction' = "destroyTimeout",
      lastParams' = { sbx: s, arg: "timeout" },
    }
  }

  // A deaf call passes its timeout: health turns false, but the slot is not released, so no second
  // call can start for this sandbox until the first returns (dockerRecover, then destroyFinishOk).
  action destroyLate(s: str): bool = all {
    inFlightAt.get(s) != -1,
    dockerBehavior.get(s) == "deaf",
    not(failingSet.contains(s)),
    clock - inFlightAt.get(s) >= CALL_TIMEOUT,
    failingSet' = failingSet.union(Set(s)),
    everStuck' = everStuck,
    healthy' = false,
    inFlightAt' = inFlightAt,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    endTouched' = endTouched,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "destroyLate",
    lastParams' = { sbx: s, arg: "late" },
  }

  // A previously hung Docker daemon recovers to fast so retries can succeed and restore healthy=true.
  action dockerRecover(s: str): bool = all {
    dockerBehavior.get(s).in(Set("hung", "deaf")),
    failingSet.contains(s),
    dockerBehavior' = dockerBehavior.set(s, "fast"),
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    workEndedAt' = workEndedAt,
    endTouched' = endTouched,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    everStuck' = everStuck,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "dockerRecover",
    lastParams' = { sbx: s, arg: "" },
  }

  pure def dueActionWaiting(
    clk: int,
    phase: str -> str,
    exp: str -> int,
    act: str -> int,
    idle: str -> int,
    uw: str -> bool,
    beh: str -> str,
    fl: str -> int,
    failing: Set[str]
  ): bool =
    S.exists(s => phase.get(s) == "running" and isExpiredAt(clk, exp.get(s), act.get(s), idle.get(s), uw.get(s))) or
    S.exists(s => phase.get(s) == "destroying" and fl.get(s) == -1) or
    S.exists(s => fl.get(s) != -1 and (beh.get(s) == "fast" or (beh.get(s) == "slow" and clk - fl.get(s) >= SLOW_DURATION))) or
    S.exists(s => fl.get(s) != -1 and beh.get(s) == "hung" and clk - fl.get(s) >= CALL_TIMEOUT) or
    S.exists(s => fl.get(s) != -1 and beh.get(s) == "deaf" and not(failing.contains(s)) and clk - fl.get(s) >= CALL_TIMEOUT)

  action tick: bool = {
    val nextClk = clock + 1
    all {
      clock < MAX_CLOCK,
      not(dueActionWaiting(clock, dbPhase, expiresAt, lastActivity, idleSec, activeUserWork, dockerBehavior, inFlightAt, failingSet)),
      clock' = nextClk,
      expiredAt' = S.mapBy(s =>
        if (expiredAt.get(s) != -1) expiredAt.get(s)
        else if (dbPhase.get(s) == "running" and isExpiredAt(nextClk, expiresAt.get(s), lastActivity.get(s), idleSec.get(s), activeUserWork.get(s))) nextClk
        else -1
      ),
      dbPhase' = dbPhase,
      dbEndReason' = dbEndReason,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      workEndedAt' = workEndedAt,
      endTouched' = endTouched,
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerBehavior' = dockerBehavior,
      inFlightAt' = inFlightAt,
      failingSet' = failingSet,
      everStuck' = everStuck,
      healthy' = healthy,
      falseIdleDestroyed' = falseIdleDestroyed,
      lastAction' = "tick",
      lastParams' = { sbx: "", arg: "" },
    }
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      recordActivity(s),
      startUserWork(s),
      endUserWork(s),
      touchEndedWork(s),
      finishUserWork(s),
      reaperRecordDestroy(s),
      destroyStart(s),
      destroyFinishOk(s),
      destroyReplyLost(s),
      destroyTimeout(s),
      destroyLate(s),
      dockerRecover(s),
    },
    tick,
  }

  val inv3_record_on_time =
    S.forall(s =>
      (expiredAt.get(s) != -1) implies (
        (destroyRecordedAt.get(s) != -1 and destroyRecordedAt.get(s) - expiredAt.get(s) <= RECORD_DEADLINE)
        or (clock - expiredAt.get(s) <= RECORD_DEADLINE)
      )
    )

  val inv3_runtime_gone_on_time =
    S.forall(s =>
      (expiredAt.get(s) != -1 and not(everStuck.contains(s))) implies (
        (runtimeGoneAt.get(s) != -1 and runtimeGoneAt.get(s) - expiredAt.get(s) <= RUNTIME_DEADLINE)
        or (clock - expiredAt.get(s) <= RUNTIME_DEADLINE)
      )
    )

  // falseIdleDestroyed uses the ghost workEndedAt, so a wrong guard or a wrong write order shows up here.
  val inv3_no_false_idle_destroy = falseIdleDestroyed == Set()

  // The risky state is reachable: work has ended but its row is still open.
  val witness_work_closing = not(S.exists(s => activeUserWork.get(s) and endTouched.get(s) and clock > lastActivity.get(s)))

  val inv3_health_matches_failing = healthy == (failingSet == Set())

  // Reachable: a call that ignored its cancellation still holds its slot long after the timeout.
  val witness_deaf_holds_slot =
    not(S.exists(s => dockerBehavior.get(s) == "deaf" and inFlightAt.get(s) != -1 and clock - inFlightAt.get(s) > 2 * CALL_TIMEOUT))

  val witness_health_recovers =
    clock > CALL_TIMEOUT and healthy and S.exists(s => runtimeGoneAt.get(s) != -1)
}
