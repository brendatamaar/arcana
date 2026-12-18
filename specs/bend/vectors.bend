import Base
import ./model.bend as M

def bool_str(b: Bool) -> String:
  match b:
    case True{}:
      "true"
    case False{}:
      "false"

def phase_str(p: M.Phase) -> String:
  match p:
    case M.Creating{}:
      "creating"
    case M.Running{}:
      "running"
    case M.Destroying{}:
      "destroying"
    case M.Destroyed{}:
      "destroyed"
    case M.Failed{}:
      "failed"
    case M.Expired{}:
      "expired"

def ev_str(e: M.LifecycleEvent) -> String:
  match e:
    case M.EvCreated{}:
      "created"
    case M.EvCreateFailed{}:
      "create_failed"
    case M.EvDestroyRequested{}:
      "destroy_requested"
    case M.EvDestroyedInstance{}:
      "destroyed_instance"
    case M.EvExpiredInstance{}:
      "expired_instance"
    case M.EvLostInstance{}:
      "lost_instance"

def exec_state_str(s: M.ExecState) -> String:
  match s:
    case M.ExecRunning{}:
      "running"
    case M.ExecCancelling{}:
      "cancelling"
    case M.ExecAwaitCancel{}:
      "await_cancel"
    case M.ExecAwaitCommand{}:
      "await_command"
    case M.ExecCompleted{}:
      "completed"
    case M.ExecNotStarted{}:
      "not_started"
    case M.ExecFailed{M.FailUncertain{}}:
      "failed_uncertain"
    case M.ExecFailed{M.FailDeadline{}}:
      "failed_deadline"

def exec_in_str(i: M.ExecInput) -> String:
  match i:
    case M.InCommandCompleted{}:
      "command_completed"
    case M.InCancellationCompleted{}:
      "cancellation_completed"
    case M.InClientCancelled{}:
      "client_cancelled"
    case M.InHelperFailed{}:
      "helper_failed"
    case M.InNeverStarted{}:
      "never_started"
    case M.InHardDeadline{}:
      "hard_deadline"

def exec_cmd_str(c: M.ExecCmd) -> String:
  match c:
    case M.CmdNone{}:
      "none"
    case M.CmdCancelAndSchedule{}:
      "cancel_and_schedule"
    case M.CmdPersist{}:
      "persist"
    case M.CmdClose{}:
      "close"
    case M.CmdDestroy{M.FailUncertain{}}:
      "destroy_uncertain"
    case M.CmdDestroy{M.FailDeadline{}}:
      "destroy_deadline"

def rec_str(a: M.ReconcileAct) -> String:
  match a:
    case M.KeepInstance{}:
      "keep"
    case M.RemoveOrphan{}:
      "remove_orphan"
    case M.MarkLost{}:
      "mark_lost"
    case M.ResumeDestroy{}:
      "resume_destroy"
    case M.RemoveInterrupted{}:
      "remove_interrupted"

def exp_str(e: M.Expiry) -> String:
  match e:
    case M.ExpNone{}:
      "none"
    case M.ExpTTL{}:
      "ttl"
    case M.ExpIdle{}:
      "idle"

def acc_str(a: M.AccessDecision) -> String:
  match a:
    case M.AccessAllow{}:
      "allow"
    case M.AccessNotFound{}:
      "not_found"

def join(xs: List<&1, String>) -> String:
  match xs:
    case []:
      ""
    case x <> rest:
      String.append(x, join(rest))

def all_phases() -> List<&1, M.Phase>:
  [M.Creating{}, M.Running{}, M.Destroying{}, M.Destroyed{}, M.Failed{}, M.Expired{}]

def all_events() -> List<&1, M.LifecycleEvent>:
  [M.EvCreated{}, M.EvCreateFailed{}, M.EvDestroyRequested{}, M.EvDestroyedInstance{}, M.EvExpiredInstance{}, M.EvLostInstance{}]

def fmt_step_res(p: M.Phase, e: M.LifecycleEvent, r: M.StepResult) -> String:
  match r:
    case M.StepResult{n, pers, _, _}:
      join(["STEP ", phase_str(p), " ", ev_str(e), " ", phase_str(n), " ", bool_str(pers), "\n"])

def fmt_step_pair(+p: M.Phase, +e: M.LifecycleEvent) -> String:
  fmt_step_res(p, e, M.step(p, e))

def emit_step_for(+p: M.Phase, es: List<&1, M.LifecycleEvent>) -> String:
  match es:
    case []:
      ""
    case e <> rest:
      String.append(fmt_step_pair(p, e), emit_step_for(p, rest))

def emit_steps(ps: List<&1, M.Phase>) -> String:
  match ps:
    case []:
      ""
    case p <> rest:
      String.append(emit_step_for(p, all_events()), emit_steps(rest))

def all_exec_states() -> List<&1, M.ExecState>:
  [M.ExecRunning{}, M.ExecCancelling{}, M.ExecAwaitCancel{}, M.ExecAwaitCommand{}, M.ExecCompleted{}, M.ExecNotStarted{}, M.ExecFailed{M.FailUncertain{}}, M.ExecFailed{M.FailDeadline{}}]

def all_exec_inputs() -> List<&1, M.ExecInput>:
  [M.InCommandCompleted{}, M.InCancellationCompleted{}, M.InClientCancelled{}, M.InHelperFailed{}, M.InNeverStarted{}, M.InHardDeadline{}]

def fmt_exec_res(s: M.ExecState, i: M.ExecInput, r: M.ExecStepResult) -> String:
  match r:
    case M.ExecStepResult{n, c}:
      join(["EXEC ", exec_state_str(s), " ", exec_in_str(i), " ", exec_state_str(n), " ", exec_cmd_str(c), "\n"])

def fmt_exec_pair(+s: M.ExecState, +i: M.ExecInput) -> String:
  fmt_exec_res(s, i, M.exec_step(s, i))

def emit_exec_for(+s: M.ExecState, ins: List<&1, M.ExecInput>) -> String:
  match ins:
    case []:
      ""
    case i <> rest:
      String.append(fmt_exec_pair(s, i), emit_exec_for(s, rest))

def emit_execs(ss: List<&1, M.ExecState>) -> String:
  match ss:
    case []:
      ""
    case s <> rest:
      String.append(emit_exec_for(s, all_exec_inputs()), emit_execs(rest))

def emit_rec_one(+p: M.Phase, +pres: Bool, +intr: Bool) -> String:
  join(["RECONCILE ", phase_str(p), " ", bool_str(pres), " ", bool_str(intr), " ", rec_str(M.reconcile_decision(p, pres, intr)), "\n"])

def emit_rec_for(+p: M.Phase) -> String:
  join([
    emit_rec_one(p, False{}, False{}),
    emit_rec_one(p, False{}, True{}),
    emit_rec_one(p, True{}, False{}),
    emit_rec_one(p, True{}, True{}),
  ])

def emit_reconciles(ps: List<&1, M.Phase>) -> String:
  match ps:
    case []:
      ""
    case p <> rest:
      String.append(emit_rec_for(p), emit_reconciles(rest))

def emit_exp_one(+p: M.Phase, lbl: String, now: Nat, expires: Nat, act: Nat, idle: Nat) -> String:
  r = M.expiry_reason(p, now, expires, act, idle)
  join(["EXPIRY ", phase_str(p), " ", lbl, " ", exp_str(r), "\n"])

def emit_exp_for(+p: M.Phase) -> String:
  join([
    emit_exp_one(p, "5 10 0 0", 5n, 10n, 0n, 0n),
    emit_exp_one(p, "10 10 0 0", 10n, 10n, 0n, 0n),
    emit_exp_one(p, "11 10 0 5", 11n, 10n, 0n, 5n),
    emit_exp_one(p, "4 10 0 5", 4n, 10n, 0n, 5n),
    emit_exp_one(p, "5 10 0 5", 5n, 10n, 0n, 5n),
    emit_exp_one(p, "6 10 2 5", 6n, 10n, 2n, 5n),
    emit_exp_one(p, "7 10 2 5", 7n, 10n, 2n, 5n),
    emit_exp_one(p, "10 10 0 5", 10n, 10n, 0n, 5n),
  ])

def emit_expiries(ps: List<&1, M.Phase>) -> String:
  match ps:
    case []:
      ""
    case p <> rest:
      String.append(emit_exp_for(p), emit_expiries(rest))

def emit_ip4(s: String, a: U32, b: U32, c: U32, d: U32) -> String:
  join(["IP4 ", s, " ", bool_str(M.ip4_public_iana(a, b, c, d)), "\n"])

def emit_ip6(s: String, h0: U32, h1: U32, h2: U32, h3: U32, h4: U32, h5: U32, h6: U32, h7: U32) -> String:
  join(["IP6 ", s, " ", bool_str(M.ip6_public_iana(h0, h1, h2, h3, h4, h5, h6, h7)), "\n"])

def emit_ips() -> String:
  join([
    # IANA IPv4 special-purpose boundaries + public samples
    emit_ip4("0.0.0.0", 0, 0, 0, 0),
    emit_ip4("0.255.255.255", 0, 255, 255, 255),
    emit_ip4("1.1.1.1", 1, 1, 1, 1),
    emit_ip4("8.8.8.8", 8, 8, 8, 8),
    emit_ip4("9.255.255.255", 9, 255, 255, 255),
    emit_ip4("10.0.0.0", 10, 0, 0, 0),
    emit_ip4("10.255.255.255", 10, 255, 255, 255),
    emit_ip4("11.0.0.0", 11, 0, 0, 0),
    emit_ip4("93.184.216.34", 93, 184, 216, 34),
    emit_ip4("100.63.255.255", 100, 63, 255, 255),
    emit_ip4("100.64.0.0", 100, 64, 0, 0),
    emit_ip4("100.127.255.255", 100, 127, 255, 255),
    emit_ip4("100.128.0.0", 100, 128, 0, 0),
    emit_ip4("127.0.0.1", 127, 0, 0, 1),
    emit_ip4("127.255.255.255", 127, 255, 255, 255),
    emit_ip4("128.0.0.0", 128, 0, 0, 0),
    emit_ip4("169.254.0.0", 169, 254, 0, 0),
    emit_ip4("169.254.169.254", 169, 254, 169, 254),
    emit_ip4("169.255.0.0", 169, 255, 0, 0),
    emit_ip4("172.15.255.255", 172, 15, 255, 255),
    emit_ip4("172.16.0.0", 172, 16, 0, 0),
    emit_ip4("172.31.255.255", 172, 31, 255, 255),
    emit_ip4("172.32.0.0", 172, 32, 0, 0),
    emit_ip4("192.0.0.0", 192, 0, 0, 0),
    emit_ip4("192.0.0.255", 192, 0, 0, 255),
    emit_ip4("192.0.1.0", 192, 0, 1, 0),
    emit_ip4("192.0.2.0", 192, 0, 2, 0),
    emit_ip4("192.0.2.255", 192, 0, 2, 255),
    emit_ip4("192.0.3.0", 192, 0, 3, 0),
    emit_ip4("192.88.99.0", 192, 88, 99, 0),
    emit_ip4("192.168.0.1", 192, 168, 0, 1),
    emit_ip4("192.168.255.255", 192, 168, 255, 255),
    emit_ip4("192.169.0.0", 192, 169, 0, 0),
    emit_ip4("198.18.0.0", 198, 18, 0, 0),
    emit_ip4("198.19.255.255", 198, 19, 255, 255),
    emit_ip4("198.20.0.0", 198, 20, 0, 0),
    emit_ip4("198.51.100.1", 198, 51, 100, 1),
    emit_ip4("203.0.113.1", 203, 0, 113, 1),
    emit_ip4("223.255.255.255", 223, 255, 255, 255),
    emit_ip4("224.0.0.0", 224, 0, 0, 0),
    emit_ip4("240.0.0.0", 240, 0, 0, 0),
    emit_ip4("255.255.255.255", 255, 255, 255, 255),
    # IANA IPv6 special-purpose boundaries + IPv4-mapped + public samples
    emit_ip6("::", 0, 0, 0, 0, 0, 0, 0, 0),
    emit_ip6("::1", 0, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("::ffff:127.0.0.1", 0, 0, 0, 0, 0, 65535, 32512, 1),
    emit_ip6("::ffff:10.0.0.1", 0, 0, 0, 0, 0, 65535, 2560, 1),
    emit_ip6("::ffff:169.254.169.254", 0, 0, 0, 0, 0, 65535, 43518, 43518),
    emit_ip6("::ffff:93.184.216.34", 0, 0, 0, 0, 0, 65535, 23992, 55330),
    emit_ip6("64:ff9b::1", 100, 65435, 0, 0, 0, 0, 0, 1),
    emit_ip6("100::1", 256, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("2001:0::1", 8193, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("2001:2::1", 8193, 2, 0, 0, 0, 0, 0, 1),
    emit_ip6("2001:db8::1", 8193, 3512, 0, 0, 0, 0, 0, 1),
    emit_ip6("2001:4860:4860::8888", 8193, 18528, 18528, 0, 0, 0, 0, 34952),
    emit_ip6("2002::1", 8194, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("2606:4700:4700::1111", 9734, 18176, 18176, 0, 0, 0, 0, 4369),
    emit_ip6("3fff::1", 16383, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("3fff:0fff::1", 16383, 4095, 0, 0, 0, 0, 0, 1),
    emit_ip6("3fff:1000::1", 16383, 4096, 0, 0, 0, 0, 0, 1),
    emit_ip6("fc00::1", 64512, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("fe80::1", 65152, 0, 0, 0, 0, 0, 0, 1),
    emit_ip6("ff02::1", 65282, 0, 0, 0, 0, 0, 0, 1),
  ])

def emit_ownership() -> String:
  join([
    join(["ACCESS false 1 1 ", acc_str(M.can_access_resource(False{}, 1, 1)), "\n"]),
    join(["ACCESS false 1 2 ", acc_str(M.can_access_resource(False{}, 1, 2)), "\n"]),
    join(["ACCESS true 1 2 ", acc_str(M.can_access_resource(True{}, 1, 2)), "\n"]),
    join(["ACCESS true 1 1 ", acc_str(M.can_access_resource(True{}, 1, 1)), "\n"]),
    join(["EVENT false 1 false 1 ", bool_str(M.can_see_event(False{}, 1, False{}, 1)), "\n"]),
    join(["EVENT false 1 false 2 ", bool_str(M.can_see_event(False{}, 1, False{}, 2)), "\n"]),
    join(["EVENT false 1 true 0 ", bool_str(M.can_see_event(False{}, 1, True{}, 0)), "\n"]),
    join(["EVENT true 1 false 2 ", bool_str(M.can_see_event(True{}, 1, False{}, 2)), "\n"]),
    join(["EVENT true 1 true 0 ", bool_str(M.can_see_event(True{}, 1, True{}, 0)), "\n"]),
  ])

def check_fails_str(f: M.CheckFails) -> String:
  match f:
    case M.Fails0{}:
      "0"
    case M.Fails1{}:
      "1"
    case M.Fails2{}:
      "2"
    case M.Fails3{}:
      "3"

def check_limit_str(l: M.CheckLimit) -> String:
  match l:
    case M.Limit10{}:
      "10"
    case M.Limit30{}:
      "30"
    case M.Limit60{}:
      "60"

def check_result_str(r: M.CheckResult) -> String:
  match r:
    case M.ChkUnder{}:
      "under"
    case M.ChkOver{}:
      "over"
    case M.ChkFailed{}:
      "failed"
    case M.ChkTimedOut{}:
      "timed_out"
    case M.ChkNoAnswer{}:
      "no_answer"
    case M.ChkGone{}:
      "gone"
    case M.ChkSkipped{}:
      "skipped"

def check_end_str(e: M.CheckEnd) -> String:
  match e:
    case M.EndNone{}:
      "none"
    case M.EndQuota{}:
      "quota"
    case M.EndFailed{}:
      "failed"
    case M.EndGone{}:
      "gone"

def fmt_check_res(f: M.CheckFails, l: M.CheckLimit, r: M.CheckResult, o: M.CheckStepResult) -> String:
  match o:
    case M.CheckStepResult{n, m, e}:
      join(["CHECK ", check_fails_str(f), " ", check_limit_str(l), " ", check_result_str(r), " ", check_fails_str(n), " ", check_limit_str(m), " ", check_end_str(e), "\n"])

def fmt_check_pair(+f: M.CheckFails, +l: M.CheckLimit, +r: M.CheckResult) -> String:
  fmt_check_res(f, l, r, M.check_step(f, l, r))

def emit_check_for(+f: M.CheckFails, +l: M.CheckLimit, rs: List<&1, M.CheckResult>) -> String:
  match rs:
    case []:
      ""
    case r <> rest:
      String.append(fmt_check_pair(f, l, r), emit_check_for(f, l, rest))

def emit_check_limits(+f: M.CheckFails, ls: List<&1, M.CheckLimit>) -> String:
  match ls:
    case []:
      ""
    case l <> rest:
      String.append(emit_check_for(f, l, [M.ChkUnder{}, M.ChkOver{}, M.ChkFailed{}, M.ChkTimedOut{}, M.ChkNoAnswer{}, M.ChkGone{}, M.ChkSkipped{}]), emit_check_limits(f, rest))

def emit_checks(fs: List<&1, M.CheckFails>) -> String:
  match fs:
    case []:
      ""
    case f <> rest:
      String.append(emit_check_limits(f, [M.Limit10{}, M.Limit30{}, M.Limit60{}]), emit_checks(rest))

def main() -> IO(Unit):
  out = join([
    emit_steps(all_phases()),
    emit_execs(all_exec_states()),
    emit_reconciles(all_phases()),
    emit_expiries(all_phases()),
    emit_ips(),
    emit_ownership(),
    emit_checks([M.Fails0{}, M.Fails1{}, M.Fails2{}, M.Fails3{}]),
  ])
  IO.write(out)
