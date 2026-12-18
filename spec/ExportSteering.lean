import HiveSpec

open Hive

private def name : Steering → String
  | .send => "send"
  | .replay => "replay"
  | .conflict => "conflict"
  | .stale => "stale"
  | .limit => "limit"

def main : IO Unit := do
  for count in [8, 31, 32] do
    for used in [64, 524279, 524280, 524281] do
      for running in [false, true] do
        for (seen, same) in [(false, false), (true, false), (true, true)] do
          let decision := steer running seen same count used 8
          IO.println s!"{count} {used} {running} {seen} {same} {name decision}"
