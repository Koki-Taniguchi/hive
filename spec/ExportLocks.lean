import HiveSpec

open Hive

def main : IO Unit := do
  for s in [Leases.mk 0 false false, ⟨1, false, false⟩, ⟨2, false, false⟩,
      ⟨0, true, true⟩, ⟨0, true, false⟩, ⟨1, true, false⟩, ⟨2, true, false⟩] do
    IO.println s!"{s.users} {s.updating} {s.alone} {s.mayUse} {s.mayUpgrade} {s.mayHold}"
