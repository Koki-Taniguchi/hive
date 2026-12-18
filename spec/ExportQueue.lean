import HiveSpec

open Hive

def main : IO Unit := do
  for online in [false, true] do
    for same in [false, true] do
      for once in [false, true] do
        for keys in [[], [1], [1, 2]] do
          let (tail, active) := claim online same once keys
          IO.println s!"{online} {same} {once} {keys.length} {tail.length} {active}"
