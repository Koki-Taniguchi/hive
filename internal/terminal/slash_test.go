package terminal

import (
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestMemoryCommandsCaptureOnlyTheRequestedScope(t *testing.T) {
	for arg, want := range map[string]host.Request{
		"":                       {Op: host.Notes},
		"list":                   {Op: host.Notes},
		"search two words":       {Op: host.Notes, Match: "two words"},
		"show rule":              {Op: host.Notes, Name: "rule"},
		"set rule keep  spacing": {Op: host.EditNote, Name: "rule", Value: new("keep  spacing")},
		"remove rule":            {Op: host.EditNote, Name: "rule"},
		"undo":                   {Op: host.EditNote, Undo: true},
		"auto on":                {Op: host.AutoMemory, Enable: true},
		"auto off":               {Op: host.AutoMemory},
	} {
		t.Run(arg, func(t *testing.T) {
			for _, scope := range []string{testProject, domain.GlobalMemory} {
				got, err := noteCommand(scope, arg)
				if scope == domain.GlobalMemory && want.Op == host.AutoMemory {
					if err == nil || got.Op != "" {
						t.Fatal("accepted global automatic writes", got)
					}
					continue
				}
				want.Project = scope
				if err != nil || !reflect.DeepEqual(got, want) {
					t.Fatal(got, err)
				}
			}
		})
	}
	for _, bad := range []string{"list all", "show", "search", "remove", "undo rule", "set", "set name", "auto", "auto idle", "other on", "unknown key value"} {
		if q, err := noteCommand(testProject, bad); err == nil || q.Op != "" {
			t.Fatal(bad, q, err)
		}
	}
}

func TestQueueCommandsDistinguishRequestIDAndBody(t *testing.T) {
	for arg, want := range map[string]host.Request{
		"":                    {Op: host.Queue, Thread: "t"},
		"list":                {Op: host.Queue, Thread: "t"},
		"pause":               {Op: host.ChangeQueue, Thread: "t", Change: usecase.QueueChange{Action: "pause"}},
		"resume":              {Op: host.ChangeQueue, Thread: "t", Change: usecase.QueueChange{Action: "resume"}},
		"cancel k":            {Op: host.ChangeQueue, Thread: "t", Change: usecase.QueueChange{Action: "cancel", Key: "k"}},
		"now k":               {Op: host.ChangeQueue, Thread: "t", Change: usecase.QueueChange{Action: "now", Key: "k"}},
		"edit k new  message": {Op: host.ChangeQueue, Thread: "t", Change: usecase.QueueChange{Action: "edit", Key: "k", Text: "new  message"}},
		"add new  message":    {Op: host.Enqueue, Submit: usecase.Submit{Thread: "t", Text: "new  message"}},
	} {
		t.Run(arg, func(t *testing.T) {
			if got, err := queueCommand("t", arg); err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal(got, err)
			}
			if got, err := queueCommand("", arg); err == nil || got.Op != "" {
				t.Fatal("missing thread", got, err)
			}
		})
	}
	for _, bad := range []string{"list k", "pause k", "resume k", "cancel", "now", "now k message", "cancel k message", "edit", "edit k", "add", "unknown k", "unknown k value"} {
		if got, err := queueCommand("t", bad); err == nil || got.Op != "" {
			t.Fatal(bad, got, err)
		}
	}
}

func TestSteeringRequiresAnExactRunAndABody(t *testing.T) {
	want := host.Request{Op: host.Steer, Key: "active", Submit: usecase.Submit{Thread: "t", Text: "keep  spacing"}}
	if got, err := steerCommand("t", "active keep  spacing"); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	for _, id := range []string{"", "t"} {
		for _, arg := range []string{"", "active", "active   ", " missing", "active message"} {
			if arg == "active message" && id != "" {
				continue
			}
			if got, err := steerCommand(id, arg); err == nil || got.Op != "" {
				t.Fatal(id, arg, got, err)
			}
		}
	}
}
