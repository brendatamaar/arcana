import Base

# ==============================================================================
# INV-1: Sandbox lifecycle state machine (internal/orchestrator/core.go)
# ==============================================================================

type Phase is Data:
  Creating{}
  Running{}
  Destroying{}
  Destroyed{}
  Failed{}
  Expired{}

type LifecycleEvent is Data:
  EvCreated{}
  EvCreateFailed{}
  EvDestroyRequested{}
  EvDestroyedInstance{}
  EvExpiredInstance{}
  EvLostInstance{}

type StepResult is Data:
  StepResult{next: Phase, persisted: Bool, from: Phase, to: Phase}

def phase_eq(a: Phase, b: Phase) -> Bool:
  match a b:
    case Creating{} Creating{}:
      True{}
    case Running{} Running{}:
      True{}
    case Destroying{} Destroying{}:
      True{}
    case Destroyed{} Destroyed{}:
      True{}
    case Failed{} Failed{}:
      True{}
    case Expired{} Expired{}:
      True{}
    case _ _:
      False{}

def is_running(s: Phase) -> Bool:
  match s:
    case Running{}:
      True{}
    case _:
      False{}

def is_terminal(s: Phase) -> Bool:
  match s:
    case Destroyed{}:
      True{}
    case Failed{}:
      True{}
    case Expired{}:
      True{}
    case _:
      False{}

# Allowed PRD FR-LC-3 transitions.
def is_allowed_edge(from: Phase, to: Phase) -> Bool:
  match from to:
    case Creating{} Running{}:
      True{}
    case Creating{} Failed{}:
      True{}
    case Running{} Destroying{}:
      True{}
    case Running{} Failed{}:
      True{}
    case Destroying{} Destroyed{}:
      True{}
    case Destroying{} Expired{}:
      True{}
    case Destroying{} Failed{}:
      True{}
    case _ _:
      False{}

def step(+s: Phase, e: LifecycleEvent) -> StepResult:
  match s e:
    case Creating{} EvCreated{}:
      StepResult{Running{}, True{}, Creating{}, Running{}}
    case Creating{} EvCreateFailed{}:
      StepResult{Failed{}, True{}, Creating{}, Failed{}}
    case Creating{} EvLostInstance{}:
      StepResult{Failed{}, True{}, Creating{}, Failed{}}
    case Running{} EvDestroyRequested{}:
      StepResult{Destroying{}, True{}, Running{}, Destroying{}}
    case Running{} EvLostInstance{}:
      StepResult{Failed{}, True{}, Running{}, Failed{}}
    case Destroying{} EvDestroyedInstance{}:
      StepResult{Destroyed{}, True{}, Destroying{}, Destroyed{}}
    case Destroying{} EvExpiredInstance{}:
      StepResult{Expired{}, True{}, Destroying{}, Expired{}}
    case Destroying{} EvLostInstance{}:
      StepResult{Failed{}, True{}, Destroying{}, Failed{}}
    case _ _:
      StepResult{s, False{}, s, s}

def step_next(r: StepResult) -> Phase:
  match r:
    case StepResult{n, _, _, _}:
      n

def step_persisted(r: StepResult) -> Bool:
  match r:
    case StepResult{_, p, _, _}:
      p

# ==============================================================================
# INV-5: Exec supervision & helper status acceptance
# (internal/orchestrator/exec_core.go, internal/orchestrator/exec.go:parseStatus)
# ==============================================================================

type ExecFailReason is Data:
  FailUncertain{}
  FailDeadline{}

type ExecState is Data:
  ExecRunning{}
  ExecCancelling{}
  ExecAwaitCancel{}
  ExecAwaitCommand{}
  ExecCompleted{}
  ExecNotStarted{}
  ExecFailed{reason: ExecFailReason}

type ExecInput is Data:
  InCommandCompleted{}
  InCancellationCompleted{}
  InClientCancelled{}
  InHelperFailed{}
  InNeverStarted{}
  InHardDeadline{}

type ExecCmd is Data:
  CmdNone{}
  CmdCancelAndSchedule{}
  CmdDestroy{reason: ExecFailReason}
  CmdPersist{}
  CmdClose{}

type ExecStepResult is Data:
  ExecStepResult{next: ExecState, cmd: ExecCmd}

def exec_is_terminal(s: ExecState) -> Bool:
  match s:
    case ExecCompleted{}:
      True{}
    case ExecNotStarted{}:
      True{}
    case ExecFailed{_}:
      True{}
    case _:
      False{}

def is_exec_completed(s: ExecState) -> Bool:
  match s:
    case ExecCompleted{}:
      True{}
    case _:
      False{}

def is_cmd_persist(c: ExecCmd) -> Bool:
  match c:
    case CmdPersist{}:
      True{}
    case _:
      False{}

def exec_step(+s: ExecState, i: ExecInput) -> ExecStepResult:
  match s i:
    case ExecCompleted{} _:
      ExecStepResult{ExecCompleted{}, CmdNone{}}
    case ExecNotStarted{} _:
      ExecStepResult{ExecNotStarted{}, CmdNone{}}
    case ExecFailed{r} _:
      ExecStepResult{ExecFailed{r}, CmdNone{}}
    case _ InHelperFailed{}:
      ExecStepResult{ExecFailed{FailUncertain{}}, CmdDestroy{FailUncertain{}}}
    case _ InNeverStarted{}:
      ExecStepResult{ExecNotStarted{}, CmdClose{}}
    case _ InHardDeadline{}:
      ExecStepResult{ExecFailed{FailDeadline{}}, CmdDestroy{FailDeadline{}}}
    case ExecRunning{} InCommandCompleted{}:
      ExecStepResult{ExecCompleted{}, CmdPersist{}}
    case ExecRunning{} InClientCancelled{}:
      ExecStepResult{ExecCancelling{}, CmdCancelAndSchedule{}}
    case ExecCancelling{} InCommandCompleted{}:
      ExecStepResult{ExecAwaitCancel{}, CmdNone{}}
    case ExecCancelling{} InCancellationCompleted{}:
      ExecStepResult{ExecAwaitCommand{}, CmdNone{}}
    case ExecAwaitCancel{} InCancellationCompleted{}:
      ExecStepResult{ExecCompleted{}, CmdPersist{}}
    case ExecAwaitCommand{} InCommandCompleted{}:
      ExecStepResult{ExecCompleted{}, CmdPersist{}}
    case _ _:
      ExecStepResult{s, CmdNone{}}

def exec_step_next(r: ExecStepResult) -> ExecState:
  match r:
    case ExecStepResult{n, _}:
      n

def exec_step_cmd(r: ExecStepResult) -> ExecCmd:
  match r:
    case ExecStepResult{_, c}:
      c

# Pure acceptance predicate for helper status (exec.go:parseStatus, PRD FR-EX-4/INV-5).
def parse_status_accept(
  size_ok: Bool,
  json_valid: Bool,
  id_match: Bool,
  cleanup_complete: Bool,
  exit_code_ok: Bool,
  transport_match: Bool,
  timed_out: Bool,
  cancelled: Bool,
  signal_len_ok: Bool
) -> Bool:
  both_tc = timed_out && cancelled
  size_ok && json_valid && id_match && cleanup_complete && exit_code_ok && transport_match && Bool.not(both_tc) && signal_len_ok

# ==============================================================================
# INV-3: Expiry precedence (internal/orchestrator/maintenance_core.go)
# ==============================================================================

type Expiry is Data:
  ExpNone{}
  ExpTTL{}
  ExpIdle{}

def pick_expiry(c: Bool, a: Expiry, b: Expiry) -> Expiry:
  match c:
    case True{}:
      a
    case False{}:
      b

def expiry_idle_check(now: Nat, activity: Nat, idle_sec: Nat) -> Expiry:
  match idle_sec:
    case 0n:
      ExpNone{}
    case 1n+p:
      pick_expiry(Nat.is_ge(now, Nat.add(activity, 1n+p)), ExpIdle{}, ExpNone{})

def expiry_running(+now: Nat, expires: Nat, activity: Nat, idle_sec: Nat) -> Expiry:
  pick_expiry(Nat.is_ge(now, expires), ExpTTL{}, expiry_idle_check(now, activity, idle_sec))

def expiry_reason(phase: Phase, now: Nat, expires: Nat, activity: Nat, idle_sec: Nat) -> Expiry:
  match phase:
    case Running{}:
      expiry_running(now, expires, activity, idle_sec)
    case _:
      ExpNone{}

# ==============================================================================
# INV-1 & INV-4: Startup reconciliation decision (maintenance_core.go)
# ==============================================================================

type ReconcileAct is Data:
  KeepInstance{}
  RemoveOrphan{}
  MarkLost{}
  ResumeDestroy{}
  RemoveInterrupted{}

def is_keep(a: ReconcileAct) -> Bool:
  match a:
    case KeepInstance{}:
      True{}
    case _:
      False{}

def reconcile_decision(phase: Phase, present: Bool, interrupted: Bool) -> ReconcileAct:
  match phase present interrupted:
    case Destroyed{} _ _:
      RemoveOrphan{}
    case Failed{} _ _:
      RemoveOrphan{}
    case Expired{} _ _:
      RemoveOrphan{}
    case Destroying{} _ _:
      ResumeDestroy{}
    case Creating{} _ _:
      MarkLost{}
    case Running{} False{} _:
      MarkLost{}
    case Running{} True{} True{}:
      RemoveInterrupted{}
    case Running{} True{} False{}:
      KeepInstance{}

# ==============================================================================
# INV-7: Egress policy (IANA IPv4/IPv6 special-purpose registries, read 2026-12-15)
# and Proxy.target allow decision (internal/netpolicy/policy.go, proxy.go)
# ==============================================================================

def ip4_in_range(+a: U32, +b: U32, +c: U32, +d: U32) -> Bool:
  (a <= 255 : U32) && (b <= 255 : U32) && (c <= 255 : U32) && (d <= 255 : U32)

# All 14 blocked IPv4 ranges derived from IANA IPv4 Special-Purpose Registry (2026-12-15)
# plus unicast-only egress policy (192.0.0.0/24, 192.88.99.0/24, 224.0.0.0/4).
def ip4_blocked(+a: U32, +b: U32, +c: U32, +d: U32) -> Bool:
  is_zero     = U32.is_eq(a, 0)
  is_10       = U32.is_eq(a, 10)
  is_cgnat    = U32.is_eq(a, 100) && (b >= 64 : U32) && (b <= 127 : U32)
  is_loopback = U32.is_eq(a, 127)
  is_linkloc  = U32.is_eq(a, 169) && U32.is_eq(b, 254)
  is_172_16   = U32.is_eq(a, 172) && (b >= 16 : U32) && (b <= 31 : U32)
  is_ietf     = U32.is_eq(a, 192) && U32.is_eq(b, 0) && U32.is_eq(c, 0)
  is_doc1     = U32.is_eq(a, 192) && U32.is_eq(b, 0) && U32.is_eq(c, 2)
  is_6to4_any = U32.is_eq(a, 192) && U32.is_eq(b, 88) && U32.is_eq(c, 99)
  is_192_168  = U32.is_eq(a, 192) && U32.is_eq(b, 168)
  is_bench    = U32.is_eq(a, 198) && (b >= 18 : U32) && (b <= 19 : U32)
  is_doc2     = U32.is_eq(a, 198) && U32.is_eq(b, 51) && U32.is_eq(c, 100)
  is_doc3     = U32.is_eq(a, 203) && U32.is_eq(b, 0) && U32.is_eq(c, 113)
  is_high     = (a >= 224 : U32)
  is_zero || is_10 || is_cgnat || is_loopback || is_linkloc || is_172_16 || is_ietf || is_doc1 || is_6to4_any || is_192_168 || is_bench || is_doc2 || is_doc3 || is_high

def ip4_public_iana(+a: U32, +b: U32, +c: U32, +d: U32) -> Bool:
  ip4_in_range(a, b, c, d) && Bool.not(ip4_blocked(a, b, c, d))

def ip6_is_v4_mapped(+h0: U32, +h1: U32, +h2: U32, +h3: U32, +h4: U32, +h5: U32) -> Bool:
  U32.is_eq(h0, 0) && U32.is_eq(h1, 0) && U32.is_eq(h2, 0) && U32.is_eq(h3, 0) && U32.is_eq(h4, 0) && U32.is_eq(h5, 65535)

# Global Unicast 2000::/3 (0x2000..0x3fff); excludes ::/96, 64:ff9b::/96, 100::/64, 5f00::/16, fc00::/7, fe80::/10, ff00::/8.
def ip6_in_global_unicast(+h0: U32) -> Bool:
  (h0 >= 8192 : U32) && (h0 <= 16383 : U32)

# Blocked ranges inside 2000::/3 per IANA IPv6 Special-Purpose Registry (2026-12-15):
# 2001::/23, 2001:db8::/32, 2002::/16, and 3fff::/20 (RFC 9637 Documentation, missing in Go policy.go).
def ip6_blocked_in_2000_3(+h0: U32, +h1: U32) -> Bool:
  is_2001_23  = U32.is_eq(h0, 8193) && (h1 <= 511 : U32)
  is_2001_db8 = U32.is_eq(h0, 8193) && U32.is_eq(h1, 3512)
  is_2002_16  = U32.is_eq(h0, 8194)
  is_3fff_20  = U32.is_eq(h0, 16383) && (h1 <= 4095 : U32)
  is_2001_23 || is_2001_db8 || is_2002_16 || is_3fff_20

def ip6_public_non_mapped(+h0: U32, +h1: U32) -> Bool:
  ip6_in_global_unicast(h0) && Bool.not(ip6_blocked_in_2000_3(h0, h1))

def ip6_public_dispatch(is_mapped: Bool, +h0: U32, +h1: U32, +h6: U32, +h7: U32) -> Bool:
  match is_mapped:
    case True{}:
      a = U32.shrn(h6, 8n)
      b = (h6 .&. 255 : U32)
      c = U32.shrn(h7, 8n)
      d = (h7 .&. 255 : U32)
      ip4_public_iana(a, b, c, d)
    case False{}:
      ip6_public_non_mapped(h0, h1)

def ip6_public_iana(+h0: U32, +h1: U32, +h2: U32, +h3: U32, +h4: U32, +h5: U32, +h6: U32, +h7: U32) -> Bool:
  ip6_public_dispatch(ip6_is_v4_mapped(h0, h1, h2, h3, h4, h5), h0, h1, h6, h7)

# Hostname canonicalization & validation (internal/netpolicy/policy.go:Host, INV-7).
type HostChar is Data:
  HLower{code: U32}
  HUpper{code: U32}
  HDigit{code: U32}
  HHyphen{}
  HDot{}
  HOther{code: U32}

def hchar_lower(c: HostChar) -> HostChar:
  match c:
    case HUpper{x}:
      HLower{x}
    case other:
      other

def hchar_is_canonical(c: HostChar) -> Bool:
  match c:
    case HUpper{_}:
      False{}
    case _:
      True{}

def host_lower(cs: List<&2, HostChar>) -> List<&2, HostChar>:
  match cs:
    case Nil{}:
      Nil{}
    case Con{h, t}:
      hchar_lower(h) <> host_lower(t)

def host_all_canonical(cs: List<&2, HostChar>) -> Bool:
  match cs:
    case Nil{}:
      True{}
    case Con{h, t}:
      hchar_is_canonical(h) && host_all_canonical(t)

def host_accept(
  len_ok: Bool,
  is_ip_literal: Bool,
  all_labels_nonempty_and_bounded: Bool,
  no_edge_hyphen: Bool,
  all_chars_ldh: Bool
) -> Bool:
  len_ok && Bool.not(is_ip_literal) && all_labels_nonempty_and_bounded && no_edge_hyphen && all_chars_ldh

# Proxy.target allow decision (internal/netpolicy/proxy.go:137-161, INV-7).
def port_allowed(+port: U32) -> Bool:
  U32.is_eq(port, 80) || U32.is_eq(port, 443)

def proxy_target_allow(
  host_valid: Bool,
  host_in_allowlist: Bool,
  port: U32,
  resolved_nonempty: Bool,
  all_resolved_public: Bool
) -> Bool:
  host_valid && host_in_allowlist && port_allowed(port) && resolved_nonempty && all_resolved_public

# ==============================================================================
# FR-FS-3: Path validation (internal/pathutil/path.go)
# ==============================================================================

type PathSeg is Data:
  SegEmpty{}
  SegDot{}
  SegDotDot{}
  SegName{name: String}

def seg_clean_list(xs: List<&2, PathSeg>) -> List<&2, PathSeg>:
  match xs:
    case Nil{}:
      Nil{}
    case Con{SegEmpty{}, t}:
      seg_clean_list(t)
    case Con{SegDot{}, t}:
      seg_clean_list(t)
    case Con{h, t}:
      h <> seg_clean_list(t)

def seg_eq(a: PathSeg, b: PathSeg) -> Bool:
  match a b:
    case SegEmpty{} SegEmpty{}:
      True{}
    case SegDot{} SegDot{}:
      True{}
    case SegDotDot{} SegDotDot{}:
      True{}
    case SegName{x} SegName{y}:
      String.eq(x, y)
    case _ _:
      False{}

def segs_under(root_segs: List<&2, PathSeg>, path_segs: List<&2, PathSeg>) -> Bool:
  match root_segs path_segs:
    case Nil{} _:
      True{}
    case Con{_, _} Nil{}:
      False{}
    case Con{rh, rt} Con{ph, pt}:
      seg_eq(rh, ph) && segs_under(rt, pt)

def path_accept(
  is_abs: Bool,
  len_ok: Bool,
  has_nul: Bool,
  has_dotdot: Bool,
  roots_ok: Bool,
  under_any_root: Bool
) -> Bool:
  is_abs && len_ok && Bool.not(has_nul) && Bool.not(has_dotdot) && roots_ok && under_any_root

# ==============================================================================
# INV-6: Key ownership & tenant visibility
# (internal/orchestrator/lifecycle.go, snapshot.go, live.go, internal/events/bus.go)
# ==============================================================================

type AccessDecision is Data:
  AccessAllow{}
  AccessNotFound{}

def access_if(eq: Bool) -> AccessDecision:
  match eq:
    case True{}:
      AccessAllow{}
    case False{}:
      AccessNotFound{}

def can_access_resource(is_admin: Bool, principal_id: U32, owner_id: U32) -> AccessDecision:
  match is_admin:
    case True{}:
      AccessAllow{}
    case False{}:
      access_if(U32.is_eq(principal_id, owner_id))

def can_see_event(is_admin: Bool, principal_id: U32, is_pool_event: Bool, owner_id: U32) -> Bool:
  match is_admin:
    case True{}:
      True{}
    case False{}:
      Bool.not(is_pool_event) && U32.is_eq(principal_id, owner_id)

# ==============================================================================
# INV-5 exception: disk checks without a result
# (internal/orchestrator/maintenance_core.go:checkStep)
# ==============================================================================

# Failures in a row. Fails3 stands for three or more: from there each failure ends the sandbox,
# unless it is a timeout below the last time limit.
type CheckFails is Data:
  Fails0{}
  Fails1{}
  Fails2{}
  Fails3{}

# The time limit of the next check: 10, 30 or 60 seconds. It only goes up.
type CheckLimit is Data:
  Limit10{}
  Limit30{}
  Limit60{}

type CheckResult is Data:
  ChkUnder{}
  ChkOver{}
  ChkFailed{}
  ChkTimedOut{}
  ChkNoAnswer{}
  ChkGone{}
  ChkSkipped{}

# EndFailed is disk_check_failed. EndGone keeps the reason of the check whose instance is gone.
type CheckEnd is Data:
  EndNone{}
  EndQuota{}
  EndFailed{}
  EndGone{}

type CheckStepResult is Data:
  CheckStepResult{fails: CheckFails, limit: CheckLimit, end: CheckEnd}

def fails_up(f: CheckFails) -> CheckFails:
  match f:
    case Fails0{}:
      Fails1{}
    case Fails1{}:
      Fails2{}
    case _:
      Fails3{}

def check_step(+f: CheckFails, +l: CheckLimit, r: CheckResult) -> CheckStepResult:
  match f l r:
    case _ _ ChkUnder{}:
      CheckStepResult{Fails0{}, l, EndNone{}}
    case _ _ ChkOver{}:
      CheckStepResult{f, l, EndQuota{}}
    case _ _ ChkNoAnswer{}:
      CheckStepResult{f, l, EndNone{}}
    case _ _ ChkSkipped{}:
      CheckStepResult{f, l, EndNone{}}
    case _ _ ChkGone{}:
      CheckStepResult{f, l, EndGone{}}
    case Fails0{} _ ChkFailed{}:
      CheckStepResult{Fails1{}, l, EndNone{}}
    case Fails1{} _ ChkFailed{}:
      CheckStepResult{Fails2{}, l, EndNone{}}
    case _ _ ChkFailed{}:
      CheckStepResult{Fails3{}, l, EndFailed{}}
    case _ Limit10{} ChkTimedOut{}:
      CheckStepResult{fails_up(f), Limit30{}, EndNone{}}
    case _ Limit30{} ChkTimedOut{}:
      CheckStepResult{fails_up(f), Limit60{}, EndNone{}}
    case _ _ ChkTimedOut{}:
      CheckStepResult{fails_up(f), Limit60{}, EndFailed{}}

def check_fails(r: CheckStepResult) -> CheckFails:
  match r:
    case CheckStepResult{f, _, _}:
      f

def check_limit(r: CheckStepResult) -> CheckLimit:
  match r:
    case CheckStepResult{_, l, _}:
      l

def check_end(r: CheckStepResult) -> CheckEnd:
  match r:
    case CheckStepResult{_, _, e}:
      e

# The next check, after the state that r left.
def check_then(r: CheckStepResult, x: CheckResult) -> CheckStepResult:
  match r:
    case CheckStepResult{f, l, _}:
      check_step(f, l, x)

def ends(r: CheckStepResult) -> Bool:
  match r:
    case CheckStepResult{_, _, EndNone{}}:
      False{}
    case _:
      True{}

def is_under(r: CheckResult) -> Bool:
  match r:
    case ChkUnder{}:
      True{}
    case _:
      False{}

def fewer_fails(a: CheckFails, b: CheckFails) -> Bool:
  match a b:
    case Fails0{} Fails0{}:
      False{}
    case Fails0{} _:
      True{}
    case Fails1{} Fails2{}:
      True{}
    case Fails1{} Fails3{}:
      True{}
    case Fails2{} Fails3{}:
      True{}
    case _ _:
      False{}

def lower_limit(a: CheckLimit, b: CheckLimit) -> Bool:
  match a b:
    case Limit10{} Limit30{}:
      True{}
    case Limit10{} Limit60{}:
      True{}
    case Limit30{} Limit60{}:
      True{}
    case _ _:
      False{}

# A check without a result while the runtime answers and the sandbox runs.
type FailKind is Data:
  KindFailed{}
  KindTimedOut{}

def fail_result(k: FailKind) -> CheckResult:
  match k:
    case KindFailed{}:
      ChkFailed{}
    case KindTimedOut{}:
      ChkTimedOut{}

# Whether r or the checks after it end the sandbox.
def ends_then1(+r: CheckStepResult, +e: FailKind) -> Bool:
  ends(r) || ends(check_then(r, fail_result(e)))

def ends_then2(+r: CheckStepResult, +d: FailKind, +e: FailKind) -> Bool:
  ends(r) || ends_then1(check_then(r, fail_result(d)), e)

def ends_then3(+r: CheckStepResult, +c: FailKind, +d: FailKind, +e: FailKind) -> Bool:
  ends(r) || ends_then2(check_then(r, fail_result(c)), d, e)

def ends_then4(+r: CheckStepResult, +b: FailKind, +c: FailKind, +d: FailKind, +e: FailKind) -> Bool:
  ends(r) || ends_then3(check_then(r, fail_result(b)), c, d, e)

# Whether five such checks in a row, from any state, end the sandbox.
def ends_within_five(+f: CheckFails, +l: CheckLimit, +a: FailKind, +b: FailKind, +c: FailKind, +d: FailKind, +e: FailKind) -> Bool:
  ends_then4(check_step(f, l, fail_result(a)), b, c, d, e)
