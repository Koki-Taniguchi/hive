import HiveSpec

open Hive

private def bits := [false, true]
private def bit (b : Bool) := if b then "1" else "0"
private def row (bs : List Bool) := String.join (bs.map bit)

private def modes : List (Mode × String) :=
  [(.default, "default"), (.acceptEdits, "acceptEdits"), (.workspaceWrite, "workspace-write"),
   (.auto, "auto"), (.bypass, "bypassPermissions")]

private def modeName (m : Mode) : String := (modes.lookup m).getD ""

-- Zero stands for no text.
private def goalRow (s : Goal) : String :=
  s!"{s.text.getD 0} {bit s.auto} {bit s.cleared} {s.proposal.getD 0} {s.revision}"

private def goals : List Goal := Id.run do
  let mut out := []
  for text in [none, some 1] do
    for auto in bits do
      for cleared in bits do
        for proposal in [none, some 2] do
          out := out ++ [⟨text, auto, cleared, proposal, 5⟩]
  return out

private def start : IO Unit := do
  for u in bits do
    for i in bits do
      for l in bits do
        IO.println s!"{row [u, i, l]} {bit (mayRestart u i l)}"
  IO.println s!"starts {starts 2 (List.replicate 9 true)}"

private def reconnect : IO Unit := do
  for w in waits 100 0 2 do
    IO.println s!"{w}"

private def goal : IO Unit := do
  for s in goals do
    for text in [none, some 1, some 3] do
      for reason in bits do
        IO.println s!"draft {goalRow s} {text.getD 0} {bit reason} {goalRow (s.draft text reason)}"
    for accept in bits do
      for expected in [4, 5] do
        IO.println s!"resolve {goalRow s} {bit accept} {expected} {goalRow (s.resolve accept expected)}"

private def notes : IO Unit := do
  for present in bits do
    for byAgent in bits do
      for agentWrites in bits do
        IO.println s!"write {row [present, byAgent, agentWrites]} {bit (mayWriteNote present byAgent agentWrites)}"
      IO.println s!"retire {row [present, byAgent]} {bit (mayRetireNote present byAgent)}"

private def grants : IO Unit := do
  for s in bits do
    for k in bits do
      for r in bits do
        for e in bits do
          for d in bits do
            IO.println s!"{row [s, k, r, e, d]} {bit (grantValid s k r e d)}"

private def launch : IO Unit := do
  for p in bits do
    for r in bits do
      for e in bits do
        for t in bits do
          IO.println s!"{row [p, r, e, t]} {bit (mayLaunch p r e t)}"

private def service : IO Unit := do
  for r in bits do
    for c in bits do
      for a in bits do
        let out := match serviceCall r c a with
          | .declined => "declined"
          | .done => "done"
          | .unclear => "unclear"
        IO.println s!"{row [r, c, a]} {out}"

private def ceiling : IO Unit := do
  for (requested, name) in modes do
    IO.println s!"{name} none {bit (withinCeiling requested none)}"
    for (limit, top) in modes do
      IO.println s!"{name} {top} {bit (withinCeiling requested (some limit))}"

private def run : IO Unit := do
  for allowed in [false, true] do
    for providerLocked in [false, true] do
      for sameProvider in [false, true] do
        for modelLocked in [false, true] do
          for sameModel in [false, true] do
            IO.println s!"target {row [allowed, providerLocked, sameProvider, modelLocked, sameModel]} {bit (mayRun allowed providerLocked sameProvider modelLocked sameModel true)}"
  let limits := ("none", none) :: modes.map fun (mode, name) => (name, some mode)
  for (requested, name) in modes do
    for (top, limit) in limits do
      for (held, locked) in limits do
        IO.println s!"mode {name} {top} {held} {bit (mayRun true false false false false (withinCeiling requested (topMode limit locked)))}"

private def pruneTable : IO Unit := do
  for clean in [false, true] do
    for merged in [false, true] do
      for force in [false, true] do
        let (worktree, branch) := prune clean merged force
        IO.println s!"{row [clean, merged, force]} {row [worktree, branch]}"

private def link : IO Unit := do
  for (level, name) in [(Level.readOnly, "read_only"), (.standard, "standard"), (.full, "full_access")] do
    for (scope, wanted) in [(Scope.read, "read"), (.write, "write"), (.files, "files"), (.full, "full_access")] do
      IO.println s!"allows {name} {wanted} {bit (level.allows scope)}"
    for (mode, from_) in modes do
      IO.println s!"cap {name} {from_} {((level.cap mode).map modeName).getD "none"}"

private def approval : IO Unit := do
  for (mode, name) in modes do
    for (action, kind) in [(Action.read, "read"), (.search, "search"), (.edit, "edit"), (.command, "command"), (.network, "network")] do
      for inside in bits do
        IO.println s!"{name} {kind} {bit inside} {bit (allowsAction mode action inside)}"

private def repair : IO Unit := do
  for complete in bits do
    for branch in bits do
      for failing in bits do
        for attempts in [0, 2, 3] do
          IO.println s!"{row [complete, branch, failing]} {attempts} 3 {bit (mayRepair complete branch failing attempts 3)}"

private def fallback : IO Unit := do
  for (failure, name) in [(Failure.none, "none"), (.unavailable, "unavailable"), (.limit, "limit"), (.other, "other")] do
    for completed in bits do
      for limited in bits do
        IO.println s!"{name} {row [completed, limited]} {bit (fallsBack failure completed limited)}"

private def quota : IO Unit := do
  let name : Option Bool → String := fun
    | none => "-"
    | some b => bit b
  for account in [0, 1, 2, 3] do
    for windows in [0, 1, 2, 3] do
      for allowed in [none, some false, some true] do
        for low in [none, some false, some true] do
          IO.println s!"{account} {windows} {name allowed} {name low} {bit (recovered 1 account windows allowed low)}"

private def replace : IO Unit := do
  for lo in [0, 1, 2, 3] do
    for hi in [lo + 1, 4] do
      for size in [1, 2, 3] do
        IO.println s!"lines {lo} {hi} {size} {replaceLines [1, 2, 3, 4] ((List.range size).map (· + 7)) lo hi}"
  for l in bits do
    for v in bits do
      for u in bits do
        for o in bits do
          IO.println s!"paint {row [l, v, u, o]} {bit (mayRepaint l v u o)}"

private def limit : IO Unit := do
  for limit in [0, 1, 2, 3] do
    for active in [0, 1, 2, 3, 4] do
      IO.println s!"{limit} {active} {bit (mayStartRun limit active)}"

private def verdict : Verdict → String
  | .allow => "allow"
  | .escalate => "escalate"
  | .deny => "deny"

private def judgeTable : IO Unit := do
  let mut line := ""
  for i in [:1024] do
    let b := i.testBit
    let facts : Facts := ⟨b 0, b 1, b 2, b 3, b 4, b 5, b 6, b 7, b 8, b 9⟩
    line := line ++ (verdict (judge facts)).take 1
    if i % 64 == 63 then
      IO.println line
      line := ""

private def sayings : Nat → List (List Said × String)
  | 0 => [([], "")]
  | n + 1 => sayings n ++ ((sayings n).filter (·.1.length == n)).flatMap fun (xs, name) =>
      [(xs ++ [.forbids], name ++ "f"), (xs ++ [.names], name ++ "n"), (xs ++ [.other], name ++ "o")]

private def standsTable : IO Unit := do
  for (messages, said) in sayings 4 do
    for (rules, ruled) in sayings 1 do
      IO.println s!"{said}/{ruled} {bit (stands messages rules)}"

private def settleTable : IO Unit := do
  IO.println s!"none {verdict (settle 35 80 none)}"
  for said in [Verdict.allow, .escalate, .deny] do
    for risk in [0, 35, 36, 79, 80, 100] do
      IO.println s!"{verdict said} {risk} {verdict (settle 35 80 (some (said, risk)))}"

def main : List String → IO UInt32
  | ["start"] => do start; return 0
  | ["reconnect"] => do reconnect; return 0
  | ["goal"] => do goal; return 0
  | ["notes"] => do notes; return 0
  | ["grants"] => do grants; return 0
  | ["launch"] => do launch; return 0
  | ["service"] => do service; return 0
  | ["ceiling"] => do ceiling; return 0
  | ["run"] => do run; return 0
  | ["prune"] => do pruneTable; return 0
  | ["link"] => do link; return 0
  | ["approval"] => do approval; return 0
  | ["repair"] => do repair; return 0
  | ["fallback"] => do fallback; return 0
  | ["quota"] => do quota; return 0
  | ["replace"] => do replace; return 0
  | ["limit"] => do limit; return 0
  | ["judge"] => do judgeTable; return 0
  | ["stands"] => do standsTable; return 0
  | ["settle"] => do settleTable; return 0
  | _ => do IO.eprintln "unknown table"; return 1
