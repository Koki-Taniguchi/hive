/- The Boolean inputs are predicates on the Go data, not a model of the
   provider or of the disk. Export.lean enumerates this boundary for Go. -/
namespace Hive

inductive Route where
  | fresh | resume | handoff
  deriving DecidableEq, Repr

def route (empty resumable hasId aligned : Bool) : Route :=
  if empty then .fresh
  else if resumable && hasId && aligned then .resume
  else .handoff

theorem resume_iff : ∀ e r i a : Bool,
    route e r i a = .resume ↔ e = false ∧ r = true ∧ i = true ∧ a = true := by
  decide

theorem clear_is_fresh (r i a : Bool) : route true r i a = .fresh := by
  rfl

inductive Admission where
  | execute | replay | conflict | busy
  deriving DecidableEq, Repr

def admit (seen same running : Bool) : Admission :=
  if seen then if same then .replay else .conflict
  else if running then .busy else .execute

theorem execute_iff : ∀ s i b : Bool,
    admit s i b = .execute ↔ s = false ∧ b = false := by decide

theorem receipt_conflict (b : Bool) : admit true false b = .conflict := by rfl

-- The first successful admission stores a durable receipt before dispatch.
-- This lemma assumes no receipt is lost. It does not assert exactly-once I/O.
def launches (seen : Bool) : List (Bool × Bool) → Nat
  | [] => 0
  | (same, running) :: rest =>
    if admit seen same running = .execute then 1 + launches true rest
    else launches seen rest

theorem no_repeat (xs : List (Bool × Bool)) : launches true xs = 0 := by
  induction xs with
  | nil => rfl
  | cons p xs ih =>
    rcases p with ⟨same, running⟩
    simp [launches, (execute_iff _ _ _), ih]

theorem at_most_once (xs : List (Bool × Bool)) : launches false xs ≤ 1 := by
  induction xs with
  | nil => decide
  | cons p xs ih =>
    rcases p with ⟨same, running⟩
    simp only [launches]
    split
    · simp [no_repeat]
    · exact ih

def allowOnce (live matching eligible accepted : Bool) : Bool :=
  live && matching && eligible && accepted

theorem grant_iff : ∀ l m e a : Bool, allowOnce l m e a = true ↔
    l = true ∧ m = true ∧ e = true ∧ a = true := by decide

-- One CLI can have many users and at most one updater. An update never waits
-- for the users. When nobody uses the CLI, the updater also holds it alone,
-- so that no turn starts on a half-installed program.
structure Leases where
  users : Nat
  updating : Bool
  alone : Bool

def Leases.safe (s : Leases) : Prop :=
  s.alone = true → s.users = 0 ∧ s.updating = true

def Leases.mayUse (s : Leases) : Bool := !s.alone
def Leases.mayUpgrade (s : Leases) : Bool := !s.updating
def Leases.mayHold (s : Leases) : Bool := !s.alone && s.users == 0

inductive Event where
  | start | finish | upgrade | unlock

def step (s : Leases) : Event → Leases
  | .start => if s.mayUse then { s with users := s.users + 1 } else s
  | .finish => { s with users := s.users - 1 }
  | .upgrade => if s.mayUpgrade then ⟨s.users, true, s.mayHold⟩ else s
  | .unlock => { s with updating := false, alone := false }

theorem step_safe (s : Leases) (a : Event) (h : s.safe) : (step s a).safe := by
  rcases s with ⟨n, u, o⟩
  cases a <;> cases u <;> cases o <;>
    simp_all [step, Leases.safe, Leases.mayUse, Leases.mayUpgrade, Leases.mayHold]

theorem trace_safe (xs : List Event) (s : Leases) (h : s.safe) :
    (xs.foldl step s).safe := by
  induction xs generalizing s with
  | nil => exact h
  | cons a xs ih => exact ih _ (step_safe s a h)

-- However many turns are running, the update starts and leaves them running.
-- It holds the CLI alone exactly when there are none.
theorem active_never_blocks_upgrade (n : Nat) :
    step ⟨n, false, false⟩ .upgrade = ⟨n, true, n == 0⟩ := by
  simp [step, Leases.mayUpgrade, Leases.mayHold]

theorem one_updater (n : Nat) (o : Bool) :
    step ⟨n, true, o⟩ .upgrade = ⟨n, true, o⟩ := by
  simp [step, Leases.mayUpgrade]

-- A new turn is refused exactly while an updater holds the CLI alone.
theorem start_refused_iff (s : Leases) : step s .start = s ↔ s.alone = true := by
  rcases s with ⟨n, u, o⟩
  cases o <;> simp [step, Leases.mayUse]

-- The running server must match the owner of the waiting list. An empty
-- server ID is the offline client, even when the owner is also empty.
def canDispatch (online same waiting : Bool) : Bool :=
  online && same && waiting

theorem dispatch_iff : ∀ online same waiting : Bool,
    canDispatch online same waiting = true ↔
      online = true ∧ same = true ∧ waiting = true := by decide

def claim (online same once : Bool) (xs : List Nat) : List Nat × Bool :=
  if canDispatch online same (!xs.isEmpty) then
    (xs.drop 1, !once && !(xs.drop 1).isEmpty)
  else (xs, false)

theorem restart_pauses (xs : List Nat) (once : Bool) :
    claim true false once xs = (xs, false) := by simp [claim, canDispatch]

theorem one_shot (key : Nat) (xs : List Nat) :
    claim true true true (key :: xs) = (xs, false) := by
  simp [claim, canDispatch]

theorem claim_fifo (key : Nat) (xs : List Nat) (once : Bool) :
    (claim true true once (key :: xs)).1 = xs := by simp [claim, canDispatch]

-- Only non-default saved modes matter. A provider switch, a new profile,
-- a queue boundary or a one-shot permission each requires new authority.
def inheritPermission (sameProvider sameProfile queued supported once : Bool) : Bool :=
  sameProvider && sameProfile && !queued && supported && !once

theorem no_implicit_bypass (p a q s : Bool) :
    inheritPermission p a q s true = false := by
  simp [inheritPermission]

theorem isolation : ∀ p a q s o : Bool,
    inheritPermission p a q s o = true →
    p = true ∧ a = true ∧ q = false ∧ s = true ∧ o = false := by decide

-- A delegated child can inherit a non-default parent permission only when
-- auto-delegation is active, the role is not read-only, and the child
-- provider supports the parent's mode.
def childPermission (autoDelegate parentElevated supported readOnly : Bool) : Bool :=
  autoDelegate && parentElevated && supported && !readOnly

theorem read_only_child_never_elevated (a p s : Bool) :
    childPermission a p s true = false := by
  simp [childPermission]

theorem child_permission_iff : ∀ a p s r : Bool,
    childPermission a p s r = true ↔
      a = true ∧ p = true ∧ s = true ∧ r = false := by decide

-- Only equality of identifiers matters. None represents an empty ID.
-- Head numbers here are natural numbers, with no machine overflow.
structure Reservation where
  active : Option Nat
  thread : Nat
  epoch : Nat
  head : Nat
  project : Nat
  directory : Nat
  target : Nat
  permission : Nat
  plan : Bool
  prefixId : Nat

structure Completion where
  key : Option Nat
  thread : Nat
  epoch : Nat
  prior : Nat
  project : Nat
  directory : Nat
  target : Nat
  permission : Nat
  plan : Bool
  prefixId : Nat
  terminal : Bool

def ownsTurn (s : Reservation) (c : Completion) : Bool :=
  c.key.isSome && s.active == c.key && s.thread == c.thread &&
  s.epoch == c.epoch && s.head == c.prior + 1 && s.project == c.project &&
  s.directory == c.directory && s.target == c.target && s.permission == c.permission &&
  s.plan == c.plan && s.prefixId == c.prefixId

def canFinish (s : Reservation) (c : Completion) : Bool :=
  ownsTurn s c && c.terminal

theorem finish_iff (s : Reservation) (c : Completion) :
    canFinish s c = true ↔ c.key.isSome = true ∧ s.active = c.key ∧
      s.thread = c.thread ∧ s.epoch = c.epoch ∧ s.head = c.prior + 1 ∧
      s.project = c.project ∧ s.directory = c.directory ∧ s.target = c.target ∧
      s.permission = c.permission ∧ s.plan = c.plan ∧ s.prefixId = c.prefixId ∧ c.terminal = true := by
  simp [canFinish, ownsTurn, and_assoc]

def finish (s : Reservation) (c : Completion) : Reservation :=
  if canFinish s c then { s with active := none } else s

theorem rejected_unchanged (s : Reservation) (c : Completion)
    (h : canFinish s c = false) : finish s c = s := by
  simp [finish, h]

-- After a successful close, no late completion can consume the same
-- reservation, including a different turn with identical position.
theorem no_late_completion (s : Reservation) (c late : Completion)
    (h : canFinish s c = true) : canFinish (finish s c) late = false := by
  simp only [finish, h, ite_true]
  cases k : late.key <;> simp [canFinish, ownsTurn, k]

-- Charges are in newest-to-oldest order. The opening request has
-- already been reserved separately, so no skipped messages are allowed.
def historyCount : List Nat → Nat → Nat
  | [], _ => 0
  | n :: ns, b => if n ≤ b then historyCount ns (b - n) + 1 else 0

-- This single equivalence implies feasibility and maximality.
theorem history_count_iff (charges : List Nat) (budget k : Nat) :
    k ≤ historyCount charges budget ↔
      k ≤ charges.length ∧ (charges.take k).sum ≤ budget := by
  induction charges generalizing budget k with
  | nil => simp [historyCount]
  | cons n ns ih =>
    cases k with
    | zero => simp
    | succ k =>
      simp only [historyCount, List.length_cons, List.take_succ_cons, List.sum_cons]
      split
      · rw [Nat.succ_le_succ_iff, ih]
        omega
      · omega

-- The first element pays for the array field, later ones for a comma.
-- Growing the suffix may also remove a digit from the omission count.
def historyCharge (width framing oldDigits newDigits : Nat) : Nat :=
  width + framing + newDigits - oldDigits

theorem history_charge_iff (width framing oldDigits newDigits free : Nat)
    (separator : 0 < framing) (drop : oldDigits ≤ newDigits + 1) :
    width ≤ historyCharge width framing oldDigits newDigits ∧
    (historyCharge width framing oldDigits newDigits ≤ free ↔
      width + framing + newDigits ≤ free + oldDigits) := by
  unfold historyCharge
  omega

theorem history_no_gap (charges : List Nat) (budget k m : Nat)
    (inside : m ≤ charges.length) (more : k ≤ m)
    (full : budget < (charges.take k).sum) :
    budget < (charges.take m).sum := by
  have small := history_count_iff charges budget k
  have big := history_count_iff charges budget m
  omega

-- Inputs have already passed request validation. A persisted ID is seen
-- even if the acknowledgement was lost or the provider rejected it.
inductive Steering where
  | send | replay | conflict | stale | limit
  deriving DecidableEq, Repr

def steer (running seen same : Bool) (count used added : Nat) : Steering :=
  if !running then .stale
  else if seen then if same then .replay else .conflict
  else if count < 32 ∧ used + added ≤ 524288 then .send
  else .limit

theorem steer_send_iff (running seen same : Bool) (count used added : Nat) :
    steer running seen same count used added = .send ↔
      running = true ∧ seen = false ∧ count + 1 ≤ 32 ∧ used + added ≤ 524288 := by
  cases running <;> cases seen <;> cases same <;> simp [steer, Nat.lt_iff_add_one_le]

-- Once recorded, an ID cannot initiate a second send, even across a
-- change of running state or a request with a different body.
theorem steer_no_resend (running same : Bool) (count used added : Nat) :
    steer running true same count used added ≠ .send := by
  simp [steer_send_iff]

-- Count and byte limits apply only to new requests. Reading the delivery
-- status must still work at capacity.
theorem steer_replay (count used added : Nat) :
    steer true true true count used added = .replay := by rfl

-- Increasing any of the three resource costs cannot undo a rejection.
theorem steer_limit_monotone (count used added next size extra : Nat)
    (h : steer true false true count used added = .limit)
    (c : count ≤ next) (u : used ≤ size) (a : added ≤ extra) :
    steer true false true next size extra = .limit := by
  simp [steer] at h ⊢
  omega

-- Parallel worker path ownership over normalized non-empty path segments.
-- An owner covers a target iff the owner is a segment-wise prefix of target.
def pathCovers : List String → List String → Bool
  | [], _ => false
  | [x], y :: _ => x == y
  | x :: xs, y :: ys => (x == y) && pathCovers xs ys
  | _ :: _, [] => false

def pathsOverlap (a b : List String) : Bool :=
  pathCovers a b || pathCovers b a

theorem path_covers_refl : ∀ xs : List String, xs ≠ [] → pathCovers xs xs = true
  | [], h => absurd rfl h
  | [_], _ => by simp [pathCovers]
  | x :: y :: rest, _ => by
    simp only [pathCovers, beq_self_eq_true, Bool.true_and]
    exact path_covers_refl (y :: rest) (by simp)

theorem paths_overlap_symm (a b : List String) :
    pathsOverlap a b = pathsOverlap b a := by
  simp [pathsOverlap, Bool.or_comm]

theorem paths_overlap_refl (a : List String) (h : a ≠ []) :
    pathsOverlap a a = true := by
  simp [pathsOverlap, path_covers_refl a h]

-- Disjoint ownership sets cannot both cover the same file path.
theorem disjoint_owners_separate_file (a b f : List String)
    (ha : pathCovers a f = true) (hb : pathCovers b f = true) :
    pathsOverlap a b = true := by
  induction a generalizing b f with
  | nil => simp [pathCovers] at ha
  | cons x xs ih =>
    cases f with
    | nil => cases xs <;> simp [pathCovers] at ha
    | cons z zs =>
      cases b with
      | nil => simp [pathCovers] at hb
      | cons y ys =>
        cases xs with
        | nil =>
          simp only [pathCovers, beq_iff_eq] at ha
          cases ys with
          | nil =>
            simp only [pathCovers, beq_iff_eq] at hb
            subst ha; subst hb
            simp [pathsOverlap, pathCovers]
          | cons y2 ys2 =>
            simp only [pathCovers, Bool.and_eq_true, beq_iff_eq] at hb
            rcases hb with ⟨hy, _⟩
            subst ha; subst hy
            simp [pathsOverlap, pathCovers]
        | cons x2 xs2 =>
          simp only [pathCovers, Bool.and_eq_true, beq_iff_eq] at ha
          rcases ha with ⟨hx, ha'⟩
          cases ys with
          | nil =>
            simp only [pathCovers, beq_iff_eq] at hb
            subst hx; subst hb
            simp [pathsOverlap, pathCovers]
          | cons y2 ys2 =>
            simp only [pathCovers, Bool.and_eq_true, beq_iff_eq] at hb
            rcases hb with ⟨hy, hb'⟩
            subst hx; subst hy
            have hsub := ih (y2 :: ys2) zs ha' hb'
            simp only [pathsOverlap, Bool.or_eq_true] at hsub ⊢
            rcases hsub with h1 | h2
            · left; simp [pathCovers, h1]
            · right; simp [pathCovers, h2]

-- A CLI that fails with an internal error is started again only while no
-- message has been sent, because a later failure may follow a side effect.
def mayRestart (unsent internal limited : Bool) : Bool :=
  unsent && internal && !limited

theorem restart_only_unsent : ∀ u i l : Bool,
    mayRestart u i l = true → u = true := by decide

-- One entry per start: whether it failed in a way that allows another one.
def starts : Nat → List Bool → Nat
  | n + 1, true :: rest => starts n rest + 1
  | _, _ => 1

theorem starts_bounded (retries : Nat) (failed : List Bool) :
    starts retries failed ≤ retries + 1 := by
  induction retries generalizing failed with
  | zero => simp [starts]
  | succ n ih =>
    cases failed with
    | nil => simp [starts]
    | cons f rest =>
      cases f with
      | false => simp [starts]
      | true => simpa [starts] using ih rest

-- Waits in seconds while the connection stays lost. The turn is given up
-- when the next wait would end more than two hours after the first failure.
def waits : Nat → Nat → Nat → List Nat
  | 0, _, _ => []
  | fuel + 1, elapsed, delay =>
    if elapsed + delay > 7200 then []
    else delay :: waits fuel (elapsed + delay) (min (2 * delay) 300)

theorem waits_total (fuel elapsed delay : Nat) (h : elapsed ≤ 7200) :
    elapsed + (waits fuel elapsed delay).sum ≤ 7200 := by
  induction fuel generalizing elapsed delay with
  | zero => simpa [waits] using h
  | succ n ih =>
    simp only [waits]
    split
    · simpa using h
    · have := ih (elapsed + delay) (min (2 * delay) 300) (by omega)
      simp only [List.sum_cons]
      omega

theorem wait_bounded (fuel elapsed delay : Nat) (h : delay ≤ 300) :
    ∀ w ∈ waits fuel elapsed delay, w ≤ 300 := by
  induction fuel generalizing elapsed delay with
  | zero => simp [waits]
  | succ n ih =>
    simp only [waits]
    split
    · simp
    · intro w hw
      rcases List.mem_cons.mp hw with rfl | hw
      · exact h
      · exact ih _ _ (Nat.min_le_right _ _) w hw

-- The goal of a conversation. A draft comes from a model, and only the user
-- may replace a goal that they set or accepted. Text is an identifier here.
structure Goal where
  text : Option Nat
  auto : Bool
  cleared : Bool
  proposal : Option Nat
  revision : Nat
  deriving DecidableEq

def Goal.pin (s : Goal) (text : Option Nat) (auto : Bool) : Goal :=
  ⟨text, auto, text.isNone, none, s.revision + 1⟩

def Goal.propose (s : Goal) (text : Option Nat) : Goal :=
  { s with proposal := text, revision := s.revision + 1 }

-- An invalid draft is none. A change needs a reason, the first goal does not.
def Goal.draft (s : Goal) (text : Option Nat) (reason : Bool) : Goal :=
  if s.cleared || (s.proposal.isSome && !s.auto) || text.isNone then s
  else if s.text.isNone then s.pin text true
  else if s.text == text || !reason then s
  else if s.auto then s.pin text true
  else s.propose text

def Goal.resolve (s : Goal) (accept : Bool) (expected : Nat) : Goal :=
  if s.revision ≠ expected ∨ s.proposal = none then s
  else if accept then s.pin s.proposal false
  else s.propose none

theorem draft_keeps_user_goal (s : Goal) (text : Option Nat) (reason : Bool)
    (own : s.auto = false) (set : s.text.isSome = true) :
    (s.draft text reason).text = s.text ∧ (s.draft text reason).auto = false := by
  have some : s.text.isNone = false := by cases h : s.text <;> simp_all
  unfold Goal.draft
  split
  · exact ⟨rfl, own⟩
  · simp only [some, own, Bool.false_eq_true, ite_false]
    split <;> simp [Goal.propose, own]

theorem draft_keeps_cleared (s : Goal) (text : Option Nat) (reason : Bool)
    (h : s.cleared = true) : s.draft text reason = s := by
  simp [Goal.draft, h]

theorem draft_keeps_pending (s : Goal) (text : Option Nat) (reason : Bool)
    (own : s.auto = false) (h : s.proposal.isSome = true) :
    s.draft text reason = s := by
  simp [Goal.draft, own, h]

theorem stale_answer (s : Goal) (accept : Bool) (expected : Nat)
    (h : s.revision ≠ expected) : s.resolve accept expected = s := by
  simp [Goal.resolve, h]

-- Repeating an answer has no effect, because the first one moves the revision.
theorem answer_once (s : Goal) (accept again : Bool) (expected : Nat) :
    (s.resolve accept expected).resolve again expected =
      s.resolve accept expected := by
  by_cases h : s.revision ≠ expected ∨ s.proposal = none
  · simp [Goal.resolve, h]
  · apply stale_answer
    have same : s.revision = expected := by omega
    have open' : s.proposal ≠ none := fun e => h (Or.inr e)
    cases accept <;> simp [Goal.resolve, Goal.pin, Goal.propose, same, open']

-- Everything that can happen to a goal: drafts, answers and user edits.
inductive GoalEvent where
  | draft (text : Option Nat) (reason : Bool)
  | resolve (accept : Bool) (expected : Nat)
  | pin (text : Option Nat)

def Goal.apply (s : Goal) : GoalEvent → Goal
  | .draft text reason => s.draft text reason
  | .resolve accept expected => s.resolve accept expected
  | .pin text => s.pin text false

theorem revision_monotone (s : Goal) (e : GoalEvent) :
    s.revision ≤ (s.apply e).revision := by
  cases e with
  | draft text reason =>
    simp only [Goal.apply, Goal.draft]
    repeat' split
    all_goals simp [Goal.pin, Goal.propose]
  | resolve accept expected =>
    simp only [Goal.apply, Goal.resolve]
    repeat' split
    all_goals simp [Goal.pin, Goal.propose]
  | pin text => simp [Goal.apply, Goal.pin]

theorem trace_monotone (es : List GoalEvent) (s : Goal) :
    s.revision ≤ (es.foldl Goal.apply s).revision := by
  induction es generalizing s with
  | nil => exact Nat.le_refl _
  | cons e es ih => exact Nat.le_trans (revision_monotone s e) (ih _)

theorem answer_moves (s : Goal) (accept : Bool)
    (h : s.proposal.isSome = true) :
    s.revision < (s.resolve accept s.revision).revision := by
  have : s.proposal ≠ none := by intro e; simp [e] at h
  cases accept <;> simp [Goal.resolve, this, Goal.pin, Goal.propose]

-- An answer that took effect can never take effect again, whatever happens in
-- between, including another proposal.
theorem no_late_answer (s : Goal) (accept again : Bool) (es : List GoalEvent)
    (h : s.proposal.isSome = true) :
    let now := es.foldl Goal.apply (s.resolve accept s.revision)
    now.resolve again s.revision = now := by
  apply stale_answer
  have := answer_moves s accept h
  have := trace_monotone es (s.resolve accept s.revision)
  omega

-- A note that the user wrote or imported is protected from agents. Undo
-- belongs to the user. A retired note is merged into the one being written.
def mayWriteNote (present byAgent agentWrites : Bool) : Bool :=
  !agentWrites || !present || byAgent

def mayRetireNote (present byAgent : Bool) : Bool := present && byAgent

theorem user_note_protected : mayWriteNote true false true = false ∧
    mayRetireNote true false = false := by decide

-- The tools of a run stop working with it. A digest alone grants nothing.
def grantValid (sameRun secret running enabled digest : Bool) : Bool :=
  sameRun && secret && running && enabled && digest

theorem grant_valid_iff : ∀ s k r e d : Bool, grantValid s k r e d = true ↔
    s = true ∧ k = true ∧ r = true ∧ e = true ∧ d = true := by decide

-- A plan and a read-only run start without any way to gain access.
def mayLaunch (plan readOnly elevated tools : Bool) : Bool :=
  if plan || readOnly then !(plan && readOnly) && !elevated && !tools else true

theorem restricted_launch : ∀ p r e t : Bool, mayLaunch p r e t = true →
    p = true ∨ r = true → e = false ∧ t = false := by decide

-- A tool of a connected service. The service declares at the time of the call
-- whether the tool only reads. Anything else needs an answer from the user.
inductive ServiceCall where
  | declined | done | unclear
  deriving DecidableEq, Repr

def serviceCall (reads confirmed replied : Bool) : ServiceCall :=
  if !reads && !confirmed then .declined
  else if replied then .done
  else .unclear

theorem service_write_confirmed : ∀ r c a : Bool,
    serviceCall r c a ≠ .declined ↔ r = true ∨ c = true := by decide

-- A sent call without a reply is never reported as not run.
theorem service_unclear_iff : ∀ r c a : Bool,
    serviceCall r c a = .unclear ↔ (r = true ∨ c = true) ∧ a = false := by decide

inductive Mode where
  | default | acceptEdits | workspaceWrite | auto | bypass
  deriving DecidableEq, Repr

def Mode.rank : Mode → Nat
  | .default => 0
  | .acceptEdits | .workspaceWrite => 1
  | .auto => 2
  | .bypass => 3

-- An administrator's ceiling. A request above it is refused, not lowered.
def withinCeiling (requested : Mode) : Option Mode → Bool
  | none => true
  | some ceiling => requested.rank ≤ ceiling.rank

theorem ceiling_holds (requested ceiling : Mode)
    (h : withinCeiling requested (some ceiling) = true) :
    requested.rank ≤ ceiling.rank := by
  simpa [withinCeiling] using h

theorem bypass_needs_bypass (ceiling : Mode)
    (h : withinCeiling .bypass (some ceiling) = true) : ceiling = .bypass := by
  cases ceiling <;> simp_all [withinCeiling, Mode.rank]

-- A locked mode is a ceiling too, so that plan mode and read-only work can
-- still use less. The stricter of the two applies.
def topMode : Option Mode → Option Mode → Option Mode
  | none, locked => locked
  | limit, none => limit
  | some limit, some locked => some (if limit.rank ≤ locked.rank then limit else locked)

theorem topMode_exact (requested : Mode) (limit locked : Option Mode) :
    withinCeiling requested (topMode limit locked) =
      (withinCeiling requested limit && withinCeiling requested locked) := by
  cases requested <;> rcases limit with _ | limit <;> rcases locked with _ | locked <;>
    try cases limit <;> try cases locked
  all_goals try cases locked
  all_goals decide

-- Every turn passes this rule when it is accepted, whether the user, a queue,
-- a schedule or another agent asked for it. A locked provider or model must be
-- the locked one.
def mayRun (allowed providerLocked sameProvider modelLocked sameModel within : Bool) : Bool :=
  allowed && (!providerLocked || sameProvider) && (!modelLocked || sameModel) && within

theorem mayRun_exact (allowed providerLocked sameProvider modelLocked sameModel : Bool)
    (requested : Mode) (limit locked : Option Mode) :
    mayRun allowed providerLocked sameProvider modelLocked sameModel
        (withinCeiling requested (topMode limit locked)) = true ↔
      allowed = true ∧ (providerLocked = true → sameProvider = true) ∧
      (modelLocked = true → sameModel = true) ∧
      withinCeiling requested limit = true ∧ withinCeiling requested locked = true := by
  rw [topMode_exact]
  cases allowed <;> cases providerLocked <;> cases sameProvider <;> cases modelLocked <;>
    cases sameModel <;> simp [mayRun]

-- Cleaning up after a child that is not running. The result says whether its
-- worktree and its branch are deleted.
def prune (clean merged force : Bool) : Bool × Bool :=
  let worktree := force || clean && merged
  (worktree, worktree && merged)

theorem prune_keeps_commits (clean force : Bool) : (prune clean false force).2 = false := by
  cases clean <;> cases force <;> decide

theorem prune_keeps_work (clean merged : Bool) (h : (prune clean merged false).1 = true) :
    clean = true ∧ merged = true := by
  cases clean <;> cases merged <;> simp_all [prune]

inductive Level where
  | readOnly | standard | full
  deriving DecidableEq, Repr

inductive Scope where
  | read | write | files | full
  deriving DecidableEq, Repr

def Level.allows : Level → Scope → Bool
  | .readOnly, s => s == .read
  | .standard, s => s == .read || s == .write
  | .full, _ => true

-- The mode of a thread that is used across a link, or none for no runs.
def Level.cap : Level → Mode → Option Mode
  | .readOnly, _ => none
  | .standard, .bypass => some .auto
  | _, m => some m

theorem cap_never_raises (l : Level) (m r : Mode) (h : l.cap m = some r) :
    r.rank ≤ m.rank := by
  cases l <;> cases m <;> simp [Level.cap] at h <;> subst h <;> decide

theorem bypass_needs_full_link (l : Level) (m : Mode)
    (h : l.cap m = some .bypass) : l = .full ∧ m = .bypass := by
  cases l <;> cases m <;> simp_all [Level.cap]

theorem read_only_link (s : Scope) (h : Level.readOnly.allows s = true) :
    s = .read := by
  cases s <;> simp_all [Level.allows]

-- Requests of a generic ACP agent. Inside means below the workspace after
-- resolving "..", which cannot see symbolic links. No turn uses this rule yet.
inductive Action where
  | read | search | edit | command | network
  deriving DecidableEq, Repr

def allowsAction (mode : Mode) (action : Action) (inside : Bool) : Bool :=
  action == .read || action == .search || mode == .auto || mode == .bypass ||
  mode == .acceptEdits && action == .edit && inside

theorem edit_outside_asks (mode : Mode) (h : mode.rank ≤ 1) :
    allowsAction mode .edit false = false := by
  cases mode <;> simp_all [allowsAction, Mode.rank]

theorem command_asks (mode : Mode) (inside : Bool) (h : mode.rank ≤ 1) :
    allowsAction mode .command inside = false := by
  cases mode <;> cases inside <;> simp_all [allowsAction, Mode.rank]

-- A failed check of a pull request goes to the owner only for the commit and
-- the branch that hive has verified, and a limited number of times.
def mayRepair (complete sameBranch failing : Bool) (attempts limit : Nat) : Bool :=
  complete && sameBranch && failing && attempts < limit

def repairs (limit : Nat) : Nat → List Bool → Nat
  | n, [] => n
  | n, failing :: rest =>
    repairs limit (if mayRepair true true failing n limit then n + 1 else n) rest

theorem repairs_bounded (limit n : Nat) (failing : List Bool) (h : n ≤ limit) :
    repairs limit n failing ≤ limit := by
  induction failing generalizing n with
  | nil => exact h
  | cons f rest ih =>
    simp only [repairs]
    apply ih
    split
    · rename_i m
      simp [mayRepair] at m
      omega
    · exact h

-- A delegated task moves to the next model only when the first one is not
-- available. Any other failure is reported, because the work may have run.
inductive Failure where
  | none | unavailable | limit | other
  deriving DecidableEq, Repr

def fallsBack (failure : Failure) (completed limited : Bool) : Bool :=
  match failure with
  | .unavailable | .limit => true
  | .other => false
  | .none => !completed && limited

theorem no_fallback_after_success (limited : Bool) :
    fallsBack .none true limited = false := by simp [fallsBack]

theorem no_fallback_after_error (completed limited : Bool) :
    fallsBack .other completed limited = false := by rfl

-- A paused account opens early only after a newer reading that shows room.
-- Low is none without a reading of the windows. Times are observation times.
def recovered (paused account windows : Nat) (allowed low : Option Bool) : Bool :=
  if paused < account ∧ windows ≤ account ∧ allowed.isSome then allowed == some true
  else windows > paused && low == some true

theorem recovery_is_newer (paused account windows : Nat) (allowed low : Option Bool)
    (h : recovered paused account windows allowed low = true) :
    paused < max account windows := by
  unfold recovered at h
  split at h
  · omega
  · simp at h
    omega

-- A translation takes the place of lines lo to hi of the transcript.
def replaceLines (xs new : List Nat) (lo hi : Nat) : List Nat :=
  xs.take lo ++ new ++ xs.drop hi

theorem replace_keeps_before (xs new : List Nat) (lo hi i : Nat)
    (h : i < lo) (size : lo ≤ xs.length) :
    (replaceLines xs new lo hi)[i]? = xs[i]? := by
  have : i < (xs.take lo).length := by simp; omega
  simp [replaceLines, List.append_assoc, List.getElem?_append_left this, h]

theorem replace_keeps_after (xs new : List Nat) (lo hi i : Nat)
    (size : lo ≤ xs.length) :
    (replaceLines xs new lo hi)[lo + new.length + i]? = xs[hi + i]? := by
  have : (xs.take lo ++ new).length = lo + new.length := by simp; omega
  rw [replaceLines, List.getElem?_append_right (by omega), this]
  simp

-- The history always changes. The screen changes only where hive knows which
-- rows it shows, and otherwise keeps the original.
def mayRepaint (located viewClosed unmoved visible : Bool) : Bool :=
  located && viewClosed && unmoved && visible

theorem repaint_iff : ∀ l v u o : Bool, mayRepaint l v u o = true ↔
    l = true ∧ v = true ∧ u = true ∧ o = true := by decide

-- The journal keeps a receipt for each key, so a repeated request finds the
-- turn of the first one and starts none.
def startOnce {α : Type} [DecidableEq α] (started : List α) (key : α) : List α :=
  if key ∈ started then started else key :: started

theorem start_once {α : Type} [DecidableEq α] (started : List α) (key : α)
    (h : started.Nodup) : (startOnce started key).Nodup := by
  unfold startOnce
  split
  · exact h
  · rename_i new; exact List.nodup_cons.mpr ⟨new, h⟩

-- A run of a workflow, whose steps stay the same while it goes on. Work is an
-- agent or a command. Tries counts the saved attempts of the current step.
inductive StageKind where
  | work | approval
  deriving DecidableEq, Repr

inductive OnFailure where
  | fail | pause | skip
  deriving DecidableEq, Repr

structure Stage where
  kind : StageKind
  retries : Nat
  onFailure : OnFailure

inductive FlowState where
  | pending | running | waiting | paused | completed | failed | cancelled
  deriving DecidableEq, Repr

structure Flow where
  state : FlowState
  pos : Nat
  tries : Nat
  deriving DecidableEq, Repr

inductive FlowEvent where
  | result (stage : Nat) (ok : Bool) | answer (approved : Bool)
  | pause | resume | cancel | fail
  deriving DecidableEq, Repr

def FlowState.finished : FlowState → Bool
  | .completed | .failed | .cancelled => true
  | _ => false

def FlowState.active : FlowState → Bool
  | .pending | .running => true
  | _ => false

def land (stages : List Stage) (pos : Nat) (go : FlowState) : Flow :=
  match stages[pos]? with
  | none => ⟨.completed, pos, 0⟩
  | some s => ⟨if s.kind = .approval then .waiting else go, pos, 0⟩

def Flow.apply (stages : List Stage) (f : Flow) : FlowEvent → Flow
  | .result stage ok =>
    match stages[f.pos]? with
    | none => f
    | some s =>
      if !f.state.active || stage != f.pos || s.kind = .approval then f
      else if ok then land stages (f.pos + 1) .running
      else if f.tries < s.retries then ⟨.running, f.pos, f.tries + 1⟩
      else match s.onFailure with
        | .fail => ⟨.failed, f.pos, f.tries + 1⟩
        | .pause => ⟨.paused, f.pos, f.tries + 1⟩
        | .skip => land stages (f.pos + 1) .running
  | .answer approved =>
    if f.state != .waiting then f
    else if approved then land stages (f.pos + 1) .running
    else ⟨.failed, f.pos, f.tries + 1⟩
  | .pause => if f.state.active then { f with state := .paused } else f
  | .resume => if f.state = .paused then { f with state := .running } else f
  | .cancel => if f.state.finished then f else { f with state := .cancelled }
  | .fail => if f.state = .running then { f with state := .failed } else f

inductive NextStep where
  | execute | wait | done | stopped
  deriving DecidableEq, Repr

def Flow.next (f : Flow) : NextStep :=
  match f.state with
  | .pending | .running => .execute
  | .waiting => .wait
  | .completed => .done
  | _ => .stopped

def startFlow (stages : List Stage) : Flow := land stages 0 .pending

theorem finished_run_stays (stages : List Stage) (f : Flow) (e : FlowEvent)
    (h : f.state.finished = true) : f.apply stages e = f := by
  rcases f with ⟨s, pos, tries⟩
  cases s <;> simp [FlowState.finished] at h <;> cases e <;>
    simp [Flow.apply, FlowState.active, FlowState.finished] <;> split <;> rfl

-- A result counts only for the step the run is on.
theorem late_result (stages : List Stage) (f : Flow) (stage : Nat) (ok : Bool)
    (h : stage ≠ f.pos) : f.apply stages (.result stage ok) = f := by
  simp only [Flow.apply]
  split <;> simp [h]

-- A run that can execute something is on a work step, so an approval step is
-- never executed. A paused run is there too, and a waiting one is not.
def Flow.sound (stages : List Stage) (f : Flow) : Prop :=
  match f.state with
  | .pending | .running | .paused => (stages[f.pos]?.map Stage.kind) = some .work
  | .waiting => (stages[f.pos]?.map Stage.kind) = some .approval
  | _ => True

theorem land_sound (stages : List Stage) (pos : Nat) (go : FlowState)
    (h : go.active = true) : (land stages pos go).sound stages := by
  unfold land
  split
  · simp [Flow.sound]
  · rename_i s hs
    cases k : s.kind <;> cases go <;>
      simp_all [Flow.sound, FlowState.active]

theorem apply_sound (stages : List Stage) (f : Flow) (e : FlowEvent)
    (h : f.sound stages) : (f.apply stages e).sound stages := by
  have go := land_sound stages (f.pos + 1) .running rfl
  rcases f with ⟨state, pos, tries⟩
  cases e with
  | result stage ok =>
    simp only [Flow.apply]
    split
    · exact h
    · rename_i s hs
      split
      · exact h
      · rename_i c
        simp at c
        have w : s.kind = .work := by cases k : s.kind <;> simp_all
        repeat' split
        all_goals first | exact go | simp_all [Flow.sound]
  | answer approved =>
    simp only [Flow.apply]
    repeat' split
    all_goals first | exact h | exact go | simp [Flow.sound]
  | pause | resume | cancel | fail =>
    clear go
    cases state <;> simp_all [Flow.apply, Flow.sound, FlowState.active, FlowState.finished]

theorem run_sound (stages : List Stage) (es : List FlowEvent) :
    (es.foldl (Flow.apply stages) (startFlow stages)).sound stages := by
  suffices ∀ f : Flow, f.sound stages → (es.foldl (Flow.apply stages) f).sound stages from
    this _ (land_sound stages 0 .pending rfl)
  induction es with
  | nil => exact fun _ h => h
  | cons e es ih => exact fun f h => ih _ (apply_sound stages f e h)

-- A run moves by one step at a time, and past an approval step only with an
-- approving answer.
theorem one_step (stages : List Stage) (f : Flow) (e : FlowEvent) :
    (f.apply stages e).pos = f.pos ∨ (f.apply stages e).pos = f.pos + 1 ∧
      ((stages[f.pos]?.map Stage.kind) = some .approval → e = .answer true) := by
  have go : (land stages (f.pos + 1) .running).pos = f.pos + 1 := by
    unfold land; split <;> rfl
  cases e with
  | result stage ok =>
    simp only [Flow.apply]
    split
    · exact .inl rfl
    · rename_i s hs
      split
      · exact .inl rfl
      · rename_i c
        simp at c
        repeat' split
        all_goals first | exact .inl rfl | exact .inr ⟨go, by simp [hs, c]⟩
  | answer approved =>
    simp only [Flow.apply]
    repeat' split
    all_goals first | exact .inl rfl | skip
    rename_i a
    exact .inr ⟨go, fun _ => by simp [a]⟩
  | pause | resume | cancel | fail =>
    simp only [Flow.apply]
    split <;> exact .inl rfl

theorem only_work_executes (stages : List Stage) (f : Flow) (h : f.sound stages)
    (x : f.next = .execute) : (stages[f.pos]?.map Stage.kind) = some .work := by
  cases s : f.state <;> simp_all [Flow.next, Flow.sound]

def gates (stages : List Stage) (n : Nat) : Nat :=
  (stages.take n).countP (·.kind == .approval)

-- There are at least as many approving answers as approval steps behind a run.
theorem no_gate_skipped (stages : List Stage) (es : List FlowEvent) :
    gates stages (es.foldl (Flow.apply stages) (startFlow stages)).pos ≤
      es.count (.answer true) := by
  suffices ∀ f : Flow, f.sound stages →
      gates stages (es.foldl (Flow.apply stages) f).pos ≤
        gates stages f.pos + es.count (.answer true) by
    have h := this _ (land_sound stages 0 .pending rfl)
    have zero : (land stages 0 .pending).pos = 0 := by unfold land; split <;> rfl
    simpa [startFlow, zero, gates] using h
  induction es with
  | nil => intro f _; simp
  | cons e es ih =>
    intro f h
    have rest := ih _ (apply_sound stages f e h)
    have next : gates stages (f.apply stages e).pos ≤
        gates stages f.pos + if e = .answer true then 1 else 0 := by
      rcases one_step stages f e with same | ⟨moved, gate⟩
      · rw [same]; omega
      · rw [moved, gates, gates, List.take_add_one, List.countP_append]
        cases s : stages[f.pos]? with
        | none => simp
        | some s' =>
          cases k : s'.kind with
          | work => simp [k]
          | approval => simp [k, gate (by simp [s, k])]
    simp only [List.foldl_cons, List.count_cons]
    by_cases a : e = .answer true <;> simp_all <;> omega

-- Without a person who resumes the run, a step is executed once more than it
-- has retries.
theorem tries_bounded (stages : List Stage) (es : List FlowEvent)
    (h : FlowEvent.resume ∉ es) :
    let f := es.foldl (Flow.apply stages) (startFlow stages)
    f.state.active = true → ∀ s, stages[f.pos]? = some s → f.tries ≤ s.retries := by
  have fresh : ∀ pos go, (land stages pos go).tries = 0 := by
    intro pos go; unfold land; split <;> rfl
  suffices ∀ f : Flow, (f.state.active = true → ∀ s, stages[f.pos]? = some s → f.tries ≤ s.retries) →
      let g := es.foldl (Flow.apply stages) f
      g.state.active = true → ∀ s, stages[g.pos]? = some s → g.tries ≤ s.retries from
    this _ fun _ _ _ => by simp [startFlow, fresh]
  induction es with
  | nil => exact fun _ h => h
  | cons e es ih =>
    intro f inv
    refine ih (fun m => h (List.mem_cons_of_mem _ m)) _ ?_
    rcases f with ⟨state, pos, tries⟩
    cases e with
    | resume => simp at h
    | result stage ok =>
      simp only [Flow.apply]
      split
      · exact inv
      · rename_i s hs
        repeat' split
        all_goals first
          | exact inv
          | (intro _ _ _; simp only [fresh]; omega)
          | (intro _ s' hs'; simp only [hs, Option.some.injEq] at hs'; subst hs'; simp only; omega)
          | (intro o; simp [FlowState.active] at o)
    | answer approved =>
      simp only [Flow.apply]
      repeat' split
      all_goals first
        | exact inv
        | (intro _ _ _; simp only [fresh]; omega)
        | (intro o; simp [FlowState.active] at o)
    | pause | cancel | fail =>
      cases state <;> simp_all [Flow.apply, FlowState.active, FlowState.finished]

-- Several processes can find the same run to continue, and any of them can
-- die. A process claims the run and executes its steps. While another one has
-- the run, it looks from time to time and claims it again. Work names the step
-- and the attempt. The result of repeated work may differ here, as it does for
-- a code step. The journal keeps the first result of a turn.
inductive Driver where
  | away | look | claim | hold | work (stage attempt : Nat)
  deriving DecidableEq, Repr

structure Drive where
  flow : Flow
  turns : List (Nat × Nat) -- the attempts for which a turn was started
  holder : Option Nat
  driver : Nat → Driver

def Drive.set (d : Drive) (p : Nat) (x : Driver) : Drive :=
  { d with driver := fun q => if q = p then x else d.driver q }

inductive DriveEvent where
  | change (p : Nat) (e : FlowEvent) -- somebody answers, pauses, resumes or cancels
  | wake (p : Nat)                   -- a new run, or a restarted server
  | move (p : Nat) (ok : Option Bool) -- none if the result cannot be saved
  | crash (p : Nat)

def FlowEvent.byUser : FlowEvent → Bool
  | .result _ _ | .fail => false
  | _ => true

def Drive.wake (d : Drive) (p : Nat) : Drive :=
  if d.driver p = .away then d.set p .claim else d

def Drive.move (stages : List Stage) (d : Drive) (p : Nat) (ok : Option Bool) : Drive :=
  match d.driver p with
  | .away => d
  | .look => d.set p (if d.flow.state.active then .claim else .away)
  | .claim => if d.holder = none then { d with holder := some p }.set p .hold else d.set p .look
  | .hold =>
    if d.flow.state.active then
      { d with flow := { d.flow with state := .running }
               turns := startOnce d.turns (d.flow.pos, d.flow.tries) }.set p
        (.work d.flow.pos d.flow.tries)
    else { d with holder := none }.set p .away
  | .work stage _ =>
    let e := match ok with | some ok => FlowEvent.result stage ok | none => .fail
    { d with flow := d.flow.apply stages e }.set p .hold

def Drive.apply (stages : List Stage) (d : Drive) : DriveEvent → Drive
  | .change p e => -- a refused change leaves the run to others
    if e.byUser = true ∧ d.flow.apply stages e ≠ d.flow then
      { d with flow := d.flow.apply stages e }.wake p
    else d
  | .wake p => d.wake p
  | .move p ok => d.move stages p ok
  | .crash p => { d with holder := if d.holder = some p then none else d.holder }.set p .away

def Driver.holds : Driver → Bool
  | .hold | .work _ _ => true
  | _ => false

def upTo (k now : Nat × Nat) : Prop := k.1 < now.1 ∨ k.1 = now.1 ∧ k.2 ≤ now.2

structure Drive.sound (d : Drive) : Prop where
  held : ∀ p, (d.driver p).holds = true ↔ d.holder = some p
  current : ∀ p s t, d.driver p = .work s t →
    d.flow.pos = s ∧ d.flow.tries = t ∧ d.flow.state ≠ .waiting ∧ d.flow.state ≠ .pending
  begun : ∀ k ∈ d.turns, upTo k (d.flow.pos, d.flow.tries)
  once : d.turns.Nodup

theorem land_pos (stages : List Stage) (pos : Nat) (go : FlowState) :
    (land stages pos go).pos = pos ∧ (land stages pos go).tries = 0 := by
  unfold land; split <;> exact ⟨rfl, rfl⟩

-- Saved attempts never come back.
theorem apply_forward (stages : List Stage) (f : Flow) (e : FlowEvent) :
    upTo (f.pos, f.tries) ((f.apply stages e).pos, (f.apply stages e).tries) := by
  have go := land_pos stages (f.pos + 1) .running
  cases e <;> simp only [Flow.apply] <;> repeat' split
  all_goals simp [upTo, go]

theorem user_keeps_work (stages : List Stage) (f : Flow) (e : FlowEvent)
    (user : e.byUser = true) (w : f.state ≠ .waiting) (p : f.state ≠ .pending) :
    let g := f.apply stages e
    g.pos = f.pos ∧ g.tries = f.tries ∧ g.state ≠ .waiting ∧ g.state ≠ .pending := by
  rcases f with ⟨state, pos, tries⟩
  cases e <;> simp [FlowEvent.byUser] at user <;> cases state <;>
    simp_all [Flow.apply, FlowState.active, FlowState.finished]

theorem upTo_trans {a b c : Nat × Nat} (x : upTo a b) (y : upTo b c) : upTo a c := by
  simp only [upTo] at *; omega

theorem wake_drive_sound (d : Drive) (p : Nat) (h : d.sound) : (d.wake p).sound := by
  unfold Drive.wake
  split
  · rename_i a
    refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
    · have := h.held q
      by_cases e : q = p
      · subst e; simp [Drive.set, Driver.holds, a] at this ⊢; exact this
      · simpa [Drive.set, e] using this
    · by_cases e : q = p
      · simp [Drive.set, e]
      · simpa [Drive.set, e] using h.current q s t
  · exact h

theorem drive_sound (stages : List Stage) (d : Drive) (e : DriveEvent) (h : d.sound) :
    (d.apply stages e).sound := by
  cases e with
  | wake p => exact wake_drive_sound d p h
  | change p e =>
    simp only [Drive.apply]
    split
    · rename_i user
      refine wake_drive_sound _ p ⟨h.held, fun q s t w => ?_, fun k m => ?_, h.once⟩
      · have c := h.current q s t w
        have := user_keeps_work stages d.flow e user.1 c.2.2.1 c.2.2.2
        exact ⟨this.1.trans c.1, this.2.1.trans c.2.1, this.2.2⟩
      · exact upTo_trans (h.begun k m) (apply_forward stages d.flow e)
    · exact h
  | crash p =>
    refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
    · have := h.held q
      by_cases e : q = p
      · subst e
        by_cases o : d.holder = some q <;> simp [Drive.apply, Drive.set, Driver.holds, o]
      · by_cases o : d.holder = some p
        · have ne : ¬ p = q := fun x => e x.symm
          simp [o, ne] at this
          simp [Drive.apply, Drive.set, e, o, this]
        · simpa [Drive.apply, Drive.set, e, o] using this
    · by_cases e : q = p
      · simp [Drive.apply, Drive.set, e]
      · simpa [Drive.apply, Drive.set, e] using h.current q s t
  | move p ok =>
    have mine := h.held p
    simp only [Drive.apply, Drive.move]
    split
    · exact h
    · rename_i a
      refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
      · have := h.held q
        by_cases e : q = p
        · subst e
          simp only [a, Driver.holds, Bool.false_eq_true, false_iff] at this
          by_cases o : d.flow.state.active <;> simp [Drive.set, Driver.holds, o, this]
        · simpa [Drive.set, e] using this
      · by_cases e : q = p
        · by_cases o : d.flow.state.active <;> simp [Drive.set, e, o]
        · simpa [Drive.set, e] using h.current q s t
    · rename_i a
      split
      · rename_i free
        refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
        · have := h.held q
          by_cases e : q = p
          · simp [Drive.set, Driver.holds, e]
          · have ne : ¬ p = q := fun x => e x.symm
            simp [free] at this
            simp [Drive.set, e, ne, this]
        · by_cases e : q = p
          · simp [Drive.set, e]
          · simpa [Drive.set, e] using h.current q s t
      · refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
        · have := h.held q
          by_cases e : q = p
          · subst e; simp [Drive.set, Driver.holds, a] at this ⊢; exact this
          · simpa [Drive.set, e] using this
        · by_cases e : q = p
          · simp [Drive.set, e]
          · simpa [Drive.set, e] using h.current q s t
    · rename_i a
      simp only [a, Driver.holds, true_iff] at mine
      have alone : ∀ q, q ≠ p → (d.driver q).holds = false := by
        intro q ne
        have := h.held q
        rw [mine] at this
        cases x : (d.driver q).holds with
        | false => rfl
        | true => simp [x] at this; exact absurd this.symm ne
      split
      · refine ⟨fun q => ?_, fun q s t => ?_, fun k m => ?_, ?_⟩
        · by_cases e : q = p
          · simp [Drive.set, Driver.holds, e, mine]
          · simpa [Drive.set, e] using h.held q
        · by_cases e : q = p
          · simp only [Drive.set, e, ite_true, Driver.work.injEq]
            rintro ⟨rfl, rfl⟩; simp
          · intro w
            simp only [Drive.set, e, ite_false] at w
            have := alone q e
            simp [w, Driver.holds] at this
        · simp only [Drive.set, startOnce] at m ⊢
          split at m
          · exact h.begun k m
          · rcases List.mem_cons.mp m with rfl | m
            · simp [upTo]
            · exact h.begun k m
        · exact start_once _ _ h.once
      · refine ⟨fun q => ?_, fun q s t => ?_, h.begun, h.once⟩
        · by_cases e : q = p
          · simp [Drive.set, Driver.holds, e]
          · simp [Drive.set, e, alone q e]
        · by_cases e : q = p
          · simp [Drive.set, e]
          · simpa [Drive.set, e] using h.current q s t
    · rename_i stage n a
      simp only [a, Driver.holds, true_iff] at mine
      refine ⟨fun q => ?_, fun q s t => ?_, fun k m => ?_, h.once⟩
      · by_cases e : q = p
        · simp [Drive.set, Driver.holds, e, mine]
        · simpa [Drive.set, e] using h.held q
      · by_cases e : q = p
        · simp [Drive.set, e]
        · intro w
          simp only [Drive.set, e, ite_false] at w
          have := h.held q
          rw [mine, w] at this
          simp [Driver.holds] at this
          exact absurd this.symm e
      · exact upTo_trans (h.begun k m) (apply_forward stages d.flow _)

def startDrive (stages : List Stage) : Drive := ⟨startFlow stages, [], none, fun _ => .away⟩

theorem trace_drive_sound (stages : List Stage) (es : List DriveEvent) :
    (es.foldl (Drive.apply stages) (startDrive stages)).sound := by
  suffices ∀ d : Drive, d.sound → (es.foldl (Drive.apply stages) d).sound from
    this _ ⟨by simp [startDrive, Driver.holds], by simp [startDrive], by simp [startDrive],
      by simp [startDrive]⟩
  induction es with
  | nil => exact fun _ h => h
  | cons e es ih => exact fun d h => ih _ (drive_sound stages d e h)

-- Whatever the processes do and whenever they die, at most one executes a
-- step, and the result it saves belongs to the attempt that the run is on.
theorem one_worker (stages : List Stage) (es : List DriveEvent) (p q s t s' t' : Nat) :
    let d := es.foldl (Drive.apply stages) (startDrive stages)
    d.driver p = .work s t → d.driver q = .work s' t' →
      p = q ∧ (d.flow.pos, d.flow.tries) = (s, t) := by
  intro d a b
  have h := trace_drive_sound stages es
  have x := (h.held p).mp (by rw [show _ = _ from a]; rfl)
  have y := (h.held q).mp (by rw [show _ = _ from b]; rfl)
  have c := h.current p s t a
  exact ⟨by simpa [x] using y, by simp [d, c.1, c.2.1]⟩

-- No attempt starts two turns, and only the turn of the current attempt can
-- lack a saved result.
theorem one_turn (stages : List Stage) (es : List DriveEvent) :
    let d := es.foldl (Drive.apply stages) (startDrive stages)
    d.turns.Nodup ∧ ∀ k ∈ d.turns, upTo k (d.flow.pos, d.flow.tries) :=
  have h := trace_drive_sound stages es
  ⟨h.once, h.begun⟩

-- Whoever starts, answers, resumes or recovers a run stays with it until it
-- needs nobody, whatever becomes of the other processes.
theorem not_forgotten (stages : List Stage) (d : Drive) (e : DriveEvent) (p : Nat)
    (here : d.driver p ≠ .away) (alive : e ≠ .crash p) :
    let g := d.apply stages e
    g.driver p ≠ .away ∨ g.flow.state.active = false := by
  have wake : ∀ (d : Drive) q, d.driver p ≠ .away → (d.wake q).driver p ≠ .away := by
    intro d q h
    unfold Drive.wake
    split
    · by_cases x : p = q <;> simp [Drive.set, x]
      simpa [x] using h
    · exact h
  cases e with
  | wake q => exact .inl (wake d q here)
  | change q e =>
    simp only [Drive.apply]
    split
    · exact .inl (wake _ q here)
    · exact .inl here
  | crash q =>
    have : p ≠ q := fun x => alive (by rw [x])
    exact .inl (by simpa [Drive.apply, Drive.set, this] using here)
  | move q ok =>
    by_cases x : p = q
    · subst x
      simp only [Drive.apply, Drive.move]
      repeat' split
      all_goals simp_all [Drive.set]
    · left
      simp only [Drive.apply, Drive.move]
      repeat' split
      all_goals simpa [Drive.set, x] using here

theorem change_wakes (stages : List Stage) (d : Drive) (p : Nat) (e : FlowEvent)
    (user : e.byUser = true) (new : d.flow.apply stages e ≠ d.flow) :
    (d.apply stages (.change p e)).driver p ≠ .away := by
  simp only [Drive.apply, user, new, ne_eq, not_false_eq_true, and_self, ite_true, Drive.wake]
  split <;> simp_all [Drive.set]

-- With three moves of its own it goes on with a run that nobody has.
theorem takes_over (stages : List Stage) (d : Drive) (p : Nat) (free : d.holder = none)
    (need : d.flow.state.active = true) (here : d.driver p = .look) (ok : Option Bool) :
    ([.move p ok, .move p ok, .move p ok].foldl (Drive.apply stages) d).driver p =
      .work d.flow.pos d.flow.tries := by
  simp [Drive.apply, Drive.move, Drive.set, here, free, need]

-- Starts of a workflow. Each entry is a start or the end of an active run.
def mayStartRun (limit active : Nat) : Bool := active < max limit 1

def activeRuns (limit : Nat) : Nat → List Bool → Nat
  | n, [] => n
  | n, start :: rest =>
    activeRuns limit (if start then if mayStartRun limit n then n + 1 else n else n - 1) rest

theorem active_runs_bounded (limit n : Nat) (es : List Bool) (h : n ≤ max limit 1) :
    activeRuns limit n es ≤ max limit 1 := by
  induction es generalizing n with
  | nil => exact h
  | cons e rest ih =>
    simp only [activeRuns]
    apply ih
    repeat' split
    · rename_i m; simp [mayStartRun] at m; omega
    · exact h
    · omega

-- The answers that hive gives for the user in persistent mode.
inductive Verdict where
  | allow | escalate | deny
  deriving DecidableEq, Repr

-- What hive has found in the operation and in what the user said. Named means
-- that words such as "rm -rf" may only be the name or the content of a file.
structure Facts where
  reads : Bool
  secret : Bool
  banned : Bool
  readOnly : Bool
  critical : Bool
  named : Bool
  risky : Bool
  doubt : Bool
  edits : Bool
  registered : Bool

def judge (f : Facts) : Verdict :=
  if f.reads && !f.secret then .allow
  else if f.banned || f.readOnly then .deny
  else if f.critical || f.secret then if f.named then .escalate else .deny
  else if f.risky || f.doubt then .escalate
  else if f.edits || f.registered then .allow
  else .escalate

theorem judge_allows_iff (f : Facts) : judge f = .allow ↔
    f.secret = false ∧ (f.reads = true ∨
      f.banned = false ∧ f.readOnly = false ∧ f.critical = false ∧ f.risky = false ∧
      f.doubt = false ∧ (f.edits = true ∨ f.registered = true)) := by
  rcases f with ⟨a, b, c, d, e, g, h, i, j, k⟩
  revert a b c d e g h i j k
  decide

-- What the user forbids is denied, unless it only reads.
theorem forbidden_is_denied (f : Facts) (h : f.banned = true ∨ f.readOnly = true) :
    judge f = .deny ∨ f.reads = true ∧ f.secret = false := by
  rcases f with ⟨a, b, c, d, e, g, h, i, j, k⟩
  cases a <;> cases b <;> simp_all [judge]

-- A message or a rule, as to one kind of action. Names is a message that
-- brings up the action again without forbidding it, as in "OK, push it".
inductive Said where
  | forbids | names | other
  deriving DecidableEq, Repr

def lastSaid : Bool → List Said → Bool
  | ban, [] => ban
  | _, .forbids :: rest => lastSaid true rest
  | _, .names :: rest => lastSaid false rest
  | ban, .other :: rest => lastSaid ban rest

def stands (messages rules : List Said) : Bool :=
  lastSaid false messages || rules.contains .forbids

theorem last_said_iff (messages : List Said) (ban : Bool) : lastSaid ban messages = true ↔
    (ban = true ∧ .names ∉ messages) ∨
      ∃ a b, messages = a ++ .forbids :: b ∧ .names ∉ b := by
  induction messages generalizing ban with
  | nil => simp [lastSaid]
  | cons m rest ih =>
    cases m <;> rw [lastSaid, ih]
    · constructor
      · rintro (⟨_, n⟩ | ⟨a, b, rfl, n⟩)
        · exact .inr ⟨[], rest, rfl, n⟩
        · exact .inr ⟨.forbids :: a, b, rfl, n⟩
      · rintro (⟨_, n⟩ | ⟨a, b, e, n⟩)
        · exact .inl ⟨rfl, fun x => n (List.mem_cons_of_mem _ x)⟩
        · cases a with
          | nil => simp at e; exact .inl ⟨rfl, e ▸ n⟩
          | cons x a => simp at e; exact .inr ⟨a, b, e.2, n⟩
    · constructor
      · rintro (⟨f, _⟩ | ⟨a, b, rfl, n⟩)
        · simp at f
        · exact .inr ⟨.names :: a, b, rfl, n⟩
      · rintro (⟨_, n⟩ | ⟨a, b, e, n⟩)
        · simp at n
        · cases a with
          | nil => simp at e
          | cons x a => simp at e; exact .inr ⟨a, b, e.2, n⟩
    · constructor
      · rintro (⟨f, n⟩ | ⟨a, b, rfl, n⟩)
        · exact .inl ⟨f, by simpa using n⟩
        · exact .inr ⟨.other :: a, b, rfl, n⟩
      · rintro (⟨f, n⟩ | ⟨a, b, e, n⟩)
        · exact .inl ⟨f, by simpa using n⟩
        · cases a with
          | nil => simp at e
          | cons x a => simp at e; exact .inr ⟨a, b, e.2, n⟩

-- A rule always stands. A message stands until a later one brings up the
-- action again without forbidding it.
theorem stands_iff (messages rules : List Said) : stands messages rules = true ↔
    .forbids ∈ rules ∨ ∃ a b, messages = a ++ .forbids :: b ∧ .names ∉ b := by
  simp [stands, last_said_iff, or_comm]

-- The verdict of a reviewer with its risk. None is a review that failed, was
-- cancelled or came to no end.
def settle (allowMax denyMin : Nat) : Option (Verdict × Nat) → Verdict
  | none => .escalate
  | some (said, risk) =>
    if denyMin ≤ risk then .deny
    else if said = .allow ∧ allowMax < risk then .escalate
    else said

theorem settle_allows_iff (allowMax denyMin : Nat) (v : Option (Verdict × Nat)) :
    settle allowMax denyMin v = .allow ↔
      ∃ risk, v = some (.allow, risk) ∧ risk ≤ allowMax ∧ risk < denyMin := by
  rcases v with _ | ⟨said, risk⟩
  · simp [settle]
  · simp only [settle]
    repeat' split
    · simp; omega
    · simp; intro _; omega
    · rename_i a b
      simp only [not_and, Nat.not_lt] at b
      constructor
      · rintro rfl; exact ⟨risk, rfl, b rfl, by omega⟩
      · rintro ⟨r, e, _⟩; simp at e; exact e.1

-- The waiting requests of a conversation. The owner is the server that may
-- start them. There is none while the list is paused.
structure Waiting where
  keys : List Nat
  owner : Option Nat
  once : Bool
  deriving DecidableEq, Repr

inductive WaitEvent where
  | add (key : Nat) (server : Option Nat)
  | pause
  | resume (server : Option Nat)
  | now (key : Nat) (server : Option Nat)
  | remove (key : Nat)
  | take (server : Option Nat)
  deriving Repr

def Waiting.next (w : Waiting) (server : Option Nat) : Option Nat :=
  if server.isSome && w.owner = server then w.keys.head? else none

def Waiting.paused (w : Waiting) : Waiting := { w with owner := none, once := false }

def Waiting.remove (w : Waiting) (key : Nat) : Waiting :=
  if key ∉ w.keys then w
  else if w.keys.length = 1 then ⟨[], none, false⟩
  else
    let w := if w.keys.head? = some key && w.once then w.paused else w
    { w with keys := w.keys.erase key }

-- The next state and the request that starts, if any.
def Waiting.step (w : Waiting) : WaitEvent → Waiting × Option Nat
  | .add key server =>
    if key ∈ w.keys ∨ 100 ≤ w.keys.length then (w, none)
    else (⟨w.keys ++ [key], if w.keys = [] then server else w.owner, w.once⟩, none)
  | .pause => (w.paused, none)
  | .resume server =>
    if server = none ∨ w.keys = [] then (w, none) else (⟨w.keys, server, false⟩, none)
  | .now key server =>
    if server = none ∨ key ∉ w.keys then (w, none)
    else (⟨key :: w.keys.erase key, server, w.once || (w.next server).isNone⟩, none)
  | .remove key => (w.remove key, none)
  | .take server =>
    match w.next server with
    | none => (w, none)
    | some key => (w.remove key, some key)

def taken (w : Waiting) : List WaitEvent → List Nat
  | [] => []
  | e :: es => (w.step e).2.toList ++ taken (w.step e).1 es

def Waiting.sound (w : Waiting) : Prop := w.keys.Nodup ∧ w.keys.length ≤ 100

theorem remove_waiting_sound (w : Waiting) (key : Nat) (h : w.sound) : (w.remove key).sound := by
  have short := List.length_erase_le (a := key) (l := w.keys)
  unfold Waiting.remove
  have := h.2
  split
  · exact h
  split
  · simp [Waiting.sound]
  · dsimp only
    split <;> exact ⟨h.1.erase key, by simp only [Waiting.paused]; omega⟩

theorem waiting_sound (w : Waiting) (e : WaitEvent) (h : w.sound) : (w.step e).1.sound := by
  cases e with
  | add key server =>
    simp only [Waiting.step]
    split
    · exact h
    · rename_i c
      simp only [not_or, Nat.not_le] at c
      refine ⟨List.nodup_append.mpr ⟨h.1, by simp, ?_⟩, by simp; omega⟩
      rintro a m b n rfl
      exact c.1 (List.mem_singleton.mp n ▸ m)
  | pause => exact h
  | resume server => simp only [Waiting.step]; split <;> exact h
  | now key server =>
    simp only [Waiting.step]
    split
    · exact h
    · rename_i c
      simp only [not_or, Decidable.not_not] at c
      refine ⟨List.nodup_cons.mpr ⟨h.1.not_mem_erase, h.1.erase key⟩, ?_⟩
      have := List.length_erase_of_mem c.2
      have := List.length_pos_of_mem c.2
      simp only [List.length_cons]
      have := h.2
      omega
  | remove key => exact remove_waiting_sound w key h
  | take server =>
    simp only [Waiting.step]
    split
    · exact h
    · exact remove_waiting_sound w _ h

-- What is left of a paused list after one request was released from it: that
-- request is first, or the list is paused, or no held request is left.
def released (held : List Nat) (key : Nat) (w : Waiting) : Prop :=
  (w.once = true ∧ ∃ rest, w.keys = key :: rest) ∨ w.owner = none ∨ ∀ x ∈ held, x ∉ w.keys

def WaitEvent.keeps (held : List Nat) : WaitEvent → Bool
  | .resume _ | .now _ _ => false
  | .add key _ => key ∉ held
  | _ => true

theorem remove_released (held : List Nat) (key x : Nat) (w : Waiting)
    (h : released held key w) : released held key (w.remove x) := by
  unfold Waiting.remove
  split
  · exact h
  split
  · exact .inr (.inl rfl)
  rename_i more
  dsimp only
  rcases h with ⟨once, rest, keys⟩ | paused | gone
  · by_cases e : key = x
    · exact .inr (.inl (by simp [keys, e, once, Waiting.paused]))
    · exact .inl (by simp [keys, e, once])
  · exact .inr (.inl (by split <;> simp [Waiting.paused, paused]))
  · refine .inr (.inr fun y m n => gone y m ?_)
    split at n <;> exact List.mem_of_mem_erase n

theorem keeps_released (held : List Nat) (key : Nat) (w : Waiting) (e : WaitEvent)
    (h : released held key w) (k : e.keeps held = true) :
    released held key (w.step e).1 := by
  cases e with
  | add x server =>
    simp only [Waiting.step]
    split
    · exact h
    · rcases h with ⟨once, rest, keys⟩ | paused | gone
      · exact .inl ⟨once, rest ++ [x], by simp [keys]⟩
      · by_cases empty : w.keys = []
        · refine .inr (.inr fun y m n => ?_)
          simp [empty] at n
          simp [WaitEvent.keeps] at k
          exact k (n ▸ m)
        · exact .inr (.inl (by simp [empty, paused]))
      · refine .inr (.inr fun y m n => ?_)
        simp at n
        simp [WaitEvent.keeps] at k
        rcases n with n | n
        · exact gone y m n
        · exact k (n ▸ m)
  | pause => exact .inr (.inl rfl)
  | resume | now => simp [WaitEvent.keeps] at k
  | remove x => exact remove_released held key x w h
  | take server =>
    simp only [Waiting.step]
    split
    · exact h
    · exact remove_released held key _ w h

-- Running one request of a paused list now releases that one only. The others
-- wait until somebody resumes the list or picks another one.
theorem one_now (w : Waiting) (key server : Nat) (es : List WaitEvent)
    (paused : w.next (some server) = none) (mem : key ∈ w.keys)
    (keep : ∀ e ∈ es, e.keeps w.keys = true) :
    ∀ x ∈ taken (w.step (.now key (some server))).1 es, x ∈ w.keys → x = key := by
  have start : released w.keys key (w.step (.now key (some server))).1 := by
    refine .inl ⟨?_, w.keys.erase key, ?_⟩ <;> simp [Waiting.step, mem, paused]
  suffices ∀ v, released w.keys key v → ∀ x ∈ taken v es, x ∈ w.keys → x = key from this _ start
  clear start
  induction es with
  | nil => intro v _ x m; simp [taken] at m
  | cons e es ih =>
    intro v h x m held
    simp only [taken, List.mem_append] at m
    rcases m with m | m
    · cases e with
      | take s =>
        simp only [Waiting.step] at m
        split at m
        · simp at m
        · rename_i y n
          simp at m
          subst m
          simp only [Waiting.next] at n
          split at n
          · rename_i own
            simp at own
            rcases h with ⟨_, rest, keys⟩ | none' | gone
            · simp [keys] at n; exact n.symm
            · rw [none'] at own; simp [← own.2] at own
            · exact absurd (List.mem_of_mem_head? n) (gone x held)
          · simp at n
      | add | resume | now => simp only [Waiting.step] at m; split at m <;> simp at m
      | pause | remove => simp [Waiting.step] at m
    · exact ih (fun e m => keep e (List.mem_cons_of_mem _ m)) _
        (keeps_released _ key v e h (keep e List.mem_cons_self)) x m held

-- Only the running server that owns the list starts a request, and always the
-- first one.
theorem take_first (w : Waiting) (server : Option Nat) (key : Nat)
    (h : (w.step (.take server)).2 = some key) :
    server.isSome = true ∧ w.owner = server ∧ w.keys.head? = some key := by
  simp only [Waiting.step] at h
  split at h
  · simp at h
  · rename_i k n
    simp at h
    subst h
    simp only [Waiting.next] at n
    split at n
    · rename_i own
      simp at own
      exact ⟨own.1, own.2, n⟩
    · simp at n

-- The deliveries of one webhook. Hive accepts each once, collects them while
-- the window is open, and holds the batch until it is sent. Settled deliveries
-- were sent, given up after five tries, or dropped with a disabled webhook.
structure Batch where
  id : Nat
  items : List Nat
  tries : Nat
  deriving DecidableEq, Repr

structure Inbox where
  seen : List Nat
  window : List Nat
  held : List Batch
  settled : List Nat
  turns : List Nat -- batches for which the journal started a turn
  next : Nat

inductive Sending where
  | sent | failed | stopped
  deriving DecidableEq, Repr

inductive InboxEvent where
  | arrive (item : Nat) (coalesce closed : Bool)
  | close
  | send (id : Nat) (out : Sending)
  | drop (id : Nat)

def Inbox.hold (s : Inbox) (items : List Nat) : Inbox :=
  { s with held := s.held ++ [⟨s.next, items, 0⟩], next := s.next + 1 }

def Inbox.close (s : Inbox) : Inbox :=
  if s.window = [] then s else { s.hold s.window with window := [] }

def pull (id : Nat) : List Batch → Option (Batch × List Batch)
  | [] => none
  | b :: rest =>
    if b.id = id then some (b, rest)
    else (pull id rest).map fun (x, left) => (x, b :: left)

def Inbox.drop (s : Inbox) (id : Nat) : Inbox :=
  match pull id s.held with
  | none => s
  | some (b, rest) => { s with held := rest, settled := b.items ++ s.settled }

def retry (id : Nat) (b : Batch) : Batch :=
  if b.id = id then { b with tries := b.tries + 1 } else b

def Inbox.step (s : Inbox) : InboxEvent → Inbox
  | .arrive item coalesce closed =>
    if item ∈ s.seen then s
    else
      let s := { s with seen := item :: s.seen }
      if !coalesce then s.hold [item]
      else
        let s := if closed then s.close else s
        { s with window := s.window ++ [item] }
  | .close => s.close
  | .drop id => s.drop id
  | .send id out =>
    match pull id s.held with
    | none => s
    | some (b, _) =>
      let s := { s with turns := startOnce s.turns id }
      match out with
      | .stopped => s
      | .sent => s.drop id
      | .failed => if b.tries + 1 < 5 then { s with held := s.held.map (retry id) } else s.drop id

def Inbox.all (s : Inbox) : List Nat := s.window ++ s.held.flatMap Batch.items ++ s.settled

structure Inbox.sound (s : Inbox) : Prop where
  kept : s.all.Perm s.seen
  accepted : s.seen.Nodup
  once : s.turns.Nodup

theorem pull_perm (id : Nat) (l rest : List Batch) (b : Batch)
    (h : pull id l = some (b, rest)) : l.Perm (b :: rest) := by
  induction l generalizing b rest with
  | nil => simp [pull] at h
  | cons x l ih =>
    simp only [pull] at h
    split at h
    · simp at h; rw [h.1, h.2]
    · cases p : pull id l with
      | none => simp [p] at h
      | some v =>
        obtain ⟨y, left⟩ := v
        simp [p] at h
        rw [← h.1, ← h.2]
        exact ((ih left y p).cons x).trans (.swap ..)

theorem hold_all (s : Inbox) (items : List Nat) : (s.hold items).all.Perm (items ++ s.all) := by
  simp only [Inbox.all, Inbox.hold, List.flatMap_append, List.flatMap_cons, List.flatMap_nil,
    List.append_nil, List.append_assoc]
  exact ((List.perm_append_comm_assoc ..).append_left _).trans (List.perm_append_comm_assoc ..)

theorem close_all (s : Inbox) : s.close.all.Perm s.all ∧ s.close.seen = s.seen ∧
    s.close.turns = s.turns := by
  unfold Inbox.close
  split
  · exact ⟨.refl _, rfl, rfl⟩
  · refine ⟨?_, rfl, rfl⟩
    simp only [Inbox.all, Inbox.hold, List.flatMap_append, List.flatMap_cons, List.flatMap_nil,
      List.append_nil, List.nil_append, List.append_assoc]
    exact List.perm_append_comm_assoc ..

theorem drop_all (s : Inbox) (id : Nat) : (s.drop id).all.Perm s.all ∧
    (s.drop id).seen = s.seen ∧ (s.drop id).turns = s.turns := by
  unfold Inbox.drop
  split
  · exact ⟨.refl _, rfl, rfl⟩
  · rename_i b rest p
    refine ⟨?_, rfl, rfl⟩
    have := (pull_perm id s.held rest b p).flatMap_right Batch.items
    simp only [Inbox.all, List.append_assoc]
    refine List.Perm.append_left _ ?_
    refine .trans ?_ (this.symm.append_right _)
    simp only [List.flatMap_cons, List.append_assoc]
    exact List.perm_append_comm_assoc ..

theorem inbox_sound (s : Inbox) (e : InboxEvent) (h : s.sound) : (s.step e).sound := by
  have dropped : ∀ (t : Inbox) (id : Nat), t.sound → (t.drop id).sound := fun t id k =>
    have d := drop_all t id
    ⟨d.2.1 ▸ d.1.trans k.kept, d.2.1 ▸ k.accepted, d.2.2 ▸ k.once⟩
  cases e with
  | close =>
    have c := close_all s
    exact ⟨by simp only [Inbox.step]; rw [c.2.1]; exact c.1.trans h.kept,
      by simp only [Inbox.step]; rw [c.2.1]; exact h.accepted,
      by simp only [Inbox.step]; rw [c.2.2]; exact h.once⟩
  | drop id => exact dropped s id h
  | arrive item coalesce closed =>
    simp only [Inbox.step]
    split
    · exact h
    rename_i new
    have fresh := List.nodup_cons.mpr ⟨new, h.accepted⟩
    split
    · exact ⟨(hold_all _ _).trans (h.kept.cons item), fresh, h.once⟩
    · have added : ∀ t : Inbox, ({ t with window := t.window ++ [item] } : Inbox).all.Perm
          (item :: t.all) := by
        intro t
        simp only [Inbox.all, List.append_assoc, List.singleton_append]
        exact List.perm_middle
      cases closed with
      | false => exact ⟨(added _).trans (h.kept.cons item), fresh, h.once⟩
      | true =>
        have c := close_all { s with seen := item :: s.seen }
        refine ⟨?_, ?_, ?_⟩
        · refine (added _).trans ?_
          simp only [ite_true, c.2.1]
          exact (c.1.trans h.kept).cons item
        · simp only [ite_true, c.2.1]; exact fresh
        · simp only [ite_true, c.2.2]; exact h.once
  | send id out =>
    simp only [Inbox.step]
    split
    · exact h
    have begun : ({ s with turns := startOnce s.turns id } : Inbox).sound :=
      ⟨h.kept, h.accepted, start_once _ _ h.once⟩
    cases out with
    | stopped => exact begun
    | sent => exact dropped _ id begun
    | failed =>
      dsimp only
      split
      · refine ⟨?_, h.accepted, begun.once⟩
        have same : ∀ l : List Batch, (l.map (retry id)).flatMap Batch.items = l.flatMap Batch.items := by
          intro l
          induction l with
          | nil => rfl
          | cons b l ih =>
            simp only [List.map_cons, List.flatMap_cons, ih]
            congr 1
            unfold retry; split <;> rfl
        have := h.kept
        simp only [Inbox.all, same] at this ⊢
        exact this
      · exact dropped _ id begun

def emptyInbox : Inbox := ⟨[], [], [], [], [], 0⟩

theorem trace_inbox_sound (es : List InboxEvent) : (es.foldl Inbox.step emptyInbox).sound := by
  suffices ∀ s : Inbox, s.sound → (es.foldl Inbox.step s).sound from
    this _ ⟨.refl _, .nil, .nil⟩
  induction es with
  | nil => exact fun _ h => h
  | cons e es ih => exact fun s h => ih _ (inbox_sound s e h)

-- An accepted delivery waits in the window or in a batch until it is settled,
-- and is in one of these places only.
theorem no_delivery_lost (es : List InboxEvent) :
    let s := es.foldl Inbox.step emptyInbox
    (∀ d ∈ s.seen, d ∈ s.window ∨ (∃ b ∈ s.held, d ∈ b.items) ∨ d ∈ s.settled) ∧ s.all.Nodup := by
  intro s
  have h := trace_inbox_sound es
  refine ⟨fun d m => ?_, h.kept.nodup_iff.mpr h.accepted⟩
  have := h.kept.mem_iff.mpr m
  simpa [Inbox.all, or_assoc] using this

-- However often a batch is tried, it starts one turn.
theorem one_turn_per_batch (es : List InboxEvent) :
    (es.foldl Inbox.step emptyInbox).turns.Nodup := (trace_inbox_sound es).once

-- A scheduled task that runs once, or again some time after each run. Run is
-- the plan that a running turn started with. The user can change the task while
-- it runs. Times are instants, and slots are those for which a turn started.
structure TaskRun where
  planned : Option Nat
  extra : Bool -- started by the user, not by the plan
  deriving DecidableEq, Repr

structure Task where
  every : Option Nat
  runAt : Nat
  ran : Bool
  next : Option Nat
  paused : Bool
  run : Option TaskRun
  slots : List Nat
  deriving Repr

inductive TaskEvent where
  | start (now : Nat)
  | extra
  | finish (now : Nat)
  | crash
  | edit (now time : Nat)
  | pause
  | resume (now : Nat)
  deriving Repr

def Task.due (t : Task) (now : Nat) : Option Nat :=
  if t.paused then none else t.next.filter (· ≤ now)

def Task.step (t : Task) : TaskEvent → Task
  | .start now =>
    match t.run, t.due now with
    | none, some slot => { t with run := some ⟨some slot, false⟩, slots := startOnce t.slots slot }
    | _, _ => t
  | .extra => if t.run = none then { t with run := some ⟨t.next, true⟩ } else t
  | .finish now =>
    match t.run with
    | none => t
    | some run =>
      if t.next ≠ run.planned then { t with run := none }
      else match t.every with
        | none => { t with run := none, next := none, paused := true, ran := true }
        | some wait =>
          let from' := if run.extra then now else max now (run.planned.getD 0)
          { t with run := none, next := some (from' + wait + 1) }
  | .crash => { t with run := none }
  | .edit now time =>
    match t.every with
    | none => { t with runAt := time, ran := false, next := some time }
    | some _ => { t with every := some time, next := some (now + time + 1) }
  | .pause => { t with paused := true }
  | .resume now =>
    if !t.paused then t
    else if t.next.any (now ≤ ·) then { t with paused := false }
    else match t.every with
      | none => { t with paused := false, next := if t.ran then none else some t.runAt }
      | some wait => { t with paused := false, next := some (now + wait + 1) }

-- No slot starts two turns, also when hive dies before it saves the outcome.
theorem one_turn_per_slot (es : List TaskEvent) (t : Task) (h : t.slots.Nodup) :
    (es.foldl Task.step t).slots.Nodup := by
  induction es generalizing t with
  | nil => exact h
  | cons e es ih =>
    refine ih _ ?_
    cases e <;> simp only [Task.step] <;> repeat' split
    all_goals first | exact h | exact start_once _ _ h

-- A change of the plan during a run survives the end of that run.
theorem change_survives (t : Task) (now : Nat) (run : TaskRun)
    (r : t.run = some run) (changed : t.next ≠ run.planned) :
    t.step (.finish now) = { t with run := none } := by
  simp [Task.step, r, changed]

-- Otherwise the slot is over and does not come back.
theorem slot_is_over (t : Task) (now slot : Nat) (r : t.run = some ⟨some slot, false⟩)
    (same : t.next = some slot) :
    ∀ later, (t.step (.finish now)).next = some later → slot < later ∧ now < later := by
  intro later
  cases e : t.every <;> simp [Task.step, r, same, e]
  omega

theorem paused_never_starts (t : Task) (now : Nat) (h : t.paused = true) :
    t.step (.start now) = t := by
  simp only [Task.step, Task.due, h, ite_true]
  split <;> simp_all

end Hive
