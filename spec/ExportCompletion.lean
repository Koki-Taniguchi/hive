import HiveSpec

open Hive

private def bit (b : Bool) : String := if b then "1" else "0"

-- One triple per mask. Does the turn belong to this reservation, may it
-- finish, and could we accept the same completion a second time?
def main : IO Unit := do
  let mut line := ""
  for i in [:4096] do
    let key := if i.testBit 0 then some 1 else none
    let active := if i.testBit 1 then key else some 2
    let coord := fun n => if i.testBit n then 1 else 2
    let s : Reservation := ⟨active, 1, 1, 2, 1, 1, 1, 1, true, 1⟩
    let c : Completion :=
      ⟨key, coord 2, coord 3, coord 4, coord 5, coord 6, coord 7, coord 8, i.testBit 9,
       coord 10, i.testBit 11⟩
    line := line ++ bit (ownsTurn s c) ++ bit (canFinish s c) ++ bit (canFinish (finish s c) c)
    if i % 32 == 31 then
      IO.println line
      line := ""
