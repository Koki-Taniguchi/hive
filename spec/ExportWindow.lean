import HiveSpec

open Hive

-- Literal encodings keep this check independent of Go's JSON encoder.
private def width (i : Nat) : Nat :=
  match i % 3 with
  | 0 => r#"{"user":"a","outcome":"completed"}"#.utf8ByteSize
  | 1 => r#"{"user":"あ","outcome":"completed"}"#.utf8ByteSize
  | _ => r#"{"user":"\u003c","outcome":"completed"}"#.utf8ByteSize

private def charges (count : Nat) : List Nat :=
  (List.range (count - 1)).map fun i =>
    let pos := count - (i + 1)
    let frame := if i == 0 then r#","recent":[]"#.utf8ByteSize else 1
    historyCharge (width pos) frame (toString (pos + 1)).length (toString pos).length

def main : IO Unit := do
  for n in [1, 2, 3, 9, 10, 11, 12, 99, 100, 101, 102] do
    let costs := charges n
    let mut limits := [0, costs.sum + 100]
    for k in [1, 2, 3, n / 2, n - 2, n - 1] do
      let b := (costs.take k).sum
      limits := limits ++ [b - 1, b, b + 1]
    for b in limits.eraseDups do
      IO.println s!"{n} {b} {n - historyCount costs b}"
