package terminal

import (
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestThreadCommandTargetsOneThreadAndOptionalTurn(t *testing.T) {
	for line, want := range map[string]host.Request{
		"/git":            {Op: host.Inspect, Thread: "t", Inspection: domain.Inspection{Action: "status"}},
		"/diff":           {Op: host.Inspect, Thread: "t", Inspection: domain.Inspection{Action: "diff"}},
		"/diff run":       {Op: host.Inspect, Thread: "t", Inspection: domain.Inspection{Action: "diff", Source: "turn"}, Key: "run"},
		"/compact":        {Op: host.Compact, Thread: "t"},
		"/context":        {Op: host.Context, Thread: "t"},
		"/history":        {Op: host.Show, Thread: "t"},
		"/stop run":       {Op: host.Stop, Thread: "t", Key: "run"},
		"/rewind run":     {Op: host.Rewind, Thread: "t", Key: "run"},
		"/fork new  task": {Op: host.Send, Submit: usecase.Submit{Parent: "t", Text: "new  task"}},
	} {
		t.Run(line, func(t *testing.T) {
			d := dialogue{id: "t", access: permissionChoice{saved: policy.Auto}, busy: "queue"}
			before := d
			got, err := d.threadCommand(split(line))
			if err != nil || d != before || !reflect.DeepEqual(got, want) {
				t.Fatal(d, got, err)
			}
			d.id = ""
			if got, err = d.threadCommand(split(line)); err == nil || !reflect.DeepEqual(got, host.Request{}) {
				t.Fatal("missing thread", got, err)
			}
		})
	}
}

func TestInvalidThreadCommandsHaveNoEffect(t *testing.T) {
	for _, line := range []string{"/compact extra", "/stop", "/git extra", "/context extra", "/history extra", "/rewind", "/other"} {
		d := dialogue{id: "t", access: permissionChoice{next: policy.Auto}}
		before := d
		if got, err := d.threadCommand(split(line)); err == nil || d != before || !reflect.DeepEqual(got, host.Request{}) {
			t.Error(line, got, err, d)
		}
	}
	d := dialogue{}
	if q, err := d.threadCommand("/fork", ""); err == nil || d.fork || q.Op != "" {
		t.Fatal(d, q, err)
	}
}

func TestDeferredForkCarriesOnlyPlanMode(t *testing.T) {
	for _, plan := range []bool{false, true} {
		d := dialogue{id: "a", dir: "/a", provider: "claude", access: permissionChoice{next: policy.Bypass, saved: policy.Auto, plan: plan}}
		want := dialogue{id: "a", dir: "/a", provider: "claude", fork: true, access: permissionChoice{plan: plan}}
		if q, err := d.threadCommand("/fork", ""); err != nil || d != want || !reflect.DeepEqual(q, host.Request{}) {
			t.Fatal(q, err, d)
		}
		if q, err := d.threadCommand("/compact", ""); err == nil || d != want || q.Op != "" {
			t.Fatal(q, err, d)
		}
	}
}
