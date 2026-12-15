// Q2 (smallest fix): Admission vs Destroy ordering (INV-2, INV-5 interaction).
// Smallest design change:
// - Watchdog (maintenance=true) and all exec/file/snapshot admissions atomically check
//   sandboxes.state = 'running' inside the CreateExec SQLite transaction (e.g. INSERT ... SELECT
//   ... WHERE EXISTS (SELECT 1 FROM sandboxes WHERE id = ? AND state = 'running')).
module q2_admission_destroy_fixed {
  pure val OPS = Set("user_exec", "watchdog", "snapshot")

  type ActionParams = { op: str, arg: str }

  var sbxPhase: str
  var destroyRequested: bool
  var dockerAlive: bool
  var opStep: str -> str
  var admittedAfterDestroy: Set[str]
  var uncertainOrInterrupted: Set[str]
  var lastAction: str
  var lastParams: ActionParams

  action init = all {
    sbxPhase' = "running",
    destroyRequested' = false,
    dockerAlive' = true,
    opStep' = OPS.mapBy(_ => "idle"),
    admittedAfterDestroy' = Set(),
    uncertainOrInterrupted' = Set(),
    lastAction' = "init",
    lastParams' = { op: "", arg: "" },
  }

  action destroyRequest: bool = all {
    sbxPhase == "running",
    sbxPhase' = "destroying",
    destroyRequested' = true,
    dockerAlive' = dockerAlive,
    opStep' = opStep,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "destroyRequest",
    lastParams' = { op: "", arg: "requested" },
  }

  action destroyDocker: bool = all {
    sbxPhase == "destroying",
    dockerAlive,
    dockerAlive' = false,
    uncertainOrInterrupted' = uncertainOrInterrupted.union(OPS.filter(o => opStep.get(o) == "helper_running")),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    opStep' = opStep,
    admittedAfterDestroy' = admittedAfterDestroy,
    lastAction' = "destroyDocker",
    lastParams' = { op: "", arg: "" },
  }

  // Atomic admission for ALL ops (user_exec, watchdog, snapshot): checks state == 'running' atomically.
  action atomicAdmit(o: str): bool = all {
    opStep.get(o) == "idle",
    sbxPhase == "running",
    opStep' = opStep.set(o, "admitted"),
    admittedAfterDestroy' = if (destroyRequested) admittedAfterDestroy.union(Set(o)) else admittedAfterDestroy,
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "atomicAdmit",
    lastParams' = { op: o, arg: "" },
  }

  action atomicReject(o: str): bool = all {
    opStep.get(o) == "idle",
    sbxPhase != "running",
    opStep' = opStep.set(o, "rejected"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "atomicReject",
    lastParams' = { op: o, arg: "" },
  }

  action launchHelper(o: str): bool = all {
    opStep.get(o) == "admitted",
    dockerAlive,
    opStep' = opStep.set(o, "helper_running"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "launchHelper",
    lastParams' = { op: o, arg: "" },
  }

  action helperProvenComplete(o: str): bool = all {
    opStep.get(o) == "helper_running",
    dockerAlive,
    not(uncertainOrInterrupted.contains(o)),
    opStep' = opStep.set(o, "proven_complete"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "helperProvenComplete",
    lastParams' = { op: o, arg: "" },
  }

  action helperFail(o: str): bool = all {
    opStep.get(o) == "helper_running" or (opStep.get(o) == "admitted" and not(dockerAlive)),
    opStep' = opStep.set(o, "failed"),
    uncertainOrInterrupted' = uncertainOrInterrupted.union(Set(o)),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    lastAction' = "helperFail",
    lastParams' = { op: o, arg: "" },
  }

  action reportSuccess(o: str): bool = all {
    opStep.get(o) == "proven_complete",
    opStep' = opStep.set(o, "reported_success"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "reportSuccess",
    lastParams' = { op: o, arg: "" },
  }

  action step = any {
    destroyRequest,
    destroyDocker,
    nondet o = OPS.oneOf()
    any {
      atomicAdmit(o),
      atomicReject(o),
      launchHelper(o),
      helperProvenComplete(o),
      helperFail(o),
      reportSuccess(o),
    },
  }

  val inv2_no_admit_after_destroy = admittedAfterDestroy == Set()

  val inv2_no_uncertain_success =
    OPS.forall(o => uncertainOrInterrupted.contains(o) implies opStep.get(o) != "reported_success")

  val witness_pre_admitted_success =
    destroyRequested and opStep.get("user_exec") == "reported_success" and opStep.get("watchdog") == "rejected"
}
