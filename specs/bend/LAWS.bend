import Base
import ./model.bend as M

# ==============================================================================
# Group 1 (INV-1): Sandbox lifecycle Step
# ==============================================================================

# Terminal phases absorb every event (nothing persisted, state unchanged).
law step_terminal_absorbs:
  for +s: M.Phase
  for e: M.LifecycleEvent
  for h: {M.is_terminal(s) == True{} : Bool}
  {M.step_persisted(M.step(s, e)) == False{} : Bool}

# Terminal phases never transition to a non-terminal phase.
law step_no_resurrection:
  for +s: M.Phase
  for e: M.LifecycleEvent
  for h: {M.is_terminal(s) == True{} : Bool}
  {M.is_terminal(M.step_next(M.step(s, e))) == True{} : Bool}

# Every persisted transition from Step is one of the allowed PRD FR-LC-3 edges.
law step_only_allowed_edges:
  for +s: M.Phase
  for +e: M.LifecycleEvent
  for h: {M.step_persisted(M.step(s, e)) == True{} : Bool}
  {M.is_allowed_edge(s, M.step_next(M.step(s, e))) == True{} : Bool}

# ==============================================================================
# Group 2 (INV-5): Exec supervision (execStep) & helper status (parseStatus)
# ==============================================================================

# Terminal exec states ignore all inputs.
law exec_terminal_absorbs:
  for +s: M.ExecState
  for i: M.ExecInput
  for h: {M.exec_is_terminal(s) == True{} : Bool}
  {M.exec_step_cmd(M.exec_step(s, i)) == M.CmdNone{} : M.ExecCmd}

# Helper failure in any non-terminal state destroys the sandbox with exec_uncertain.
law exec_helper_failed_destroys:
  for +s: M.ExecState
  for h: {M.exec_is_terminal(s) == False{} : Bool}
  {M.exec_step_cmd(M.exec_step(s, M.InHelperFailed{})) == M.CmdDestroy{M.FailUncertain{}} : M.ExecCmd}

# Hard deadline in any non-terminal state destroys the sandbox with exec_deadline.
law exec_hard_deadline_destroys:
  for +s: M.ExecState
  for h: {M.exec_is_terminal(s) == False{} : Bool}
  {M.exec_step_cmd(M.exec_step(s, M.InHardDeadline{})) == M.CmdDestroy{M.FailDeadline{}} : M.ExecCmd}

# A command that provably never started closes its record. With exec_persist_iff_completed, it is never
# a completion.
law exec_never_started_closes:
  for +s: M.ExecState
  for h: {M.exec_is_terminal(s) == False{} : Bool}
  {M.exec_step(s, M.InNeverStarted{}) == M.ExecStepResult{M.ExecNotStarted{}, M.CmdClose{}} : M.ExecStepResult}

# CmdPersist is emitted if and only if a non-terminal state transitions to ExecCompleted.
law exec_persist_iff_completed:
  for +s: M.ExecState
  for +i: M.ExecInput
  {M.is_cmd_persist(M.exec_step_cmd(M.exec_step(s, i))) == (Bool.not(M.exec_is_terminal(s)) && M.is_exec_completed(M.exec_step_next(M.exec_step(s, i)))) : Bool}

# parseStatus (composition only — Go property/fuzz tests verify raw JSON/status parsing): missing cleanup proof is never accepted.
law parse_status_requires_cleanup:
  for sz: Bool
  for jv: Bool
  for idm: Bool
  for ec: Bool
  for tm: Bool
  for to: Bool
  for ca: Bool
  for sl: Bool
  {M.parse_status_accept(sz, jv, idm, False{}, ec, tm, to, ca, sl) == False{} : Bool}

# parseStatus: mismatched transport exit code is never accepted.
law parse_status_requires_transport:
  for sz: Bool
  for jv: Bool
  for idm: Bool
  for cc: Bool
  for ec: Bool
  for to: Bool
  for ca: Bool
  for sl: Bool
  {M.parse_status_accept(sz, jv, idm, cc, ec, False{}, to, ca, sl) == False{} : Bool}

# parseStatus: mismatched exec ID is never accepted.
law parse_status_requires_id:
  for sz: Bool
  for jv: Bool
  for cc: Bool
  for ec: Bool
  for tm: Bool
  for to: Bool
  for ca: Bool
  for sl: Bool
  {M.parse_status_accept(sz, jv, False{}, cc, ec, tm, to, ca, sl) == False{} : Bool}

# parseStatus: simultaneous timed_out and cancelled is never accepted.
law parse_status_rejects_timeout_and_cancel:
  for sz: Bool
  for jv: Bool
  for idm: Bool
  for cc: Bool
  for ec: Bool
  for tm: Bool
  for sl: Bool
  {M.parse_status_accept(sz, jv, idm, cc, ec, tm, True{}, True{}, sl) == False{} : Bool}

# ==============================================================================
# Group 3 (INV-3): Expiry precedence (expiryReason)
# ==============================================================================

# Any non-running phase returns ExpNone.
law expiry_non_running_none:
  for p: M.Phase
  for now: Nat
  for exp: Nat
  for act: Nat
  for idle: Nat
  for h: {M.is_running(p) == False{} : Bool}
  {M.expiry_reason(p, now, exp, act, idle) == M.ExpNone{} : M.Expiry}

# When Running and now >= expires, TTL takes precedence over idle.
law expiry_ttl_precedence:
  for +now: Nat
  for +exp: Nat
  for act: Nat
  for idle: Nat
  for h: {Nat.is_ge(now, exp) == True{} : Bool}
  {M.expiry_reason(M.Running{}, now, exp, act, idle) == M.ExpTTL{} : M.Expiry}

# When Running, now < expires, idle_sec > 0, and now >= act + idle_sec, returns ExpIdle.
law expiry_idle_exact:
  for +now: Nat
  for +exp: Nat
  for +act: Nat
  for +k: Nat
  for h1: {Nat.is_ge(now, exp) == False{} : Bool}
  for h2: {Nat.is_ge(now, Nat.add(act, 1n+k)) == True{} : Bool}
  {M.expiry_reason(M.Running{}, now, exp, act, 1n+k) == M.ExpIdle{} : M.Expiry}

# When Running, now < expires, and idle_sec == 0, returns ExpNone.
law expiry_none_when_idle_zero:
  for +now: Nat
  for +exp: Nat
  for act: Nat
  for h1: {Nat.is_ge(now, exp) == False{} : Bool}
  {M.expiry_reason(M.Running{}, now, exp, act, 0n) == M.ExpNone{} : M.Expiry}

# When Running, now < expires, idle_sec > 0, and now < act + idle_sec, returns ExpNone.
law expiry_none_when_before_idle:
  for +now: Nat
  for +exp: Nat
  for +act: Nat
  for +k: Nat
  for h1: {Nat.is_ge(now, exp) == False{} : Bool}
  for h2: {Nat.is_ge(now, Nat.add(act, 1n+k)) == False{} : Bool}
  {M.expiry_reason(M.Running{}, now, exp, act, 1n+k) == M.ExpNone{} : M.Expiry}

# ==============================================================================
# Group 4 (INV-1 & INV-4): Startup reconciliation (reconcileDecision)
# ==============================================================================

law reconcile_terminal_removes_orphan:
  for +s: M.Phase
  for present: Bool
  for interrupted: Bool
  for h: {M.is_terminal(s) == True{} : Bool}
  {M.reconcile_decision(s, present, interrupted) == M.RemoveOrphan{} : M.ReconcileAct}

law reconcile_destroying_resumes:
  for present: Bool
  for interrupted: Bool
  {M.reconcile_decision(M.Destroying{}, present, interrupted) == M.ResumeDestroy{} : M.ReconcileAct}

law reconcile_creating_lost:
  for present: Bool
  for interrupted: Bool
  {M.reconcile_decision(M.Creating{}, present, interrupted) == M.MarkLost{} : M.ReconcileAct}

law reconcile_missing_running_lost:
  for interrupted: Bool
  {M.reconcile_decision(M.Running{}, False{}, interrupted) == M.MarkLost{} : M.ReconcileAct}

law reconcile_interrupted_fails_closed:
  {M.reconcile_decision(M.Running{}, True{}, True{}) == M.RemoveInterrupted{} : M.ReconcileAct}

# KeepInstance is returned if and only if phase == Running, present == True, interrupted == False.
law reconcile_keep_iff_healthy:
  for +p: M.Phase
  for +present: Bool
  for +interrupted: Bool
  {M.is_keep(M.reconcile_decision(p, present, interrupted)) == (M.is_running(p) && present && Bool.not(interrupted)) : Bool}

# ==============================================================================
# Group 5 (INV-7): Egress policy (Public, Host, Proxy.target)
# ==============================================================================

# Every IPv4 address in any blocked IANA/policy range is rejected by ip4_public_iana.
law ip4_blocked_always_denied:
  for +a: U32
  for +b: U32
  for +c: U32
  for +d: U32
  for h: {M.ip4_blocked(a, b, c, d) == True{} : Bool}
  {M.ip4_public_iana(a, b, c, d) == False{} : Bool}

# Every non-mapped IPv6 address outside 2000::/3 is rejected (covers ::/96, 64:ff9b::/96, 100::/64, 5f00::/16, fc00::/7, fe80::/10, ff00::/8).
law ip6_outside_global_unicast_denied:
  for +h0: U32
  for +h1: U32
  for +h2: U32
  for +h3: U32
  for +h4: U32
  for +h5: U32
  for +h6: U32
  for +h7: U32
  for hm: {M.ip6_is_v4_mapped(h0, h1, h2, h3, h4, h5) == False{} : Bool}
  for hg: {M.ip6_in_global_unicast(h0) == False{} : Bool}
  {M.ip6_public_iana(h0, h1, h2, h3, h4, h5, h6, h7) == False{} : Bool}

# Every non-mapped IPv6 address in a blocked 2000::/3 range (2001::/23, 2001:db8::/32, 2002::/16, 3fff::/20) is rejected.
law ip6_blocked_in_2000_3_denied:
  for +h0: U32
  for +h1: U32
  for +h2: U32
  for +h3: U32
  for +h4: U32
  for +h5: U32
  for +h6: U32
  for +h7: U32
  for hm: {M.ip6_is_v4_mapped(h0, h1, h2, h3, h4, h5) == False{} : Bool}
  for hb: {M.ip6_blocked_in_2000_3(h0, h1) == True{} : Bool}
  {M.ip6_public_iana(h0, h1, h2, h3, h4, h5, h6, h7) == False{} : Bool}

# Every IPv4-mapped IPv6 address (::ffff:a.b.c.d) gets the exact same verdict as its IPv4 form.
law ip6_mapped_matches_ip4:
  for +h6: U32
  for +h7: U32
  {M.ip6_public_iana(0, 0, 0, 0, 0, 65535, h6, h7) == M.ip4_public_iana(U32.shrn(h6, 8n), (h6 .&. 255 : U32), U32.shrn(h7, 8n), (h7 .&. 255 : U32)) : Bool}

# Host canonicalization produces canonical (lowercase) output for every character list.
law host_lower_canonical:
  for cs: List<&2, M.HostChar>
  {M.host_all_canonical(M.host_lower(cs)) == True{} : Bool}

# Host canonicalization is idempotent for every character list.
law host_lower_idempotent:
  for cs: List<&2, M.HostChar>
  {M.host_lower(M.host_lower(cs)) == M.host_lower(cs) : List<&2, M.HostChar>}

# Host validation (composition only — Go property/fuzz tests verify raw netpolicy.Host): always rejects IP literals.
law host_rejects_ip_literal:
  for lok: Bool
  for alb: Bool
  for neh: Bool
  for ldh: Bool
  {M.host_accept(lok, True{}, alb, neh, ldh) == False{} : Bool}

# Proxy.target (composition only — Go property/fuzz tests verify real Proxy.target): any port other than 80 and 443 is denied (general over all U32 ports).
law proxy_target_denies_non_80_443:
  for hv: Bool
  for ha: Bool
  for +port: U32
  for ne: Bool
  for pub: Bool
  for h80: {U32.is_eq(port, 80) == False{} : Bool}
  for h443: {U32.is_eq(port, 443) == False{} : Bool}
  {M.proxy_target_allow(hv, ha, port, ne, pub) == False{} : Bool}

law proxy_target_requires_allowlist:
  for hv: Bool
  for port: U32
  for ne: Bool
  for pub: Bool
  {M.proxy_target_allow(hv, False{}, port, ne, pub) == False{} : Bool}

law proxy_target_requires_nonempty_dns:
  for hv: Bool
  for ha: Bool
  for port: U32
  for pub: Bool
  {M.proxy_target_allow(hv, ha, port, False{}, pub) == False{} : Bool}

law proxy_target_requires_all_public:
  for hv: Bool
  for ha: Bool
  for port: U32
  for ne: Bool
  {M.proxy_target_allow(hv, ha, port, ne, False{}) == False{} : Bool}

# ==============================================================================
# Group 6 (FR-FS-3): Path validation (path_accept laws are composition only;
# seg_clean_idempotent and segs_under_head_mismatch are structural; Go property/fuzz
# tests verify raw pathutil.Clean).
# ==============================================================================

law path_rejects_relative:
  for lok: Bool
  for nul: Bool
  for dd: Bool
  for rok: Bool
  for ur: Bool
  {M.path_accept(False{}, lok, nul, dd, rok, ur) == False{} : Bool}

law path_rejects_dotdot:
  for abs: Bool
  for lok: Bool
  for nul: Bool
  for rok: Bool
  for ur: Bool
  {M.path_accept(abs, lok, nul, True{}, rok, ur) == False{} : Bool}

law path_rejects_nul:
  for abs: Bool
  for lok: Bool
  for dd: Bool
  for rok: Bool
  for ur: Bool
  {M.path_accept(abs, lok, True{}, dd, rok, ur) == False{} : Bool}

# Accepted path always satisfies containment (under_any_root == True).
law path_accept_implies_containment:
  for abs: Bool
  for lok: Bool
  for nul: Bool
  for dd: Bool
  for rok: Bool
  for ur: Bool
  for h: {M.path_accept(abs, lok, nul, dd, rok, ur) == True{} : Bool}
  {ur == True{} : Bool}

# Lexical segment cleaning (removing empty and "." segments) is idempotent for all segment lists.
law seg_clean_idempotent:
  for xs: List<&2, M.PathSeg>
  {M.seg_clean_list(M.seg_clean_list(xs)) == M.seg_clean_list(xs) : List<&2, M.PathSeg>}

# Segment-level containment rejects any mismatched head segment (e.g. /workspace2 vs /workspace).
law segs_under_head_mismatch:
  for rh: M.PathSeg
  for rt: List<&2, M.PathSeg>
  for ph: M.PathSeg
  for pt: List<&2, M.PathSeg>
  for h: {M.seg_eq(rh, ph) == False{} : Bool}
  {M.segs_under(rh <> rt, ph <> pt) == False{} : Bool}

# ==============================================================================
# Group 7 (INV-6): Key ownership & tenant visibility
# ==============================================================================

law ownership_admin_allows:
  for pid: U32
  for oid: U32
  {M.can_access_resource(True{}, pid, oid) == M.AccessAllow{} : M.AccessDecision}

law ownership_non_admin_owner_allowed:
  for pid: U32
  for oid: U32
  for h: {U32.is_eq(pid, oid) == True{} : Bool}
  {M.can_access_resource(False{}, pid, oid) == M.AccessAllow{} : M.AccessDecision}

law ownership_non_admin_other_not_found:
  for pid: U32
  for oid: U32
  for h: {U32.is_eq(pid, oid) == False{} : Bool}
  {M.can_access_resource(False{}, pid, oid) == M.AccessNotFound{} : M.AccessDecision}

law event_non_admin_never_sees_pool:
  for pid: U32
  for oid: U32
  {M.can_see_event(False{}, pid, True{}, oid) == False{} : Bool}

law event_non_admin_other_denied:
  for pid: U32
  for oid: U32
  for is_pool: Bool
  for h: {U32.is_eq(pid, oid) == False{} : Bool}
  {M.can_see_event(False{}, pid, is_pool, oid) == False{} : Bool}

# ==============================================================================
# INV-5 exception: disk checks without a result (checkStep)
# ==============================================================================

# A successful check over the limit ends the sandbox at once, whatever came before.
law check_over_limit_ends:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  {M.check_end(M.check_step(f, l, M.ChkOver{})) == M.EndQuota{} : M.CheckEnd}

# A stopped or missing instance ends the sandbox at once, with the reason of its check.
law check_gone_ends:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  {M.check_end(M.check_step(f, l, M.ChkGone{})) == M.EndGone{} : M.CheckEnd}

# While the runtime does not answer, nothing changes: no end, the same count and the same limit.
law check_no_answer_changes_nothing:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  {M.check_step(f, l, M.ChkNoAnswer{}) == M.CheckStepResult{f, l, M.EndNone{}} : M.CheckStepResult}

# A check that did not run changes nothing either.
law check_skipped_changes_nothing:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  {M.check_step(f, l, M.ChkSkipped{}) == M.CheckStepResult{f, l, M.EndNone{}} : M.CheckStepResult}

# Three failures in a row that are not timeouts end the sandbox from any state.
law check_three_failures_end:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  {M.check_end(M.check_then(M.check_then(M.check_step(f, l, M.ChkFailed{}), M.ChkFailed{}), M.ChkFailed{})) == M.EndFailed{} : M.CheckEnd}

# A timeout at the last time limit ends the sandbox.
law check_timeout_at_last_limit_ends:
  for +f: M.CheckFails
  {M.check_end(M.check_step(f, M.Limit60{}, M.ChkTimedOut{})) == M.EndFailed{} : M.CheckEnd}

# A timeout below the last limit never ends it: the next check gets more time.
law check_timeout_at_first_limit_continues:
  for +f: M.CheckFails
  {M.check_step(f, M.Limit10{}, M.ChkTimedOut{}) == M.CheckStepResult{M.fails_up(f), M.Limit30{}, M.EndNone{}} : M.CheckStepResult}

law check_timeout_at_second_limit_continues:
  for +f: M.CheckFails
  {M.check_step(f, M.Limit30{}, M.ChkTimedOut{}) == M.CheckStepResult{M.fails_up(f), M.Limit60{}, M.EndNone{}} : M.CheckStepResult}

# Only a successful check under the limit lowers the count.
law check_only_success_resets:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  for +r: M.CheckResult
  {(M.fewer_fails(M.check_fails(M.check_step(f, l, r)), f) && Bool.not(M.is_under(r))) == False{} : Bool}

# The time limit never goes down.
law check_limit_never_lowers:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  for +r: M.CheckResult
  {M.lower_limit(M.check_limit(M.check_step(f, l, r)), l) == False{} : Bool}

# Mixing timeouts with other failures cannot keep a sandbox alive: five in a row end it from any state.
law check_failures_end_within_five:
  for +f: M.CheckFails
  for +l: M.CheckLimit
  for +a: M.FailKind
  for +b: M.FailKind
  for +c: M.FailKind
  for +d: M.FailKind
  for +e: M.FailKind
  {M.ends_within_five(f, l, a, b, c, d, e) == True{} : Bool}
