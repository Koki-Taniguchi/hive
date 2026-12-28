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

-- A conversation that starts over has no goal, and a draft may set one again.
def Goal.drop (s : Goal) : Goal :=
  if s.text.isSome || s.cleared || s.proposal.isSome then
    { s.pin none false with cleared := false }
  else s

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

-- Everything that can happen to a goal: drafts, answers, user edits and a
-- conversation that starts over.
inductive GoalEvent where
  | draft (text : Option Nat) (reason : Bool)
  | resolve (accept : Bool) (expected : Nat)
  | pin (text : Option Nat)
  | drop

def Goal.apply (s : Goal) : GoalEvent → Goal
  | .draft text reason => s.draft text reason
  | .resolve accept expected => s.resolve accept expected
  | .pin text => s.pin text false
  | .drop => s.drop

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
  | drop =>
    simp only [Goal.apply, Goal.drop]
    split <;> simp [Goal.pin]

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

end Hive
