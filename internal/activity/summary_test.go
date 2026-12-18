package activity

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestPortableSummary(t *testing.T) {
	if (Log{}).Summary() != nil {
		t.Fatal("empty")
	}
	l := Log{Limited: true, Items: []Item{
		{Kind: Command, State: Completed, ExitCode: new(0)},
		{Kind: Command, State: Failed, ExitCode: new(3)},
		{Kind: Read, State: Unknown}, {Kind: Search, State: Declined},
		{Kind: Delegate, State: Failed}, {Kind: MCP, State: Completed},
		{Kind: Edit, State: Interrupted}, {Kind: "private", State: Failed},
		{Kind: Other, State: "private"},
	}}
	v := l.Summary()
	want := &Summary{Limited: true, Calls: map[Kind]int{Command: 2, Read: 1, Edit: 1, Search: 1, MCP: 1, Delegate: 1, Other: 1},
		Problems: map[State]int{Failed: 2, Unknown: 1, Declined: 1, Interrupted: 1},
		LastExit: new(3), LastProblem: Edit, LastState: Interrupted}
	if !reflect.DeepEqual(v, want) {
		t.Fatal(v)
	}
	*v.LastExit = 1
	if *l.Items[1].ExitCode != 3 {
		t.Fatal("mutable alias")
	}
	l.Items = append(l.Items, Item{Kind: Command, State: Declined})
	if l.Summary().LastExit != nil {
		t.Fatal("obsolete command status")
	}
	b, _ := json.Marshal((Log{Items: l.Items[:1]}).Summary())
	if string(b) != `{"calls":{"command":1},"last_command_exit":0}` {
		t.Fatal(string(b))
	}
}
