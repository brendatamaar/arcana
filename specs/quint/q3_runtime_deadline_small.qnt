// Q3 (focused small model): Runtime destroy deadline under starvation (INV-3b).
// Minimal 2-sandbox, 1-worker model preserving exact PRD ratio 5s : 60s = 1 : 12
// (RECORD_DEADLINE = 1, RUNTIME_DEADLINE = 12, CALL_TIMEOUT = 4 ticks = 20s) with
// hung >= WORKERS (s1 hung, WORKERS=1) and expired > WORKERS (s1, s2 both expire at tick 1).
//
// Clock assumption (no fairness required):
// - tick is blocked while any due reaper/worker action is waiting.
module q3_runtime_deadline_small {
  pure val S = Set("s1", "s2")
  pure val WORKERS = 1
  pure val RECORD_DEADLINE = 1
  pure val CALL_TIMEOUT = 4
  pure val RUNTIME_DEADLINE = 12
  pure val MAX_CLOCK = 14

  type ActionParams = { sbx: str, arg: str }

  var clock: int
  var dbPhase: str -> str
  var expiredAt: str -> int
  var destroyRecordedAt: str -> int
  var runtimeExists: str -> bool
  var runtimeGoneAt: str -> int
  var dockerHung: str -> bool
  var queueTicket: str -> int
  var nextTicket: int
  var inFlightAt: str -> int
  var healthy: bool
  var lastAction: str
  var lastParams: ActionParams

  pure def activeWorkers(fl: str -> int): int =
    S.filter(s => fl.get(s) != -1).size()

  pure def hasQueued(qt: str -> int): bool =
    S.exists(s => qt.get(s) != -1)

  pure def isQueueHead(s: str, qt: str -> int): bool =
    qt.get(s) != -1 and S.forall(o => qt.get(o) == -1 or qt.get(s) <= qt.get(o))

  action init = all {
    nondet h1 = Set(false, true).oneOf()
    nondet h2 = Set(false, true).oneOf()
    all {
      clock' = 0,
      dbPhase' = S.mapBy(_ => "running"),
      expiredAt' = S.mapBy(_ => -1),
      destroyRecordedAt' = S.mapBy(_ => -1),
      runtimeExists' = S.mapBy(_ => true),
      runtimeGoneAt' = S.mapBy(_ => -1),
      dockerHung' = Map("s1" -> h1, "s2" -> h2),
      queueTicket' = S.mapBy(_ => -1),
      nextTicket' = 0,
      inFlightAt' = S.mapBy(_ => -1),
      healthy' = true,
      lastAction' = "init",
      lastParams' = { sbx: "", arg: "" },
    }
  }

  action reaperRecordDestroy(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock >= 1,
    dbPhase' = dbPhase.set(s, "destroying"),
    destroyRecordedAt' = destroyRecordedAt.set(s, clock),
    queueTicket' = queueTicket.set(s, nextTicket),
    nextTicket' = nextTicket + 1,
    clock' = clock,
    expiredAt' = expiredAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    inFlightAt' = inFlightAt,
    healthy' = healthy,
    lastAction' = "reaperRecordDestroy",
    lastParams' = { sbx: s, arg: "ttl" },
  }

  action workerStart(s: str): bool = all {
    isQueueHead(s, queueTicket),
    activeWorkers(inFlightAt) < WORKERS,
    inFlightAt.get(s) == -1,
    queueTicket' = queueTicket.set(s, -1),
    inFlightAt' = inFlightAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    nextTicket' = nextTicket,
    healthy' = healthy,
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
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    dockerHung' = dockerHung,
    queueTicket' = queueTicket,
    nextTicket' = nextTicket,
    healthy' = healthy,
    lastAction' = "workerFinishOk",
    lastParams' = { sbx: s, arg: "" },
  }

  action workerTimeout(s: str): bool = all {
    inFlightAt.get(s) != -1,
    dockerHung.get(s),
    clock - inFlightAt.get(s) >= CALL_TIMEOUT,
    inFlightAt' = inFlightAt.set(s, -1),
    queueTicket' = queueTicket.set(s, nextTicket),
    nextTicket' = nextTicket + 1,
    healthy' = false,
    clock' = clock,
    dbPhase' = dbPhase,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerHung' = dockerHung,
    lastAction' = "workerTimeout",
    lastParams' = { sbx: s, arg: "timeout" },
  }

  pure def dueWork(clk: int, phase: str -> str, hung: str -> bool, qt: str -> int, fl: str -> int): bool =
    S.exists(s => phase.get(s) == "running" and clk >= 1) or
    (hasQueued(qt) and activeWorkers(fl) < WORKERS) or
    S.exists(s => fl.get(s) != -1 and not(hung.get(s))) or
    S.exists(s => fl.get(s) != -1 and hung.get(s) and clk - fl.get(s) >= CALL_TIMEOUT)

  action tick: bool = {
    val nextClk = clock + 1
    all {
      clock < MAX_CLOCK,
      not(dueWork(clock, dbPhase, dockerHung, queueTicket, inFlightAt)),
      clock' = nextClk,
      expiredAt' = S.mapBy(s => if (expiredAt.get(s) != -1) expiredAt.get(s) else if (nextClk >= 1) nextClk else -1),
      dbPhase' = dbPhase,
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerHung' = dockerHung,
      queueTicket' = queueTicket,
      nextTicket' = nextTicket,
      inFlightAt' = inFlightAt,
      healthy' = healthy,
      lastAction' = "tick",
      lastParams' = { sbx: "", arg: "" },
    }
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      reaperRecordDestroy(s),
      workerStart(s),
      workerFinishOk(s),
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

  val inv3_hung_retries_and_unhealthy =
    S.forall(s =>
      (expiredAt.get(s) != -1 and dockerHung.get(s) and clock - expiredAt.get(s) > CALL_TIMEOUT) implies (
        not(healthy) and (inFlightAt.get(s) != -1 or queueTicket.get(s) != -1)
      )
    )

  val witness_past_runtime_deadline =
    clock > RUNTIME_DEADLINE and not(healthy) and S.exists(s => runtimeGoneAt.get(s) != -1)
}
