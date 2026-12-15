// Q3 (current design): Reaper deadlines, starvation, and idle-activity race (INV-3).
// Covers: internal/orchestrator/maintenance.go (Reap, Maintain), lifecycle.go (Destroy, Activity).
//
// Time scaling (exact PRD ratio 5s : 60s = 1 : 12):
// - 1 tick = 5 seconds.
// - RECORD_DEADLINE = 1 tick (5s): destroy request must be recorded within 1 tick of expiry.
// - RUNTIME_DEADLINE = 12 ticks (60s): responsive Docker resources must be gone within 12 ticks.
//
// Clock assumption (no fairness required):
// - tick is blocked while any due reaper action is ready to fire (reaper idle with an expired
//   sandbox, or a responsive Docker destroy that has finished).
// - In the current sequential reaper, when the reaper is stuck in a hung Docker destroy call
//   (no per-call deadline), NO reaper action is enabled, so tick advances past all deadlines!
module q3_reaper_deadline_current {
  pure val S = Set("s1", "s2", "s3")
  pure val RECORD_DEADLINE = 1
  pure val RUNTIME_DEADLINE = 12
  pure val MAX_CLOCK = 15

  type ActionParams = { sbx: str, arg: str }

  var clock: int
  // phase: "running" | "destroying" | "expired"
  var dbPhase: str -> str
  var dbEndReason: str -> str
  var expiresAt: str -> int
  var lastActivity: str -> int
  var idleSec: str -> int
  var activeUserWork: str -> bool    // true while a user exec or file transfer is running (watchdog does NOT set this)
  var expiredAt: str -> int          // -1 if not yet expired
  var destroyRecordedAt: str -> int  // -1 if not yet recorded
  var runtimeExists: str -> bool
  var runtimeGoneAt: str -> int      // -1 if still exists
  var dockerHung: str -> bool        // whether Docker destroy hangs for this sandbox
  // Sequential reaper state (models maintenance.go:Reap single loop)
  var reaperBusy: str                // "" or sandbox ID currently being processed
  var reaperReadReason: str          // reason computed at ListActiveSandboxes read
  var reaperStage: str               // "idle" | "read" | "calling_docker"
  var healthy: bool
  var falseIdleDestroyed: Set[str]
  var lastAction: str
  var lastParams: ActionParams

  // PRD + owner decision: running user exec or file transfer counts as activity (watchdog does not).
  // Current code ignores activeUserWork and only checks last_activity_at at read time!
  pure def isTrulyDueIdle(now: int, act: int, idle: int, userWork: bool): bool =
    not(userWork) and idle > 0 and now >= act + idle

  pure def isDueIdle(now: int, act: int, idle: int): bool =
    idle > 0 and now >= act + idle

  pure def isExpiredAt(now: int, exp: int, act: int, idle: int): bool =
    now >= exp or isDueIdle(now, act, idle)

  pure def computeReason(now: int, exp: int, act: int, idle: int): str =
    if (now >= exp) "ttl"
    else if (isDueIdle(now, act, idle)) "idle"
    else ""

  action init = all {
    clock' = 0,
    dbPhase' = S.mapBy(_ => "running"),
    dbEndReason' = S.mapBy(_ => ""),
    // s1 expires by TTL at tick 1; s2 expires by idle at tick 1 (TTL at 10); s3 expires by TTL at tick 1
    expiresAt' = Map("s1" -> 1, "s2" -> 10, "s3" -> 1),
    lastActivity' = S.mapBy(_ => 0),
    idleSec' = Map("s1" -> 0, "s2" -> 1, "s3" -> 0),
    activeUserWork' = S.mapBy(_ => false),
    expiredAt' = S.mapBy(_ => -1),
    destroyRecordedAt' = S.mapBy(_ => -1),
    runtimeExists' = S.mapBy(_ => true),
    runtimeGoneAt' = S.mapBy(_ => -1),
    dockerHung' = Map("s1" -> true, "s2" -> false, "s3" -> false),
    reaperBusy' = "",
    reaperReadReason' = "",
    reaperStage' = "idle",
    healthy' = true,
    falseIdleDestroyed' = Set(),
    lastAction' = "init",
    lastParams' = { sbx: "", arg: "" },
  }

  // Activity arrives on a running sandbox (Activity / Keepalive / Exec) before destroy is committed.
  action recordActivity(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock < expiresAt.get(s),
    lastActivity.get(s) < clock,
    lastActivity' = lastActivity.set(s, clock),
    // Activity resets idle expiry if it was only idle-expired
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
    reaperBusy' = reaperBusy,
    reaperReadReason' = reaperReadReason,
    reaperStage' = reaperStage,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "recordActivity",
    lastParams' = { sbx: s, arg: "" },
  }

  // User exec or file transfer starts (counts as activity; watchdog scan does NOT).
  action startUserWork(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock < expiresAt.get(s),
    not(activeUserWork.get(s)),
    activeUserWork' = activeUserWork.set(s, true),
    lastActivity' = lastActivity.set(s, clock),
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
    reaperBusy' = reaperBusy,
    reaperReadReason' = reaperReadReason,
    reaperStage' = reaperStage,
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
    reaperBusy' = reaperBusy,
    reaperReadReason' = reaperReadReason,
    reaperStage' = reaperStage,
    healthy' = healthy,
    falseIdleDestroyed' = falseIdleDestroyed,
    lastAction' = "finishUserWork",
    lastParams' = { sbx: s, arg: "" },
  }

  // Reaper reads an expired row from ListActiveSandboxes (maintenance.go:126-127).
  action reaperReadRow(s: str): bool = {
    val r = computeReason(clock, expiresAt.get(s), lastActivity.get(s), idleSec.get(s))
    all {
      reaperStage == "idle",
      dbPhase.get(s) == "running",
      r != "",
      reaperBusy' = s,
      reaperReadReason' = r,
      reaperStage' = "read",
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
      healthy' = healthy,
      falseIdleDestroyed' = falseIdleDestroyed,
      lastAction' = "reaperReadRow",
      lastParams' = { sbx: s, arg: r },
    }
  }

  // Current code commits Destroying with UpdateSandboxState WHERE id=? AND state='running'
  // (does NOT re-check last_activity_at for idle!), then immediately calls driver.Destroy synchronously!
  action reaperCommitAndCallDocker: bool = {
    val s = reaperBusy
    val isFalseIdle = reaperReadReason == "idle" and not(isTrulyDueIdle(clock, lastActivity.get(s), idleSec.get(s), activeUserWork.get(s)))
    all {
      reaperStage == "read",
      dbPhase.get(s) == "running",
      dbPhase' = dbPhase.set(s, "destroying"),
      dbEndReason' = dbEndReason.set(s, reaperReadReason),
      destroyRecordedAt' = destroyRecordedAt.set(s, clock),
      falseIdleDestroyed' = if (isFalseIdle) falseIdleDestroyed.union(Set(s)) else falseIdleDestroyed,
      reaperStage' = "calling_docker",
      clock' = clock,
      expiresAt' = expiresAt,
      lastActivity' = lastActivity,
      idleSec' = idleSec,
      activeUserWork' = activeUserWork,
      expiredAt' = expiredAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerHung' = dockerHung,
      reaperBusy' = reaperBusy,
      reaperReadReason' = reaperReadReason,
      healthy' = healthy,
      lastAction' = "reaperCommitAndCallDocker",
      lastParams' = { sbx: s, arg: reaperReadReason },
    }
  }

  // Responsive Docker finishes Destroy and transitions DB to expired.
  action reaperDockerOk: bool = {
    val s = reaperBusy
    all {
      reaperStage == "calling_docker",
      not(dockerHung.get(s)),
      runtimeExists' = runtimeExists.set(s, false),
      runtimeGoneAt' = runtimeGoneAt.set(s, clock),
      dbPhase' = dbPhase.set(s, "expired"),
      reaperBusy' = "",
      reaperReadReason' = "",
      reaperStage' = "idle",
      clock' = clock,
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
      lastAction' = "reaperDockerOk",
      lastParams' = { sbx: s, arg: "" },
    }
  }

  // Responsive Docker did the work, but reply was lost: runtime is gone, DB stays destroying.
  action reaperDockerReplyLost: bool = {
    val s = reaperBusy
    all {
      reaperStage == "calling_docker",
      not(dockerHung.get(s)),
      runtimeExists' = runtimeExists.set(s, false),
      runtimeGoneAt' = runtimeGoneAt.set(s, clock),
      reaperBusy' = "",
      reaperReadReason' = "",
      reaperStage' = "idle",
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
      lastAction' = "reaperDockerReplyLost",
      lastParams' = { sbx: s, arg: "" },
    }
  }

  // Clock advances only when no immediate non-hung reaper action is due.
  pure def dueActionWaiting(
    clk: int,
    phase: str -> str,
    exp: str -> int,
    act: str -> int,
    idle: str -> int,
    hung: str -> bool,
    stage: str,
    busy: str
  ): bool =
    (stage == "read") or
    (stage == "calling_docker" and not(hung.get(busy))) or
    (stage == "idle" and S.exists(s => phase.get(s) == "running" and isExpiredAt(clk, exp.get(s), act.get(s), idle.get(s))))

  action tick: bool = {
    val nextClk = clock + 1
    all {
      clock < MAX_CLOCK,
      not(dueActionWaiting(clock, dbPhase, expiresAt, lastActivity, idleSec, dockerHung, reaperStage, reaperBusy)),
      clock' = nextClk,
      expiredAt' = S.mapBy(s =>
        if (expiredAt.get(s) != -1) expiredAt.get(s)
        else if (dbPhase.get(s) == "running" and isExpiredAt(nextClk, expiresAt.get(s), lastActivity.get(s), idleSec.get(s))) nextClk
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
      reaperBusy' = reaperBusy,
      reaperReadReason' = reaperReadReason,
      reaperStage' = reaperStage,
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
      reaperReadRow(s),
    },
    reaperCommitAndCallDocker,
    reaperDockerOk,
    reaperDockerReplyLost,
    tick,
  }

  // INV-3a: Every expired sandbox has destroy recorded within RECORD_DEADLINE (5s = 1 tick).
  val inv3_record_on_time =
    S.forall(s =>
      (expiredAt.get(s) != -1) implies (
        (destroyRecordedAt.get(s) != -1 and destroyRecordedAt.get(s) - expiredAt.get(s) <= RECORD_DEADLINE)
        or (clock - expiredAt.get(s) <= RECORD_DEADLINE)
      )
    )

  // INV-3b: Every responsive expired sandbox has runtime resources gone within RUNTIME_DEADLINE (60s = 12 ticks).
  val inv3_runtime_gone_on_time =
    S.forall(s =>
      (expiredAt.get(s) != -1 and not(dockerHung.get(s))) implies (
        (runtimeGoneAt.get(s) != -1 and runtimeGoneAt.get(s) - expiredAt.get(s) <= RUNTIME_DEADLINE)
        or (clock - expiredAt.get(s) <= RUNTIME_DEADLINE)
      )
    )

  // INV-3c (new): A sandbox is never destroyed as idle if activity was recorded before destroy committed.
  val inv3_no_false_idle_destroy = falseIdleDestroyed == Set()

  // INV-3d: If any sandbox is hung past deadline, server reports unhealthy.
  val inv3_hung_reports_unhealthy =
    S.forall(s =>
      (expiredAt.get(s) != -1 and dockerHung.get(s) and clock - expiredAt.get(s) > 2) implies not(healthy)
    )

  // Reachability witness: clock passes RUNTIME_DEADLINE (12).
  val witness_past_deadline = clock > RUNTIME_DEADLINE
}
