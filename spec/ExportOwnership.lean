import HiveSpec

open Hive

private def samplePaths : List (List String) :=
  [ ["a"],
    ["ab"],
    ["a", "b"],
    ["a", "bc"],
    ["a", "b", "c"],
    ["b"],
    ["b", "c"] ]

private def joinPath (xs : List String) : String :=
  String.intercalate "/" xs

def main : IO Unit := do
  for a in samplePaths do
    for b in samplePaths do
      IO.println s!"covers {joinPath a} {joinPath b} {pathCovers a b}"
      IO.println s!"overlap {joinPath a} {joinPath b} {pathsOverlap a b}"
