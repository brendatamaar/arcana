// Q4 (focused small model): Create deadline (INV-4b).
// Minimal single-sandbox model for Apalache bounded verification of the 2-minute create deadline
// (CREATE_DEADLINE = 2 ticks, 1 tick = 60s), including cancellable and uncancellable creates.
//
// Clock assumption (no fairness required):
// - tick is blocked while a create hit CREATE_DEADLINE and is not yet cancelling, or while a
//   cancellable create is in "cancelling" and has not stopped yet.
module q4_create_deadline_small {
  pure val CREATE_DEADLINE = 2
  pure val MAX_CLOCK = 5

  type ActionParams = { arg: str }

  var clock: int
  // "none" | "waiting_gate" | "creating_res" | "cancelling" | "stopped"
  var stage: str
  var startedAt: int
  var uncancellable: bool
  var healthy: bool
  var lastAction: str
  var lastParams: ActionParams

  action init = all {
    nondet u = Set(false, true).oneOf()
    all {
      clock' = 0,
      stage' = "none",
      startedAt' = -1,
      uncancellable' = u,
      healthy' = true,
      lastAction' = "init",
      lastParams' = { arg: "" },
    }
  }

  action createStart: bool = all {
    stage == "none",
    stage' = "waiting_gate",
    startedAt' = clock,
    clock' = clock,
    uncancellable' = uncancellable,
    healthy' = healthy,
    lastAction' = "createStart",
    lastParams' = { arg: "" },
  }

  action createEnterDriver: bool = all {
    stage == "waiting_gate",
    stage' = "creating_res",
    clock' = clock,
    startedAt' = startedAt,
    uncancellable' = uncancellable,
    healthy' = healthy,
    lastAction' = "createEnterDriver",
    lastParams' = { arg: "" },
  }

  action createCancelDeadline: bool = all {
    stage == "waiting_gate" or stage == "creating_res",
    clock - startedAt >= CREATE_DEADLINE,
    stage' = "cancelling",
    healthy' = if (uncancellable) false else healthy,
    clock' = clock,
    startedAt' = startedAt,
    uncancellable' = uncancellable,
    lastAction' = "createCancelDeadline",
    lastParams' = { arg: "create_timeout" },
  }

  action createStop: bool = all {
    (stage == "cancelling" and not(uncancellable)) or stage == "creating_res",
    stage' = "stopped",
    clock' = clock,
    startedAt' = startedAt,
    uncancellable' = uncancellable,
    healthy' = healthy,
    lastAction' = "createStop",
    lastParams' = { arg: "" },
  }

  pure def dueWork(clk: int, st: str, stAt: int, unc: bool): bool =
    ((st == "waiting_gate" or st == "creating_res") and clk - stAt >= CREATE_DEADLINE) or
    (st == "cancelling" and not(unc))

  action tick: bool = all {
    clock < MAX_CLOCK,
    not(dueWork(clock, stage, startedAt, uncancellable)),
    clock' = clock + 1,
    stage' = stage,
    startedAt' = startedAt,
    uncancellable' = uncancellable,
    healthy' = healthy,
    lastAction' = "tick",
    lastParams' = { arg: "" },
  }

  action step = any {
    createStart,
    createEnterDriver,
    createCancelDeadline,
    createStop,
    tick,
  }

  // INV-4b: No active create holds ownership past CREATE_DEADLINE (2 ticks = 2m) unless marked unhealthy.
  val inv4_create_deadline =
    (stage != "none" and stage != "stopped" and startedAt != -1) implies
      (clock - startedAt <= CREATE_DEADLINE or not(healthy))

  // Witness: reaches past CREATE_DEADLINE with both stopped and uncancellable paths reachable.
  val witness_past_create_deadline =
    clock > CREATE_DEADLINE and stage == "stopped"
}
