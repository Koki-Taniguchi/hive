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

end Hive
