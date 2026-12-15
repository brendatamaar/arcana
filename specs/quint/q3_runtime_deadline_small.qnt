// Q3 (focused small model, corrected): Per-sandbox destroy concurrency (no shared queue)
// with 4 hung + 1 responsive (slow) sandbox, proving NO starvation even when many sandboxes hang,
// plus health recovery after the last retry succeeds.
module q3_runtime_deadline_small {
  pure val S = Set("h1", "h2", "h3", "h4", "r1")
  pure val RECORD_DEADLINE = 1
  pure val CALL_TIMEOUT = 4
  pure val SLOW_DURATION = 2
  pure val RUNTIME_DEADLINE = 12
  pure val MAX_CLOCK = 15

  type ActionParams = { sbx: str, arg: str }

  var clock: int
  var dbPhase: str -> str
  var expiredAt: str -> int
  var destroyRecordedAt: str -> int
  var runtimeExists: str -> bool
  var runtimeGoneAt: str -> int
  var dockerBehavior: str -> str
  var inFlightAt: str -> int
  var failingSet: Set[str]
  var healthy: bool
  var lastAction: str
  var lastParams: ActionParams

  action init = all {
    clock' = 0,
    dbPhase' = S.mapBy(_ => "running"),
    expiredAt' = S.mapBy(_ => -1),
    destroyRecordedAt' = S.mapBy(_ => -1),
    runtimeExists' = S.mapBy(_ => true),
    runtimeGoneAt' = S.mapBy(_ => -1),
    // 4 hung sandboxes + 1 slow-but-responsive sandbox!
    dockerBehavior' = Map("h1" -> "hung", "h2" -> "hung", "h3" -> "hung", "h4" -> "hung", "r1" -> "slow"),
    inFlightAt' = S.mapBy(_ => -1),
    failingSet' = Set(),
    healthy' = true,
    lastAction' = "init",
    lastParams' = { sbx: "", arg: "" },
  }

  action reaperRecordDestroy(s: str): bool = all {
    dbPhase.get(s) == "running",
    clock >= 1,
    dbPhase' = dbPhase.set(s, "destroying"),
    destroyRecordedAt' = destroyRecordedAt.set(s, clock),
    clock' = clock,
    expiredAt' = expiredAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    inFlightAt' = inFlightAt,
    failingSet' = failingSet,
    healthy' = healthy,
    lastAction' = "reaperRecordDestroy",
    lastParams' = { sbx: s, arg: "ttl" },
  }

  action destroyStart(s: str): bool = all {
    dbPhase.get(s) == "destroying",
    inFlightAt.get(s) == -1,
    inFlightAt' = inFlightAt.set(s, clock),
    clock' = clock,
    dbPhase' = dbPhase,
    expiredAt' = expiredAt,
    destroyRecordedAt' = destroyRecordedAt,
    runtimeExists' = runtimeExists,
    runtimeGoneAt' = runtimeGoneAt,
    dockerBehavior' = dockerBehavior,
    failingSet' = failingSet,
    healthy' = healthy,
    lastAction' = "destroyStart",
    lastParams' = { sbx: s, arg: "" },
  }

  action destroyFinishOk(s: str): bool = {
    val beh = dockerBehavior.get(s)
    val nextFailing = failingSet.exclude(Set(s))
    all {
      inFlightAt.get(s) != -1,
      beh == "fast" or (beh == "slow" and clock - inFlightAt.get(s) >= SLOW_DURATION),
      inFlightAt' = inFlightAt.set(s, -1),
      runtimeExists' = runtimeExists.set(s, false),
      runtimeGoneAt' = if (runtimeGoneAt.get(s) == -1) runtimeGoneAt.set(s, clock) else runtimeGoneAt,
      dbPhase' = dbPhase.set(s, "expired"),
      failingSet' = nextFailing,
      healthy' = (nextFailing == Set()),
      clock' = clock,
      expiredAt' = expiredAt,
      destroyRecordedAt' = destroyRecordedAt,
      dockerBehavior' = dockerBehavior,
      lastAction' = "destroyFinishOk",
      lastParams' = { sbx: s, arg: beh },
    }
  }

  action destroyTimeout(s: str): bool = {
    val nextFailing = failingSet.union(Set(s))
    all {
      inFlightAt.get(s) != -1,
      dockerBehavior.get(s) == "hung",
      clock - inFlightAt.get(s) >= CALL_TIMEOUT,
      inFlightAt' = inFlightAt.set(s, -1),
      failingSet' = nextFailing,
      healthy' = false,
      clock' = clock,
      dbPhase' = dbPhase,
      expiredAt' = expiredAt,
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerBehavior' = dockerBehavior,
      lastAction' = "destroyTimeout",
      lastParams' = { sbx: s, arg: "timeout" },
    }
  }

  pure def dueWork(clk: int, phase: str -> str, beh: str -> str, fl: str -> int): bool =
    S.exists(s => phase.get(s) == "running" and clk >= 1) or
    S.exists(s => phase.get(s) == "destroying" and fl.get(s) == -1) or
    S.exists(s => fl.get(s) != -1 and (beh.get(s) == "fast" or (beh.get(s) == "slow" and clk - fl.get(s) >= SLOW_DURATION))) or
    S.exists(s => fl.get(s) != -1 and beh.get(s) == "hung" and clk - fl.get(s) >= CALL_TIMEOUT)

  action tick: bool = {
    val nextClk = clock + 1
    all {
      clock < MAX_CLOCK,
      not(dueWork(clock, dbPhase, dockerBehavior, inFlightAt)),
      clock' = nextClk,
      expiredAt' = S.mapBy(s => if (expiredAt.get(s) != -1) expiredAt.get(s) else if (nextClk >= 1) nextClk else -1),
      dbPhase' = dbPhase,
      destroyRecordedAt' = destroyRecordedAt,
      runtimeExists' = runtimeExists,
      runtimeGoneAt' = runtimeGoneAt,
      dockerBehavior' = dockerBehavior,
      inFlightAt' = inFlightAt,
      failingSet' = failingSet,
      healthy' = healthy,
      lastAction' = "tick",
      lastParams' = { sbx: "", arg: "" },
    }
  }

  action step = any {
    nondet s = S.oneOf()
    any {
      reaperRecordDestroy(s),
      destroyStart(s),
      destroyFinishOk(s),
      destroyTimeout(s),
    },
    tick,
  }

  val inv3_runtime_gone_on_time =
    (expiredAt.get("r1") != -1) implies (
      (runtimeGoneAt.get("r1") != -1 and runtimeGoneAt.get("r1") - expiredAt.get("r1") <= RUNTIME_DEADLINE)
      or (clock - expiredAt.get("r1") <= RUNTIME_DEADLINE)
    )

  val witness_4hung_1slow_ok =
    not(healthy) and runtimeGoneAt.get("r1") != -1 and runtimeGoneAt.get("r1") - expiredAt.get("r1") <= RUNTIME_DEADLINE
}
