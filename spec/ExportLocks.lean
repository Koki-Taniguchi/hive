import HiveSpec

open Hive

def main : IO Unit := do
  for s in [Leases.mk 0 false, ⟨1, false⟩, ⟨2, false⟩, ⟨0, true⟩] do
    IO.println s!"{s.users} {s.updating} {s.mayUse} {s.mayUpgrade}"
