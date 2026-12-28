import HiveSpec
import LeanStep

open Hive

deriving instance Lean.FromJson for Event
deriving instance Lean.ToJson for Leases

def main : List String → IO UInt32
  | ["leases"] => LeanStep.serve ⟨0, false, false⟩ fun s e => (step s e, step s e)
  | args => do IO.eprintln s!"unknown model {args}"; return 1
