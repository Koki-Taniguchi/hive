import HiveSpec
import LeanStep

open Hive

deriving instance Lean.FromJson for Event
deriving instance Lean.ToJson for Leases

-- A workflow is given by its steps, such as "approval" or "work:1:pause".
def stage (s : String) : Option Stage :=
  match s.splitOn ":" with
  | ["approval"] => some ⟨.approval, 0, .fail⟩
  | ["work", n, "fail"] => n.toNat?.map (⟨.work, ·, .fail⟩)
  | ["work", n, "pause"] => n.toNat?.map (⟨.work, ·, .pause⟩)
  | ["work", n, "skip"] => n.toNat?.map (⟨.work, ·, .skip⟩)
  | _ => none

deriving instance Lean.FromJson for FlowEvent
deriving instance Lean.ToJson for FlowState
deriving instance Lean.ToJson for NextStep

structure FlowView where
  state : FlowState
  pos : Nat
  tries : Nat
  next : NextStep
  deriving Lean.ToJson

def flow (stages : List Stage) (f : Flow) (e : FlowEvent) : Flow × FlowView :=
  let f := f.apply stages e
  (f, ⟨f.state, f.pos, f.tries, f.next⟩)

-- What a person or a server does to a run, up to the point where every process
-- has left or executes a step. Each command is a process of its own.
inductive RunnerEvent where
  | user (e : FlowEvent) | recover | done (ok : Bool) | crash
  deriving Lean.FromJson

structure RunnerView where
  state : FlowState
  pos : Nat
  tries : Nat
  working : Bool
  turns : Nat
  deriving Lean.ToJson

-- The turns that have ended, with their results. The journal keeps them.
abbrev Ended := List ((Nat × Nat) × Bool)

def rest (stages : List Stage) (ended : Ended) (d : Drive) (p : Nat) : Nat → Drive
  | 0 => d
  | n + 1 =>
    match d.driver p with
    | .away => d
    | .work stage tries =>
      match ended.lookup (stage, tries) with
      | some ok => rest stages ended (d.move stages p (some ok)) p n
      | none => d
    | _ => rest stages ended (d.move stages p none) p n

structure Running where
  drive : Drive
  commands : Nat
  ended : Ended

def runner (stages : List Stage) (r : Running) (e : RunnerEvent) : Running × RunnerView :=
  let d := r.drive
  let ended := match e, d.holder.map d.driver with
    | .done ok, some (.work stage tries) => ((stage, tries), ok) :: r.ended
    | _, _ => r.ended
  let d := match e with
    | .user e => d.apply stages (.change r.commands e)
    | .recover => d.wake r.commands
    | .done _ => d
    | .crash => d.holder.elim d fun q => d.apply stages (.crash q)
  let all := d.holder.toList ++ List.range (r.commands + 1)
  let d := all.foldl (fun d p => rest stages ended d p 9) d
  (⟨d, r.commands + 1, ended⟩,
    ⟨d.flow.state, d.flow.pos, d.flow.tries, d.holder.isSome, d.turns.length⟩)

deriving instance Lean.FromJson for WaitEvent

structure WaitView where
  keys : List Nat
  owner : Option Nat
  once : Bool
  started : Option Nat
  deriving Lean.ToJson

def waiting (w : Waiting) (e : WaitEvent) : Waiting × WaitView :=
  let (w, started) := w.step e
  (w, ⟨w.keys, w.owner, w.once, started⟩)

deriving instance Lean.FromJson for Sending

-- The receiver sends a batch as soon as it is ready. A server that stops
-- leaves the others.
inductive HookEvent where
  | arrive (item : Nat) (closed : Bool) (out : Sending)
  | flush (closed : Bool) (out : Sending)
  | disable
  deriving Lean.FromJson

structure BatchView where
  items : List Nat
  tries : Nat
  deriving Lean.ToJson

structure HookView where
  window : List Nat
  held : List BatchView
  turns : Nat
  deriving Lean.ToJson

-- Late is a window that has closed and still waits for the next event.
def hook (coalesce : Bool) : Inbox × Bool → HookEvent → (Inbox × Bool) × HookView
  | (s, late), e =>
  let late := late || match e with
    | .arrive _ closed _ | .flush closed _ => closed
    | .disable => false
  let t := match e with
    | .arrive item _ out =>
      let t := s.step (.arrive item coalesce late)
      if s.next < t.next then t.step (.send s.next out) else t
    | .flush _ out =>
      let t := if late then s.step .close else s
      let ids := t.held.map Batch.id
      (if out = .stopped then ids.take 1 else ids).foldl (fun s id => s.step (.send id out)) t
    | .disable =>
      let t := if late then s.step .close else s
      (t.held.map Batch.id).foldl (fun s id => s.step (.drop id)) t
  ((t, late && t.window == s.window), ⟨t.window, t.held.map fun b => ⟨b.items, b.tries⟩, t.turns.length⟩)

deriving instance Lean.FromJson for TaskEvent

structure TaskView where
  next : Option Nat
  paused : Bool
  ran : Bool
  running : Bool
  slots : Nat
  deriving Lean.ToJson

def task (t : Task) (e : TaskEvent) : Task × TaskView :=
  let t := t.step e
  (t, ⟨t.next, t.paused, t.ran, t.run.isSome, t.slots.length⟩)

def main (args : List String) : IO UInt32 := do
  match args with
  | ["leases"] => return ← LeanStep.serve ⟨0, false, false⟩ fun s e => (step s e, step s e)
  | "flow" :: stages =>
    if let some stages := stages.mapM stage then
      return ← LeanStep.serve (startFlow stages) (flow stages)
  | "runner" :: stages =>
    if let some stages := stages.mapM stage then
      return ← LeanStep.serve (runner stages ⟨startDrive stages, 0, []⟩ .recover).1 (runner stages)
  | ["waiting"] => return ← LeanStep.serve ⟨[], none, false⟩ waiting
  | ["hook", window] => return ← LeanStep.serve (emptyInbox, false) (hook (window == "window"))
  | ["task", "once"] => return ← LeanStep.serve ⟨none, 5, false, some 5, false, none, []⟩ task
  | ["task", "repeat"] => return ← LeanStep.serve ⟨some 3, 0, false, some 5, false, none, []⟩ task
  | _ => pure ()
  IO.eprintln s!"unknown model {args}"
  return 1
