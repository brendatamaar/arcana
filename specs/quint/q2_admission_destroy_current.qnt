// Q2 (current design): Admission vs Destroy ordering (INV-2, INV-5 interaction).
// Covers: internal/orchestrator/lifecycle.go (Destroy, Activity), maintenance.go (execActivity, Watch),
// exec.go (executePlan, superviseExec), snapshot.go (CreateSnapshot).
//
// Definitions:
// - "destroy requested" = committed DB change to "destroying" (destroyRequested == true).
// - "admitted" = the moment of the admission state check (execActivity / CreateExec).
// - Work proven complete BEFORE interruption may report success; interrupted/uncertain work may not.
module q2_admission_destroy_current {
  pure val OPS = Set("user_exec", "watchdog", "snapshot")

  type ActionParams = { op: str, arg: str }

  var sbxPhase: str
  var destroyRequested: bool
  var dockerAlive: bool
  // per-op: "idle" | "prechecked" | "admitted" | "helper_running" | "proven_complete" | "reported_success" | "rejected" | "failed"
  var opStep: str -> str
  var admittedAfterDestroy: Set[str]
  var launchedAfterDestroy: Set[str]
  var uncertainOrInterrupted: Set[str]
  var lastAction: str
  var lastParams: ActionParams

  action init = all {
    sbxPhase' = "running",
    destroyRequested' = false,
    dockerAlive' = true,
    opStep' = OPS.mapBy(_ => "idle"),
    admittedAfterDestroy' = Set(),
    launchedAfterDestroy' = Set(),
    uncertainOrInterrupted' = Set(),
    lastAction' = "init",
    lastParams' = { op: "", arg: "" },
  }

  // Destroy commits state = 'destroying' in SQLite.
  action destroyRequest: bool = all {
    sbxPhase == "running",
    sbxPhase' = "destroying",
    destroyRequested' = true,
    dockerAlive' = dockerAlive,
    opStep' = opStep,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "destroyRequest",
    lastParams' = { op: "", arg: "requested" },
  }

  // Docker removes the container; any running helper is interrupted.
  action destroyDocker: bool = all {
    sbxPhase == "destroying",
    dockerAlive,
    dockerAlive' = false,
    uncertainOrInterrupted' = uncertainOrInterrupted.union(OPS.filter(o => opStep.get(o) == "helper_running")),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    opStep' = opStep,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    lastAction' = "destroyDocker",
    lastParams' = { op: "", arg: "" },
  }

  // User exec/file: atomic TouchSandbox WHERE state='running' (lifecycle.go:394).
  action userAdmitTouch: bool = all {
    opStep.get("user_exec") == "idle",
    sbxPhase == "running",
    opStep' = opStep.set("user_exec", "admitted"),
    admittedAfterDestroy' = if (destroyRequested) admittedAfterDestroy.union(Set("user_exec")) else admittedAfterDestroy,
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "userAdmitTouch",
    lastParams' = { op: "user_exec", arg: "" },
  }

  // Watchdog (maintenance=true): calls s.Get (non-atomic read) in execActivity (maintenance.go:22).
  action watchdogReadRunning: bool = all {
    opStep.get("watchdog") == "idle",
    sbxPhase == "running",
    opStep' = opStep.set("watchdog", "prechecked"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "watchdogReadRunning",
    lastParams' = { op: "watchdog", arg: "" },
  }

  // Watchdog proceeds to CreateExec without an atomic state='running' check!
  action watchdogCreateExec: bool = all {
    opStep.get("watchdog") == "prechecked",
    opStep' = opStep.set("watchdog", "admitted"),
    admittedAfterDestroy' = if (destroyRequested) admittedAfterDestroy.union(Set("watchdog")) else admittedAfterDestroy,
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "watchdogCreateExec",
    lastParams' = { op: "watchdog", arg: "" },
  }

  // Snapshot: calls s.Get (snapshot.go:124), reserves budget, then later calls fileExec -> TouchSandbox.
  action snapshotPrecheck: bool = all {
    opStep.get("snapshot") == "idle",
    sbxPhase == "running",
    opStep' = opStep.set("snapshot", "prechecked"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "snapshotPrecheck",
    lastParams' = { op: "snapshot", arg: "" },
  }

  action snapshotAdmitTouch: bool = all {
    opStep.get("snapshot") == "prechecked",
    sbxPhase == "running",
    opStep' = opStep.set("snapshot", "admitted"),
    admittedAfterDestroy' = if (destroyRequested) admittedAfterDestroy.union(Set("snapshot")) else admittedAfterDestroy,
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "snapshotAdmitTouch",
    lastParams' = { op: "snapshot", arg: "" },
  }

  // Launch helper (no state re-check between admission and helper launch in current code).
  action launchHelper(o: str): bool = all {
    opStep.get(o) == "admitted",
    dockerAlive,
    opStep' = opStep.set(o, "helper_running"),
    launchedAfterDestroy' = if (destroyRequested) launchedAfterDestroy.union(Set(o)) else launchedAfterDestroy,
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "launchHelper",
    lastParams' = { op: o, arg: "" },
  }

  // Helper finishes with proven status BEFORE container dies / interruption.
  action helperProvenComplete(o: str): bool = all {
    opStep.get(o) == "helper_running",
    dockerAlive,
    not(uncertainOrInterrupted.contains(o)),
    opStep' = opStep.set(o, "proven_complete"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "helperProvenComplete",
    lastParams' = { op: o, arg: "" },
  }

  // Helper fails or is uncertain (execStep -> exec_uncertain).
  action helperFail(o: str): bool = all {
    opStep.get(o) == "helper_running" or (opStep.get(o) == "admitted" and not(dockerAlive)),
    opStep' = opStep.set(o, "failed"),
    uncertainOrInterrupted' = uncertainOrInterrupted.union(Set(o)),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    lastAction' = "helperFail",
    lastParams' = { op: o, arg: "" },
  }

  // Report success (only allowed if proven_complete).
  action reportSuccess(o: str): bool = all {
    opStep.get(o) == "proven_complete",
    opStep' = opStep.set(o, "reported_success"),
    sbxPhase' = sbxPhase,
    destroyRequested' = destroyRequested,
    dockerAlive' = dockerAlive,
    admittedAfterDestroy' = admittedAfterDestroy,
    launchedAfterDestroy' = launchedAfterDestroy,
    uncertainOrInterrupted' = uncertainOrInterrupted,
    lastAction' = "reportSuccess",
    lastParams' = { op: o, arg: "" },
  }

  action step = any {
    destroyRequest,
    destroyDocker,
    userAdmitTouch,
    watchdogReadRunning,
    watchdogCreateExec,
    snapshotPrecheck,
    snapshotAdmitTouch,
    nondet o = OPS.oneOf()
    any {
      launchHelper(o),
      helperProvenComplete(o),
      helperFail(o),
      reportSuccess(o),
    },
  }

  // INV-2: Nothing is admitted after destroy is requested.
  val inv2_no_admit_after_destroy = admittedAfterDestroy == Set()

  // INV-2 + INV-5: Interrupted or uncertain work never reports success.
  val inv2_no_uncertain_success =
    OPS.forall(o => uncertainOrInterrupted.contains(o) implies opStep.get(o) != "reported_success")

  // Reachability witness: pre-admitted work proven complete before destroy can still report success.
  val witness_pre_admitted_success =
    destroyRequested and opStep.get("user_exec") == "reported_success"
}
