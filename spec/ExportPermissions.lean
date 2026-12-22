import HiveSpec

open Hive

def main : IO Unit := do
  for provider in [false, true] do
    for profile in [false, true] do
      for queued in [false, true] do
        for supported in [false, true] do
          for once in [false, true] do
            IO.println s!"{provider} {profile} {queued} {supported} {once} {inheritPermission provider profile queued supported once}"
  for autoDelegate in [false, true] do
    for parentElevated in [false, true] do
      for supported in [false, true] do
        for readOnly in [false, true] do
          IO.println s!"child {autoDelegate} {parentElevated} {supported} {readOnly} {childPermission autoDelegate parentElevated supported readOnly}"
