import Base
import ./model.bend as M
import ./LAWS.bend as L

# Helpers
def disc_bool(b: Bool) -> Type:
  match b:
    case False{}:
      Empty
    case True{}:
      Unit

def elim_empty(-A: Type, e: Empty) -> A:
  match e:

def absurd_false_eq_true(e: {False{} == True{} : Bool}) -> Empty:
  %Equal.sym(Bool, False{}, True{}, e) : disc_bool(_)
  Unit{}

def absurd_true_eq_false(e: {True{} == False{} : Bool}) -> Empty:
  %e : disc_bool(_)
  Unit{}

def and_false_r(a: Bool) -> {Bool.and(a, False{}) == False{} : Bool}:
  match a:
    case False{}:
      {==}
    case True{}:
      {==}

def and3_false_mid(a: Bool, b: Bool) -> {((a && False{}) && b) == False{} : Bool}:
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

def and4_false_mid(a: Bool, b: Bool, c: Bool) -> {(((a && False{}) && b) && c) == False{} : Bool}:
  match a:
    case True{}:
      {==}
    case False{}:
      {==}

# ==============================================================================
# Group 1 (INV-1) Proofs
# ==============================================================================

def L.step_terminal_absorbs(s, e, h):
  match s:
    case M.Creating{}:
      elim_empty({M.step_persisted(M.step(M.Creating{}, e)) == False{} : Bool}, absurd_false_eq_true(h))
    case M.Running{}:
      elim_empty({M.step_persisted(M.step(M.Running{}, e)) == False{} : Bool}, absurd_false_eq_true(h))
    case M.Destroying{}:
      elim_empty({M.step_persisted(M.step(M.Destroying{}, e)) == False{} : Bool}, absurd_false_eq_true(h))
    case M.Destroyed{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}
    case M.Failed{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}
    case M.Expired{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}

def L.step_no_resurrection(s, e, h):
  match s:
    case M.Creating{}:
      elim_empty({M.is_terminal(M.step_next(M.step(M.Creating{}, e))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Running{}:
      elim_empty({M.is_terminal(M.step_next(M.step(M.Running{}, e))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroying{}:
      elim_empty({M.is_terminal(M.step_next(M.step(M.Destroying{}, e))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroyed{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}
    case M.Failed{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}
    case M.Expired{}:
      match e:
        case M.EvCreated{}:
          {==}
        case M.EvCreateFailed{}:
          {==}
        case M.EvDestroyRequested{}:
          {==}
        case M.EvDestroyedInstance{}:
          {==}
        case M.EvExpiredInstance{}:
          {==}
        case M.EvLostInstance{}:
          {==}

def L.step_only_allowed_edges(s, e, h):
  match s e:
    case M.Creating{} M.EvCreated{}:
      {==}
    case M.Creating{} M.EvCreateFailed{}:
      {==}
    case M.Creating{} M.EvLostInstance{}:
      {==}
    case M.Running{} M.EvDestroyRequested{}:
      {==}
    case M.Running{} M.EvLostInstance{}:
      {==}
    case M.Destroying{} M.EvDestroyedInstance{}:
      {==}
    case M.Destroying{} M.EvExpiredInstance{}:
      {==}
    case M.Destroying{} M.EvLostInstance{}:
      {==}
    case M.Creating{} M.EvDestroyRequested{}:
      elim_empty({M.is_allowed_edge(M.Creating{}, M.step_next(M.step(M.Creating{}, M.EvDestroyRequested{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Creating{} M.EvDestroyedInstance{}:
      elim_empty({M.is_allowed_edge(M.Creating{}, M.step_next(M.step(M.Creating{}, M.EvDestroyedInstance{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Creating{} M.EvExpiredInstance{}:
      elim_empty({M.is_allowed_edge(M.Creating{}, M.step_next(M.step(M.Creating{}, M.EvExpiredInstance{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Running{} M.EvCreated{}:
      elim_empty({M.is_allowed_edge(M.Running{}, M.step_next(M.step(M.Running{}, M.EvCreated{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Running{} M.EvCreateFailed{}:
      elim_empty({M.is_allowed_edge(M.Running{}, M.step_next(M.step(M.Running{}, M.EvCreateFailed{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Running{} M.EvDestroyedInstance{}:
      elim_empty({M.is_allowed_edge(M.Running{}, M.step_next(M.step(M.Running{}, M.EvDestroyedInstance{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Running{} M.EvExpiredInstance{}:
      elim_empty({M.is_allowed_edge(M.Running{}, M.step_next(M.step(M.Running{}, M.EvExpiredInstance{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroying{} M.EvCreated{}:
      elim_empty({M.is_allowed_edge(M.Destroying{}, M.step_next(M.step(M.Destroying{}, M.EvCreated{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroying{} M.EvCreateFailed{}:
      elim_empty({M.is_allowed_edge(M.Destroying{}, M.step_next(M.step(M.Destroying{}, M.EvCreateFailed{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroying{} M.EvDestroyRequested{}:
      elim_empty({M.is_allowed_edge(M.Destroying{}, M.step_next(M.step(M.Destroying{}, M.EvDestroyRequested{}))) == True{} : Bool}, absurd_false_eq_true(h))
    case M.Destroyed{} ev:
      elim_empty({M.is_allowed_edge(M.Destroyed{}, M.step_next(M.step(M.Destroyed{}, ev))) == True{} : Bool}, absurd_false_eq_true(Equal.trans(Bool, False{}, M.step_persisted(M.step(M.Destroyed{}, ev)), True{}, Equal.sym(Bool, M.step_persisted(M.step(M.Destroyed{}, ev)), False{}, L.step_terminal_absorbs(M.Destroyed{}, ev, {==})), h)))
    case M.Failed{} ev:
      elim_empty({M.is_allowed_edge(M.Failed{}, M.step_next(M.step(M.Failed{}, ev))) == True{} : Bool}, absurd_false_eq_true(Equal.trans(Bool, False{}, M.step_persisted(M.step(M.Failed{}, ev)), True{}, Equal.sym(Bool, M.step_persisted(M.step(M.Failed{}, ev)), False{}, L.step_terminal_absorbs(M.Failed{}, ev, {==})), h)))
    case M.Expired{} ev:
      elim_empty({M.is_allowed_edge(M.Expired{}, M.step_next(M.step(M.Expired{}, ev))) == True{} : Bool}, absurd_false_eq_true(Equal.trans(Bool, False{}, M.step_persisted(M.step(M.Expired{}, ev)), True{}, Equal.sym(Bool, M.step_persisted(M.step(M.Expired{}, ev)), False{}, L.step_terminal_absorbs(M.Expired{}, ev, {==})), h)))

# ==============================================================================
# Group 2 (INV-5) Proofs
# ==============================================================================

def L.exec_terminal_absorbs(s, i, h):
  match s:
    case M.ExecRunning{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecRunning{}, i)) == M.CmdNone{} : M.ExecCmd}, absurd_false_eq_true(h))
    case M.ExecCancelling{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecCancelling{}, i)) == M.CmdNone{} : M.ExecCmd}, absurd_false_eq_true(h))
    case M.ExecAwaitCancel{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecAwaitCancel{}, i)) == M.CmdNone{} : M.ExecCmd}, absurd_false_eq_true(h))
    case M.ExecAwaitCommand{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecAwaitCommand{}, i)) == M.CmdNone{} : M.ExecCmd}, absurd_false_eq_true(h))
    case M.ExecCompleted{}:
      match i:
        case M.InCommandCompleted{}:
          {==}
        case M.InCancellationCompleted{}:
          {==}
        case M.InClientCancelled{}:
          {==}
        case M.InHelperFailed{}:
          {==}
        case M.InNeverStarted{}:
          {==}
        case M.InHardDeadline{}:
          {==}
    case M.ExecNotStarted{}:
      match i:
        case M.InCommandCompleted{}:
          {==}
        case M.InCancellationCompleted{}:
          {==}
        case M.InClientCancelled{}:
          {==}
        case M.InHelperFailed{}:
          {==}
        case M.InNeverStarted{}:
          {==}
        case M.InHardDeadline{}:
          {==}
    case M.ExecFailed{r}:
      match i:
        case M.InCommandCompleted{}:
          {==}
        case M.InCancellationCompleted{}:
          {==}
        case M.InClientCancelled{}:
          {==}
        case M.InHelperFailed{}:
          {==}
        case M.InNeverStarted{}:
          {==}
        case M.InHardDeadline{}:
          {==}

def L.exec_helper_failed_destroys(s, h):
  match s:
    case M.ExecRunning{}:
      {==}
    case M.ExecCancelling{}:
      {==}
    case M.ExecAwaitCancel{}:
      {==}
    case M.ExecAwaitCommand{}:
      {==}
    case M.ExecCompleted{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecCompleted{}, M.InHelperFailed{})) == M.CmdDestroy{M.FailUncertain{}} : M.ExecCmd}, absurd_true_eq_false(h))
    case M.ExecNotStarted{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecNotStarted{}, M.InHelperFailed{})) == M.CmdDestroy{M.FailUncertain{}} : M.ExecCmd}, absurd_true_eq_false(h))
    case M.ExecFailed{r}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecFailed{r}, M.InHelperFailed{})) == M.CmdDestroy{M.FailUncertain{}} : M.ExecCmd}, absurd_true_eq_false(h))

def L.exec_hard_deadline_destroys(s, h):
  match s:
    case M.ExecRunning{}:
      {==}
    case M.ExecCancelling{}:
      {==}
    case M.ExecAwaitCancel{}:
      {==}
    case M.ExecAwaitCommand{}:
      {==}
    case M.ExecCompleted{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecCompleted{}, M.InHardDeadline{})) == M.CmdDestroy{M.FailDeadline{}} : M.ExecCmd}, absurd_true_eq_false(h))
    case M.ExecNotStarted{}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecNotStarted{}, M.InHardDeadline{})) == M.CmdDestroy{M.FailDeadline{}} : M.ExecCmd}, absurd_true_eq_false(h))
    case M.ExecFailed{r}:
      elim_empty({M.exec_step_cmd(M.exec_step(M.ExecFailed{r}, M.InHardDeadline{})) == M.CmdDestroy{M.FailDeadline{}} : M.ExecCmd}, absurd_true_eq_false(h))

def L.exec_never_started_closes(s, h):
  match s:
    case M.ExecRunning{}:
      {==}
    case M.ExecCancelling{}:
      {==}
    case M.ExecAwaitCancel{}:
      {==}
    case M.ExecAwaitCommand{}:
      {==}
    case M.ExecCompleted{}:
      elim_empty({M.exec_step(M.ExecCompleted{}, M.InNeverStarted{}) == M.ExecStepResult{M.ExecNotStarted{}, M.CmdClose{}} : M.ExecStepResult}, absurd_true_eq_false(h))
    case M.ExecNotStarted{}:
      elim_empty({M.exec_step(M.ExecNotStarted{}, M.InNeverStarted{}) == M.ExecStepResult{M.ExecNotStarted{}, M.CmdClose{}} : M.ExecStepResult}, absurd_true_eq_false(h))
    case M.ExecFailed{r}:
      elim_empty({M.exec_step(M.ExecFailed{r}, M.InNeverStarted{}) == M.ExecStepResult{M.ExecNotStarted{}, M.CmdClose{}} : M.ExecStepResult}, absurd_true_eq_false(h))

def L.exec_persist_iff_completed(s, i):
  match s i:
    case M.ExecRunning{} M.InCommandCompleted{}:
      {==}
    case M.ExecRunning{} M.InCancellationCompleted{}:
      {==}
    case M.ExecRunning{} M.InClientCancelled{}:
      {==}
    case M.ExecRunning{} M.InHelperFailed{}:
      {==}
    case M.ExecRunning{} M.InNeverStarted{}:
      {==}
    case M.ExecRunning{} M.InHardDeadline{}:
      {==}
    case M.ExecCancelling{} M.InCommandCompleted{}:
      {==}
    case M.ExecCancelling{} M.InCancellationCompleted{}:
      {==}
    case M.ExecCancelling{} M.InClientCancelled{}:
      {==}
    case M.ExecCancelling{} M.InHelperFailed{}:
      {==}
    case M.ExecCancelling{} M.InNeverStarted{}:
      {==}
    case M.ExecCancelling{} M.InHardDeadline{}:
      {==}
    case M.ExecAwaitCancel{} M.InCommandCompleted{}:
      {==}
    case M.ExecAwaitCancel{} M.InCancellationCompleted{}:
      {==}
    case M.ExecAwaitCancel{} M.InClientCancelled{}:
      {==}
    case M.ExecAwaitCancel{} M.InHelperFailed{}:
      {==}
    case M.ExecAwaitCancel{} M.InNeverStarted{}:
      {==}
    case M.ExecAwaitCancel{} M.InHardDeadline{}:
      {==}
    case M.ExecAwaitCommand{} M.InCommandCompleted{}:
      {==}
    case M.ExecAwaitCommand{} M.InCancellationCompleted{}:
      {==}
    case M.ExecAwaitCommand{} M.InClientCancelled{}:
      {==}
    case M.ExecAwaitCommand{} M.InHelperFailed{}:
      {==}
    case M.ExecAwaitCommand{} M.InNeverStarted{}:
      {==}
    case M.ExecAwaitCommand{} M.InHardDeadline{}:
      {==}
    case M.ExecCompleted{} M.InCommandCompleted{}:
      {==}
    case M.ExecCompleted{} M.InCancellationCompleted{}:
      {==}
    case M.ExecCompleted{} M.InClientCancelled{}:
      {==}
    case M.ExecCompleted{} M.InHelperFailed{}:
      {==}
    case M.ExecCompleted{} M.InNeverStarted{}:
      {==}
    case M.ExecCompleted{} M.InHardDeadline{}:
      {==}
    case M.ExecNotStarted{} M.InCommandCompleted{}:
      {==}
    case M.ExecNotStarted{} M.InCancellationCompleted{}:
      {==}
    case M.ExecNotStarted{} M.InClientCancelled{}:
      {==}
    case M.ExecNotStarted{} M.InHelperFailed{}:
      {==}
    case M.ExecNotStarted{} M.InNeverStarted{}:
      {==}
    case M.ExecNotStarted{} M.InHardDeadline{}:
      {==}
    case M.ExecFailed{_} M.InCommandCompleted{}:
      {==}
    case M.ExecFailed{_} M.InCancellationCompleted{}:
      {==}
    case M.ExecFailed{_} M.InClientCancelled{}:
      {==}
    case M.ExecFailed{_} M.InHelperFailed{}:
      {==}
    case M.ExecFailed{_} M.InNeverStarted{}:
      {==}
    case M.ExecFailed{_} M.InHardDeadline{}:
      {==}

def L.parse_status_requires_cleanup(sz, jv, idm, ec, tm, to, ca, sl):
  match sz jv idm:
    case True{} True{} True{}:
      {==}
    case True{} True{} False{}:
      {==}
    case True{} False{} _:
      {==}
    case False{} _ _:
      {==}

def L.parse_status_requires_transport(sz, jv, idm, cc, ec, to, ca, sl):
  match sz jv idm cc ec:
    case True{} True{} True{} True{} True{}:
      {==}
    case True{} True{} True{} True{} False{}:
      {==}
    case True{} True{} True{} False{} _:
      {==}
    case True{} True{} False{} _ _:
      {==}
    case True{} False{} _ _ _:
      {==}
    case False{} _ _ _ _:
      {==}

def L.parse_status_requires_id(sz, jv, cc, ec, tm, to, ca, sl):
  match sz jv:
    case True{} True{}:
      {==}
    case True{} False{}:
      {==}
    case False{} _:
      {==}

def L.parse_status_rejects_timeout_and_cancel(sz, jv, idm, cc, ec, tm, sl):
  match sz jv idm cc ec tm:
    case True{} True{} True{} True{} True{} True{}:
      {==}
    case True{} True{} True{} True{} True{} False{}:
      {==}
    case True{} True{} True{} True{} False{} _:
      {==}
    case True{} True{} True{} False{} _ _:
      {==}
    case True{} True{} False{} _ _ _:
      {==}
    case True{} False{} _ _ _ _:
      {==}
    case False{} _ _ _ _ _:
      {==}

# ==============================================================================
# Group 3 (INV-3) Proofs
# ==============================================================================

def L.expiry_non_running_none(p, now, exp, act, idle, h):
  match p:
    case M.Creating{}:
      {==}
    case M.Running{}:
      elim_empty({M.expiry_reason(M.Running{}, now, exp, act, idle) == M.ExpNone{} : M.Expiry}, absurd_true_eq_false(h))
    case M.Destroying{}:
      {==}
    case M.Destroyed{}:
      {==}
    case M.Failed{}:
      {==}
    case M.Expired{}:
      {==}

def L.expiry_ttl_precedence(now, exp, act, idle, h):
  %Equal.sym(Bool, Nat.is_ge(now, exp), True{}, h) : {M.pick_expiry(_, M.ExpTTL{}, M.expiry_idle_check(now, act, idle)) == M.ExpTTL{} : M.Expiry}
  {==}

def L.expiry_idle_exact(now, exp, act, k, h1, h2):
  %Equal.sym(Bool, Nat.is_ge(now, exp), False{}, h1) : {M.pick_expiry(_, M.ExpTTL{}, M.pick_expiry(Nat.is_ge(now, Nat.add(act, 1n+k)), M.ExpIdle{}, M.ExpNone{})) == M.ExpIdle{} : M.Expiry}
  %Equal.sym(Bool, Nat.is_ge(now, Nat.add(act, 1n+k)), True{}, h2) : {M.pick_expiry(_, M.ExpIdle{}, M.ExpNone{}) == M.ExpIdle{} : M.Expiry}
  {==}

def L.expiry_none_when_idle_zero(now, exp, act, h1):
  %Equal.sym(Bool, Nat.is_ge(now, exp), False{}, h1) : {M.pick_expiry(_, M.ExpTTL{}, M.ExpNone{}) == M.ExpNone{} : M.Expiry}
  {==}

def L.expiry_none_when_before_idle(now, exp, act, k, h1, h2):
  %Equal.sym(Bool, Nat.is_ge(now, exp), False{}, h1) : {M.pick_expiry(_, M.ExpTTL{}, M.pick_expiry(Nat.is_ge(now, Nat.add(act, 1n+k)), M.ExpIdle{}, M.ExpNone{})) == M.ExpNone{} : M.Expiry}
  %Equal.sym(Bool, Nat.is_ge(now, Nat.add(act, 1n+k)), False{}, h2) : {M.pick_expiry(_, M.ExpIdle{}, M.ExpNone{}) == M.ExpNone{} : M.Expiry}
  {==}

# ==============================================================================
# Group 4 (INV-1 & INV-4) Proofs
# ==============================================================================

def L.reconcile_terminal_removes_orphan(s, present, interrupted, h):
  match s:
    case M.Creating{}:
      elim_empty({M.reconcile_decision(M.Creating{}, present, interrupted) == M.RemoveOrphan{} : M.ReconcileAct}, absurd_false_eq_true(h))
    case M.Running{}:
      elim_empty({M.reconcile_decision(M.Running{}, present, interrupted) == M.RemoveOrphan{} : M.ReconcileAct}, absurd_false_eq_true(h))
    case M.Destroying{}:
      elim_empty({M.reconcile_decision(M.Destroying{}, present, interrupted) == M.RemoveOrphan{} : M.ReconcileAct}, absurd_false_eq_true(h))
    case M.Destroyed{}:
      {==}
    case M.Failed{}:
      {==}
    case M.Expired{}:
      {==}

def L.reconcile_destroying_resumes(present, interrupted):
  {==}

def L.reconcile_creating_lost(present, interrupted):
  {==}

def L.reconcile_missing_running_lost(interrupted):
  {==}

def L.reconcile_interrupted_fails_closed():
  {==}

def L.reconcile_keep_iff_healthy(p, present, interrupted):
  match p present interrupted:
    case M.Creating{} _ _:
      {==}
    case M.Running{} True{} False{}:
      {==}
    case M.Running{} True{} True{}:
      {==}
    case M.Running{} False{} _:
      {==}
    case M.Destroying{} _ _:
      {==}
    case M.Destroyed{} _ _:
      {==}
    case M.Failed{} _ _:
      {==}
    case M.Expired{} _ _:
      {==}

# ==============================================================================
# Group 5 (INV-7) Proofs
# ==============================================================================

def L.ip4_blocked_always_denied(a, b, c, d, h):
  %Equal.sym(Bool, M.ip4_blocked(a, b, c, d), True{}, h) : {(M.ip4_in_range(a, b, c, d) && Bool.not(_)) == False{} : Bool}
  and_false_r(M.ip4_in_range(a, b, c, d))

def L.ip6_outside_global_unicast_denied(h0, h1, h2, h3, h4, h5, h6, h7, hm, hg):
  %Equal.sym(Bool, M.ip6_is_v4_mapped(h0, h1, h2, h3, h4, h5), False{}, hm) : {M.ip6_public_dispatch(_, h0, h1, h6, h7) == False{} : Bool}
  %Equal.sym(Bool, M.ip6_in_global_unicast(h0), False{}, hg) : {(_ && Bool.not(M.ip6_blocked_in_2000_3(h0, h1))) == False{} : Bool}
  {==}

def L.ip6_blocked_in_2000_3_denied(h0, h1, h2, h3, h4, h5, h6, h7, hm, hb):
  %Equal.sym(Bool, M.ip6_is_v4_mapped(h0, h1, h2, h3, h4, h5), False{}, hm) : {M.ip6_public_dispatch(_, h0, h1, h6, h7) == False{} : Bool}
  %Equal.sym(Bool, M.ip6_blocked_in_2000_3(h0, h1), True{}, hb) : {(M.ip6_in_global_unicast(h0) && Bool.not(_)) == False{} : Bool}
  and_false_r(M.ip6_in_global_unicast(h0))

def L.ip6_mapped_matches_ip4(h6, h7):
  {==}

def hchar_lower_canonical(c: M.HostChar) -> {M.hchar_is_canonical(M.hchar_lower(c)) == True{} : Bool}:
  match c:
    case M.HLower{_}:
      {==}
    case M.HUpper{_}:
      {==}
    case M.HDigit{_}:
      {==}
    case M.HHyphen{}:
      {==}
    case M.HDot{}:
      {==}
    case M.HOther{_}:
      {==}

def L.host_lower_canonical(cs):
  match cs:
    case Nil{}:
      {==}
    case Con{h, t}:
      %Equal.sym(Bool, M.hchar_is_canonical(M.hchar_lower(h)), True{}, hchar_lower_canonical(h)) : {(_ && M.host_all_canonical(M.host_lower(t))) == True{} : Bool}
      L.host_lower_canonical(t)

def hchar_lower_idem(c: M.HostChar) -> {M.hchar_lower(M.hchar_lower(c)) == M.hchar_lower(c) : M.HostChar}:
  match c:
    case M.HLower{_}:
      {==}
    case M.HUpper{_}:
      {==}
    case M.HDigit{_}:
      {==}
    case M.HHyphen{}:
      {==}
    case M.HDot{}:
      {==}
    case M.HOther{_}:
      {==}

def L.host_lower_idempotent(cs):
  match cs:
    case Nil{}:
      {==}
    case Con{h, t}:
      %Equal.sym(M.HostChar, M.hchar_lower(M.hchar_lower(h)), M.hchar_lower(h), hchar_lower_idem(h)) : {(_ <> M.host_lower(M.host_lower(t))) == (M.hchar_lower(h) <> M.host_lower(t)) : List<&2, M.HostChar>}
      %Equal.sym(List<&2, M.HostChar>, M.host_lower(M.host_lower(t)), M.host_lower(t), L.host_lower_idempotent(t)) : {(M.hchar_lower(h) <> _) == (M.hchar_lower(h) <> M.host_lower(t)) : List<&2, M.HostChar>}
      {==}

def L.host_rejects_ip_literal(lok, alb, neh, ldh):
  match lok:
    case True{}:
      {==}
    case False{}:
      {==}

def L.proxy_target_denies_non_80_443(hv, ha, port, ne, pub, h80, h443):
  %Equal.sym(Bool, U32.is_eq(port, 80), False{}, h80) : {((((hv && ha) && (_ || U32.is_eq(port, 443))) && ne) && pub) == False{} : Bool}
  %Equal.sym(Bool, U32.is_eq(port, 443), False{}, h443) : {((((hv && ha) && (False{} || _)) && ne) && pub) == False{} : Bool}
  and4_false_mid(hv && ha, ne, pub)

def L.proxy_target_requires_allowlist(hv, port, ne, pub):
  match hv:
    case True{}:
      {==}
    case False{}:
      {==}

def L.proxy_target_requires_nonempty_dns(hv, ha, port, pub):
  and3_false_mid(hv && ha && M.port_allowed(port), pub)

def L.proxy_target_requires_all_public(hv, ha, port, ne):
  and_false_r(hv && ha && M.port_allowed(port) && ne)

# ==============================================================================
# Group 6 (FR-FS-3) Proofs
# ==============================================================================

def L.path_rejects_relative(lok, nul, dd, rok, ur):
  {==}

def L.path_rejects_dotdot(abs, lok, nul, rok, ur):
  match abs lok nul:
    case True{} True{} False{}:
      {==}
    case True{} True{} True{}:
      {==}
    case True{} False{} _:
      {==}
    case False{} _ _:
      {==}

def L.path_rejects_nul(abs, lok, dd, rok, ur):
  match abs lok:
    case True{} True{}:
      {==}
    case True{} False{}:
      {==}
    case False{} _:
      {==}

def L.path_accept_implies_containment(abs, lok, nul, dd, rok, ur, h):
  match ur:
    case True{}:
      {==}
    case False{}:
      elim_empty({False{} == True{} : Bool}, absurd_false_eq_true(Equal.trans(Bool, False{}, M.path_accept(abs, lok, nul, dd, rok, False{}), True{}, Equal.sym(Bool, M.path_accept(abs, lok, nul, dd, rok, False{}), False{}, and_false_r(abs && lok && Bool.not(nul) && Bool.not(dd) && rok)), h)))

def L.seg_clean_idempotent(xs):
  match xs:
    case Nil{}:
      {==}
    case Con{M.SegEmpty{}, t}:
      L.seg_clean_idempotent(t)
    case Con{M.SegDot{}, t}:
      L.seg_clean_idempotent(t)
    case Con{M.SegDotDot{}, t}:
      %Equal.sym(List<&2, M.PathSeg>, M.seg_clean_list(M.seg_clean_list(t)), M.seg_clean_list(t), L.seg_clean_idempotent(t)) : {(M.SegDotDot{} <> _) == (M.SegDotDot{} <> M.seg_clean_list(t)) : List<&2, M.PathSeg>}
      {==}
    case Con{M.SegName{nm}, t}:
      %Equal.sym(List<&2, M.PathSeg>, M.seg_clean_list(M.seg_clean_list(t)), M.seg_clean_list(t), L.seg_clean_idempotent(t)) : {(M.SegName{nm} <> _) == (M.SegName{nm} <> M.seg_clean_list(t)) : List<&2, M.PathSeg>}
      {==}

def L.segs_under_head_mismatch(rh, rt, ph, pt, h):
  %Equal.sym(Bool, M.seg_eq(rh, ph), False{}, h) : {(_ && M.segs_under(rt, pt)) == False{} : Bool}
  {==}

# ==============================================================================
# Group 7 (INV-6) Proofs
# ==============================================================================

def L.ownership_admin_allows(pid, oid):
  {==}

def L.ownership_non_admin_owner_allowed(pid, oid, h):
  %Equal.sym(Bool, U32.is_eq(pid, oid), True{}, h) : {M.access_if(_) == M.AccessAllow{} : M.AccessDecision}
  {==}

def L.ownership_non_admin_other_not_found(pid, oid, h):
  %Equal.sym(Bool, U32.is_eq(pid, oid), False{}, h) : {M.access_if(_) == M.AccessNotFound{} : M.AccessDecision}
  {==}

def L.event_non_admin_never_sees_pool(pid, oid):
  {==}

def L.event_non_admin_other_denied(pid, oid, is_pool, h):
  %Equal.sym(Bool, U32.is_eq(pid, oid), False{}, h) : {(Bool.not(is_pool) && _) == False{} : Bool}
  and_false_r(Bool.not(is_pool))

def L.check_over_limit_ends(f, l):
  match f l:
    case M.Fails0{} M.Limit10{}:
      {==}
    case M.Fails0{} M.Limit30{}:
      {==}
    case M.Fails0{} M.Limit60{}:
      {==}
    case M.Fails1{} M.Limit10{}:
      {==}
    case M.Fails1{} M.Limit30{}:
      {==}
    case M.Fails1{} M.Limit60{}:
      {==}
    case M.Fails2{} M.Limit10{}:
      {==}
    case M.Fails2{} M.Limit30{}:
      {==}
    case M.Fails2{} M.Limit60{}:
      {==}
    case M.Fails3{} M.Limit10{}:
      {==}
    case M.Fails3{} M.Limit30{}:
      {==}
    case M.Fails3{} M.Limit60{}:
      {==}

def L.check_gone_ends(f, l):
  match f l:
    case M.Fails0{} M.Limit10{}:
      {==}
    case M.Fails0{} M.Limit30{}:
      {==}
    case M.Fails0{} M.Limit60{}:
      {==}
    case M.Fails1{} M.Limit10{}:
      {==}
    case M.Fails1{} M.Limit30{}:
      {==}
    case M.Fails1{} M.Limit60{}:
      {==}
    case M.Fails2{} M.Limit10{}:
      {==}
    case M.Fails2{} M.Limit30{}:
      {==}
    case M.Fails2{} M.Limit60{}:
      {==}
    case M.Fails3{} M.Limit10{}:
      {==}
    case M.Fails3{} M.Limit30{}:
      {==}
    case M.Fails3{} M.Limit60{}:
      {==}

def L.check_no_answer_changes_nothing(f, l):
  match f l:
    case M.Fails0{} M.Limit10{}:
      {==}
    case M.Fails0{} M.Limit30{}:
      {==}
    case M.Fails0{} M.Limit60{}:
      {==}
    case M.Fails1{} M.Limit10{}:
      {==}
    case M.Fails1{} M.Limit30{}:
      {==}
    case M.Fails1{} M.Limit60{}:
      {==}
    case M.Fails2{} M.Limit10{}:
      {==}
    case M.Fails2{} M.Limit30{}:
      {==}
    case M.Fails2{} M.Limit60{}:
      {==}
    case M.Fails3{} M.Limit10{}:
      {==}
    case M.Fails3{} M.Limit30{}:
      {==}
    case M.Fails3{} M.Limit60{}:
      {==}

def L.check_skipped_changes_nothing(f, l):
  match f l:
    case M.Fails0{} M.Limit10{}:
      {==}
    case M.Fails0{} M.Limit30{}:
      {==}
    case M.Fails0{} M.Limit60{}:
      {==}
    case M.Fails1{} M.Limit10{}:
      {==}
    case M.Fails1{} M.Limit30{}:
      {==}
    case M.Fails1{} M.Limit60{}:
      {==}
    case M.Fails2{} M.Limit10{}:
      {==}
    case M.Fails2{} M.Limit30{}:
      {==}
    case M.Fails2{} M.Limit60{}:
      {==}
    case M.Fails3{} M.Limit10{}:
      {==}
    case M.Fails3{} M.Limit30{}:
      {==}
    case M.Fails3{} M.Limit60{}:
      {==}

def L.check_three_failures_end(f, l):
  match f l:
    case M.Fails0{} M.Limit10{}:
      {==}
    case M.Fails0{} M.Limit30{}:
      {==}
    case M.Fails0{} M.Limit60{}:
      {==}
    case M.Fails1{} M.Limit10{}:
      {==}
    case M.Fails1{} M.Limit30{}:
      {==}
    case M.Fails1{} M.Limit60{}:
      {==}
    case M.Fails2{} M.Limit10{}:
      {==}
    case M.Fails2{} M.Limit30{}:
      {==}
    case M.Fails2{} M.Limit60{}:
      {==}
    case M.Fails3{} M.Limit10{}:
      {==}
    case M.Fails3{} M.Limit30{}:
      {==}
    case M.Fails3{} M.Limit60{}:
      {==}

def L.check_timeout_at_last_limit_ends(f):
  match f:
    case M.Fails0{}:
      {==}
    case M.Fails1{}:
      {==}
    case M.Fails2{}:
      {==}
    case M.Fails3{}:
      {==}

def L.check_timeout_at_first_limit_continues(f):
  match f:
    case M.Fails0{}:
      {==}
    case M.Fails1{}:
      {==}
    case M.Fails2{}:
      {==}
    case M.Fails3{}:
      {==}

def L.check_timeout_at_second_limit_continues(f):
  match f:
    case M.Fails0{}:
      {==}
    case M.Fails1{}:
      {==}
    case M.Fails2{}:
      {==}
    case M.Fails3{}:
      {==}

def L.check_only_success_resets(f, l, r):
  match f l r:
    case M.Fails0{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkSkipped{}:
      {==}

def L.check_limit_never_lowers(f, l, r):
  match f l r:
    case M.Fails0{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails0{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails1{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails2{} M.Limit60{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit10{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit30{} M.ChkSkipped{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkUnder{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkOver{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkNoAnswer{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkGone{}:
      {==}
    case M.Fails3{} M.Limit60{} M.ChkSkipped{}:
      {==}

def L.check_failures_end_within_five(f, l, a, b, c, d, e):
  match f l a b c d e:
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails0{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails1{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails2{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit10{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit30{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{} M.KindTimedOut{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindFailed{}:
      {==}
    case M.Fails3{} M.Limit60{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{} M.KindTimedOut{}:
      {==}
