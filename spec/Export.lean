import HiveSpec

open Hive

def bit (b : Bool) := if b then "1" else "0"

def main : IO Unit := do
  let bits := [false, true]
  for a in bits do
    for b in bits do
      for c in bits do
        let k := bit a ++ bit b ++ bit c
        let verdict := match admit a b c with
          | .execute => "execute"
          | .replay => "replay"
          | .busy => "busy"
          | .conflict => "conflict"
        IO.println s!"admit {k} {verdict}"
        for d in bits do
          let r := match route a b c d with
            | .fresh => "fresh"
            | .resume => "resume"
            | .handoff => "handoff"
          IO.println s!"route {k}{bit d} {r}"
          IO.println s!"grant {k}{bit d} {allowOnce a b c d}"
