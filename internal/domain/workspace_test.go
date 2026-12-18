package domain

import "testing"

func TestProjectRemainsTheMemoryScope(t *testing.T) {
	th := Thread{ID: "one", Project: "/base"}
	if th.Dir() != th.Project || th.Workspace.Captures() || !(Workspace{Branch: "hive/x"}).Captures() || !(Workspace{Checkpoints: true}).Captures() {
		t.Fatal(th)
	}
	th.Workspace.Directory = "/isolated"
	if th.Dir() != "/isolated" || th.Project != "/base" {
		t.Fatal(th)
	}
}
