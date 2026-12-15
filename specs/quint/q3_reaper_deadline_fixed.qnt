// Q3 (smallest fix): Decoupled destroy recording + bounded worker pool + fair FIFO
// retry queue (ticket-encoded) + atomic idle guard covering BOTH recent activity AND
// unfinished user work (user exec or file transfer; NOT watchdog scans) (INV-3).
//
// Smallest design change:
// 1. Reap records Destroying in SQLite immediately without waiting for Docker. For reason=="idle",
//    the SQLite transition atomically checks BOTH last_activity_at <= cutoff AND that no active
//    user exec or file transfer is running (using a dedicated counts_as_activity flag, NOT the
//    `internal` column since file transfers and watchdog scans both set internal=1).
// 2. A bounded worker pool (WORKERS=2) drains a FIFO queue of Destroying sandboxes with a short
//    per-call Docker timeout (CALL_TIMEOUT=2 ticks = 10s). Timed-out or failed sandboxes get a
//    fresh tail ticket (never retried ahead of waiting sandboxes) and mark healthy=false.
// 3. TTL still applies even while user work is running.
//
// Time scaling (exact PRD ratio 5s : 60s = 1 : 12):
// - 1 tick = 5 seconds; RECORD_DEADLINE = 1 tick (5s); RUNTIME_DEADLINE = 12 ticks (60s).
// - CALL_TIMEOUT = 2 ticks (10s).
//
// Clock assumption (no fairness required):
// - tick is blocked while any due action is waiting.
module q3_reaper_deadline_fixed {
  pure val S = Set("s1", "s2", "s3")
  pure val WORKERS = 2
  pure val RECORD_DEADLINE = 1
  pure val CALL_TIMEOUT = 2
  pure val RUNTIME_DEADLINE = 12
  pure val MAX_CLOCK = 15

  type ActionParams = { sbx: str, arg: str }

  var clock: int
  var dbPhase: str -> str
  var dbEndReason: str -> str
  var expiresAt: str -> int
  var lastActivity: str -> int
  var idleSec: str -> int
  var activeUserWork: str -> bool
  var expiredAt: str -> int
  var destroyRecordedAt: str -> int
  var runtimeExists: str -> bool
  var runtimeGoneAt: str -> int
  var dockerHung: str -> bool
  var queueTicket: str -> int
  var nextTicket: int
  var inFlightAt: str -> int
  var retryCount: str -> int
  var healthy: bool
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

  pure def activeWorkers(fl: str -> int): int =
    S.filter(s => fl.get(s) != -1).size()

  pure def hasQueued(qt: str -> int): bool =
    S.exists(s => qt.get(s) != -1)

  pure def isQueueHead(s: str, qt: str -> int): bool =
    qt.get(s) != -1 and S.forall(o => qt.get(o) == -1 or qt.get(s) <= qt.get(o))

  action init = all {
    nondet hungSet = S.powerset().oneOf()
    all {
      clock' = 0,
      dbPhase' = S.mapBy(_ => "running"),
      dbEndReason' = S.mapBy(_ => ""),
      expiresAt' = Map("s1" -> 1, "s2" -> 10, "s3" -> 1),
      lastActivity' = S.mapBy(_ => 0),
      idleSec' = Map("s1" -> 0, "s2" -> 1, "s3" -> 0),
      activeUserWork' = S.mapBy(_ => false),
      expiredAt' = S.mapBy(_ => -1),
      destroyRecordedAt' = S.mapBy(_ => -1),
      runtimeExists' = S.mapBy(_ => true),
      runtimeGoneAt' = S.mapBy(_ => -1),
      dockerHung' = S.mapBy(s => hungSet.contains(s)),
      queueTicket' = S.mapBy(_ => -1),
      nextTicket' = 0,
      inFlightAt' = S.mapBy(_ => -1),
      retryCount' = S.mapBy(_ => 0),
      healthy' = true,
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
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    queueTicket' = queueTicket,
    nextTicket' = nextTicket,
    inFlightAt' = inFlightAt,
    retryCount' = retryCount,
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
    dockerHung' = dockerHung,
    queueTicket' = queueTicket,
    nextTicket' = nextTicket,
    inFlightAt' = inFlightAt,
    retryCount' = retryCount,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "startUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  action finishUserWork(s: str): bool = all {
    activeUserWork.get(s),
    activeUserWork' = activeUserWork.set(s, false),
    lastActivity' = if (dbPhase.get(s) == "running") lastActivity.set(s, clock) else lastActivity,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    idleSec' = idleSec,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    queueTicket' = queueTicket,
    nextTicket' = nextTicket,
    inFlightAt' = inFlightAt,
    retryCount' = retryCount,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "finishUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  action reaperRecordDestroy(s: str): bool = {
    val r = computeReason(clock, expiresAt.get(s), lastActivity.get(s), idleSec.get(s), activeUserWork.get(s))
    val isFalseIdle = r == "idle" and not(isDueIdle(clock, lastActivity.get(s), idleSec.get(s), activeUserWork.get(s)))
    all {
      dbPhase.get(s) == "running",
      r != "",
      dbPhase' = dbPhase.set(s, "destroying"),
      dbEndReason' = dbEndReason.set(s, r),
      destroyRecordedAt' = destroyRecordedAt.set(s, clock),
      queueTicket' = queueTicket.set(s, nextTicket),
      nextTicket' = nextTicket + 1,
      falseIdleDestroyed' = if (isFalseIdle) falseIdleDestroyed.union(Set(s)) else falseIdleDestroyed,
      clock' = clock,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      expiredAt' = expiredAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerHung' = dockerHung,
      inFlightAt' = inFlightAt,
      retryCount' = retryCount,
      healthy' = healthy,
      lastAction' = "reaperRecordDestroy",
      lastParams' = { sbx: s, arg: r },
    }
  }

  action workerStart(s: str): bool = all {
    isQueueHead(s, queueTicket),
    activeWorkers(inFlightAt) < WORKERS,
    inFlightAt.get(s) == -1,
    queueTicket' = queueTicket.set(s, -1),
    inFlightAt' = inFlightAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    nextTicket' = nextTicket,
    retryCount' = retryCount,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "workerStart",
    lastParams' = { sbx: s, arg: "" },
  }

  action workerFinishOk(s: str): bool = all {
    inFlightAt.get(s) != -1,
    not(dockerHung.get(s)),
    inFlightAt' = inFlightAt.set(s, -1),
    runtimeExists' = runtimeExists.set(s, false),
    runtimeGoneAt' = if (runtimeGoneAt.get(s) == -1) runtimeGoneAt.set(s, clock) else runtimeGoneAt,
    dbPhase' = dbPhase.set(s, "expired"),
    clock' = clock,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    dockerHung' = dockerHung,
    queueTicket' = queueTicket,
    nextTicket' = nextTicket,
    retryCount' = retryCount,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "workerFinishOk",
    lastParams' = { sbx: s, arg: "" },
  }

  action workerReplyLost(s: str): bool = all {
    inFlightAt.get(s) != -1,
    not(dockerHung.get(s)),
    runtimeExists.get(s),
    inFlightAt' = inFlightAt.set(s, -1),
    runtimeExists' = runtimeExists.set(s, false),
    runtimeGoneAt' = runtimeGoneAt.set(s, clock),
    queueTicket' = queueTicket.set(s, nextTicket),
    nextTicket' = nextTicket + 1,
    retryCount' = retryCount.set(s, retryCount.get(s) + 1),
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    dockerHung' = dockerHung,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "workerReplyLost",
    lastParams' = { sbx: s, arg: "" },
  }

  action workerTimeout(s: str): bool = all {
    inFlightAt.get(s) != -1,
    dockerHung.get(s),
    clock - inFlightAt.get(s) >= CALL_TIMEOUT,
    inFlightAt' = inFlightAt.set(s, -1),
    queueTicket' = queueTicket.set(s, nextTicket),
    nextTicket' = nextTicket + 1,
    retryCount' = retryCount.set(s, retryCount.get(s) + 1),
    healthy' = false,
    clock' = clock,
    dbPhase' = dbPhase,
    dbEndReason' = dbEndReason,
    expiresAt' = expiresAt,
    lastActivity' = lastActivity,
    idleSec' = idleSec,
    activeUserWork' = activeUserWork,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "workerTimeout",
    lastParams' = { sbx: s, arg: "timeout" },
  }

  pure def dueActionWaiting(
    clk: int,
    phase: str -> str,
    exp: str -> int,
    act: str -> int,
    idle: str -> int,
    uw: str -> bool,
    hung: str -> bool,
    qt: str -> int,
    fl: str -> int
  ): bool =
    S.exists(s => phase.get(s) == "running" and isExpiredAt(clk, exp.get(s), act.get(s), idle.get(s), uw.get(s))) or
    (hasQueued(qt) and activeWorkers(fl) < WORKERS) or
    S.exists(s => fl.get(s) != -1 and not(hung.get(s))) or
    S.exists(s => fl.get(s) != -1 and hung.get(s) and clk - fl.get(s) >= CALL_TIMEOUT)

  action tick: bool = {
    val nextClk = clock + 1
    all {
      clock < MAX_CLOCK,
      not(dueActionWaiting(clock, dbPhase, expiresAt, lastActivity, idleSec, activeUserWork, dockerHung, queueTicket, inFlightAt)),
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
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerHung' = dockerHung,
      queueTicket' = queueTicket,
      nextTicket' = nextTicket,
      inFlightAt' = inFlightAt,
      retryCount' = retryCount,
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
      finishUserWork(s),
      reaperRecordDestroy(s),
      workerStart(s),
      workerFinishOk(s),
      workerReplyLost(s),
      workerTimeout(s),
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
      (expiredAt.get(s) != -1 and not(dockerHung.get(s))) implies (
        (runtimeGoneAt.get(s) != -1 and runtimeGoneAt.get(s) - expiredAt.get(s) <= RUNTIME_DEADLINE)
        or (clock - expiredAt.get(s) <= RUNTIME_DEADLINE)
      )
    )

  val inv3_no_false_idle_destroy = falseIdleDestroyed == Set()

  val inv3_hung_retries_and_unhealthy =
    S.forall(s =>
      (expiredAt.get(s) != -1 and dockerHung.get(s) and clock - expiredAt.get(s) > CALL_TIMEOUT) implies (
        not(healthy) and (inFlightAt.get(s) != -1 or queueTicket.get(s) != -1)
      )
    )

  // Witness for bounded steps=10: clock > CALL_TIMEOUT with hung retry, healthy==false, and responsive sandbox gone.
  val witness_record_and_hung =
    clock > CALL_TIMEOUT and not(healthy) and S.exists(s => destroyRecordedAt.get(s) != -1) and S.exists(s => runtimeGoneAt.get(s) != -1)

  // Witness for longer simulation past RUNTIME_DEADLINE (12).
  val witness_past_deadline_with_hung =
    clock > RUNTIME_DEADLINE and not(healthy) and S.exists(s => runtimeGoneAt.get(s) != -1)
}
