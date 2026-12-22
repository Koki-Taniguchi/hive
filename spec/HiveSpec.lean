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

-- One CLI can have many users, or one updater, or neither.
structure Leases where
  users : Nat
  updating : Bool

def Leases.safe (s : Leases) : Prop := s.updating = true → s.users = 0

def Leases.mayUse (s : Leases) : Bool := !s.updating
def Leases.mayUpgrade (s : Leases) : Bool := !s.updating && s.users == 0

inductive Event where
  | start | finish | upgrade | unlock

def step (s : Leases) : Event → Leases
  | .start => if s.mayUse then ⟨s.users + 1, false⟩ else s
  | .finish => { s with users := s.users - 1 }
  | .upgrade => if s.mayUpgrade then ⟨s.users, true⟩ else s
  | .unlock => { s with updating := false }

theorem step_safe (s : Leases) (a : Event) (h : s.safe) : (step s a).safe := by
  rcases s with ⟨n, u⟩
  cases a <;> cases u <;> simp_all [step, Leases.safe, Leases.mayUse, Leases.mayUpgrade]
  split <;> simp_all

theorem trace_safe (xs : List Event) (s : Leases) (h : s.safe) :
    (xs.foldl step s).safe := by
  induction xs generalizing s with
  | nil => exact h
  | cons a xs ih => exact ih _ (step_safe s a h)

theorem active_blocks_upgrade (n : Nat) :
    step ⟨n+1, false⟩ .upgrade = ⟨n+1, false⟩ := by
  simp [step, Leases.mayUpgrade]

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

end Hive
