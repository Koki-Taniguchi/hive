import HiveSpec
import LeanStep

open Hive

deriving instance Lean.FromJson for Event
deriving instance Lean.ToJson for Leases
deriving instance Lean.FromJson for GoalEvent
deriving instance Lean.ToJson for Goal

def skipped := LeanStep.notCompared "ExportCompletion.lean lists every decision, and nothing else changes a reservation" @finish

def main : List String → IO UInt32
  | ["leases"] => LeanStep.serve ⟨0, false, false⟩ fun s e => (step s e, step s e)
  | ["goal"] => LeanStep.serve (Goal.mk none false false none 0) fun s e => (s.apply e, s.apply e)
  | args => do IO.eprintln s!"unknown model {args}"; return 1
