package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type sideTurn struct {
	scriptedTurn
	ask func(usecase.Submit, usecase.Progress) (usecase.Aside, error)
}

func (s sideTurn) Ask(_ context.Context, q usecase.Submit, _ []usecase.AsideExchange, p usecase.Progress, _ agent.Hooks) (usecase.Aside, error) {
	return s.ask(q, p)
}

func TestAskReportsOnlyTheAddressedThread(t *testing.T) {
	var l *Local
	var submitted usecase.Submit
	var seen usecase.Progress
	answer := usecase.Aside{Target: policy.Target{Provider: "a"}, Text: "answer"}
	check := func(thread string, want usecase.Progress) {
		t.Helper()
		q := Request{Op: Ask, Submit: usecase.Submit{Key: "why", Thread: thread, Text: "why?", Model: "m"}}
		r, err := l.Call(t.Context(), q, Events{})
		if err != nil || r.Aside == nil || !reflect.DeepEqual(*r.Aside, answer) || r.Outcome != nil {
			t.Fatal(r, err)
		}
		if submitted != q.Submit || !reflect.DeepEqual(seen, want) {
			t.Fatalf("%s: %+v %+v, want %+v", thread, submitted, seen, want)
		}
	}
	progress := func(thread string) usecase.Progress {
		return usecase.Progress{Run: "run-" + thread, Reply: "text of " + thread, Steps: []activity.Step{{Title: thread, Status: activity.StepDone}}, Actions: []string{"read " + thread + ".go: running"}}
	}
	start := func(thread string) {
		t.Helper()
		q := initial("run-" + thread)
		q.Submit.Thread = thread
		if _, err := l.Call(t.Context(), q, Events{}); err != nil {
			t.Fatal(err)
		}
	}
	port := sideTurn{ask: func(q usecase.Submit, p usecase.Progress) (usecase.Aside, error) {
		submitted, seen = q, p
		return answer, nil
	},
		send: func(_ context.Context, q usecase.Submit, h agent.Hooks) (usecase.Outcome, error) {
			h.Started(q.Thread, q.Key)
			h.Text("text of " + q.Thread)
			h.Activity(checklist(activity.EncodeSteps([]activity.Step{{Title: q.Thread, Status: activity.StepDone}})))
			h.Activity(event(1, activity.Read, activity.Running, "Read", "/p/"+q.Thread+".go"))
			if q.Thread == "one" {
				start("two") // runs inside the first turn, so both are active below
				check("two", usecase.Progress{})
			} else {
				for _, id := range []string{"one", "two"} {
					check(id, progress(id))
				}
				check("idle", usecase.Progress{})
			}
			return usecase.Outcome{}, nil
		}}
	l = New(Services{Turns: port})
	start("one")
	check("one", usecase.Progress{})
}

func TestAskReturnsTheServiceError(t *testing.T) {
	l := New(Services{Turns: sideTurn{ask: func(usecase.Submit, usecase.Progress) (usecase.Aside, error) {
		return usecase.Aside{}, domain.ErrMissing
	}}})
	if _, err := l.Call(t.Context(), Request{Op: Ask}, Events{}); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
}

type watchedTurn struct {
	scriptedTurn
	ask func([]usecase.AsideExchange, agent.Hooks) usecase.Aside
}

func (w watchedTurn) Ask(_ context.Context, _ usecase.Submit, earlier []usecase.AsideExchange, _ usecase.Progress, h agent.Hooks) (usecase.Aside, error) {
	return w.ask(earlier, h), nil
}

func TestAskCanBeWatched(t *testing.T) {
	want := []usecase.AsideExchange{{Question: "where?", Answer: "there"}}
	var details bool
	l := New(Services{Turns: watchedTurn{ask: func(earlier []usecase.AsideExchange, h agent.Hooks) usecase.Aside {
		if !slices.Equal(earlier, want) {
			t.Error(earlier)
		}
		details = h.Details
		h.Write("half")
		h.Activity(activity.Event{Tool: "Read", Input: "/p/a.go"})
		return usecase.Aside{Text: "answer"}
	}}})
	q := Request{Op: Ask, Earlier: want}
	var text string
	var tools []activity.Event
	watch := Events{Details: true, Text: func(s string) { text += s }, Activity: func(e activity.Event) { tools = append(tools, e) }}
	if r, err := l.Call(t.Context(), q, watch); err != nil || r.Aside.Text != "answer" || !details || text != "half" || len(tools) != 1 || tools[0].Input != "/p/a.go" {
		t.Fatal(r, err, details, text, tools)
	}
	// Details are of no use to a client that does not watch the calls.
	if _, err := l.Call(t.Context(), q, Events{Details: true}); err != nil || details {
		t.Fatal(err, details)
	}
	if _, err := l.Call(t.Context(), q, Events{Activity: watch.Activity}); err != nil || details {
		t.Fatal(err, details)
	}
}

// event is what a run without details reports for a call.
func event(n int, kind activity.Kind, state activity.State, tool, input string) (e activity.Event) {
	tr := activity.Trace{Observe: func(v activity.Event) { e = v }}
	tr.StartNamed("id", kind, tool, input)
	e.Item.Number, e.Item.State = n, state
	return e
}

func delegated(state activity.State, summary string) activity.Event {
	return activity.Event{Item: activity.Item{Number: 1, Kind: activity.Delegate, State: state}, Input: summary}
}

func checklist(raw string) activity.Event {
	return activity.Event{Item: activity.Item{Number: 9999, Kind: activity.Other, State: activity.Running}, Tool: "update_steps", Delta: true, Output: raw}
}

func observed(events ...activity.Event) usecase.Progress {
	live := new(stream)
	for _, e := range events {
		live.observe(e)
	}
	l := New(Services{})
	l.running[domain.Effect{Thread: "t", Key: "run"}] = runHandle{stream: live}
	return l.progress("t")
}

func TestObservedProgress(t *testing.T) {
	const steps = `[{"title":"Build","status":"in_progress"}]`
	build := []activity.Step{{Title: "Build", Status: activity.StepInProgress}}
	exit := func(e activity.Event, code int) activity.Event { e.Item.ExitCode = &code; return e }
	child := func(e activity.Event) activity.Event { e.Agent, e.Parent = "claude", 1; return e }
	delta := func(tool string) activity.Event { e := checklist(steps); e.Tool = tool; return e }
	command := event(1, activity.Command, activity.Running, "Bash", "go test ./...")
	for _, tc := range []struct {
		name    string
		events  []activity.Event
		steps   []activity.Step
		actions []string
	}{
		{"nothing", nil, nil, nil},
		{"checklist", []activity.Event{checklist(steps)}, build, nil},
		{"latest checklist", []activity.Event{checklist(`[{"title":"Old","status":"pending"}]`), checklist(steps)}, build, nil},
		{"malformed checklists", []activity.Event{checklist(steps), checklist("{"), checklist(""), checklist("[]"), checklist(`[{"title":"x","status":"bad"}]`)}, build, nil},
		{"other deltas", []activity.Event{delta("Bash"), delta(""), activity.Reconnecting(steps)}, nil, nil},
		{"completed", []activity.Event{command, exit(event(1, activity.Command, activity.Completed, "Bash", "go test ./..."), 0)}, nil, []string{"command Bash go test: completed"}},
		{"failed", []activity.Event{command, exit(event(1, activity.Command, activity.Failed, "Bash", "go test ./..."), 2)}, nil, []string{"command Bash go test: failed (exit 2)"}},
		{"only its own call", []activity.Event{command, event(2, activity.Edit, activity.Running, "Edit", "/p/a.go"), event(1, activity.Command, activity.Declined, "Bash", "go test ./...")}, nil, []string{"command Bash go test: declined", "edit a.go: running"}},
		{"same number of another kind", []activity.Event{command, event(1, activity.Read, activity.Completed, "Read", "/p/a.go")}, nil, []string{"command Bash go test: running", "read a.go: completed"}},
		{"delegate and its child", []activity.Event{
			delegated(activity.Running, "claude: review\nthe API"),
			child(event(1001, activity.Read, activity.Completed, "Read", "/p/a.go")),
			delegated(activity.Completed, ""),
		}, nil, []string{"delegate claude: review the API: completed", "claude read a.go: completed"}},
		{"a labeled delegate", []activity.Event{{Item: activity.Item{Number: 1, Kind: activity.Delegate, State: activity.Running}, Heading: activity.Heading{Tool: "Agent"}, Input: "a private prompt"}}, nil, []string{"delegate Agent: running"}},
		{"the CLI's own delegate", []activity.Event{event(1, activity.Delegate, activity.Running, "Agent", "a private prompt")}, nil, []string{"delegate Agent: running"}},
		{"numbers used again after a fallback", []activity.Event{command, event(1, activity.Command, activity.Running, "", "")}, nil, []string{"command: running"}},
		{"command known at the end", []activity.Event{event(1, activity.Command, activity.Running, "Bash", ""), event(1, activity.Command, activity.Completed, "Bash", "go test ./...")}, nil, []string{"command Bash go test: completed"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, want := observed(tc.events...), (usecase.Progress{Run: "run", Steps: tc.steps, Actions: tc.actions}); !reflect.DeepEqual(got, want) {
				t.Fatalf("got %+v want %+v", got, want)
			}
		})
	}
}

func TestProgressKeepsTheLatestCalls(t *testing.T) {
	var events []activity.Event
	var want []string
	for i := range maxActions + 5 {
		events = append(events, event(i+1, activity.Read, activity.Running, "Read", fmt.Sprintf("/p/f%02d.go", i+1)))
		want = append(want, fmt.Sprintf("read f%02d.go: running", i+1))
	}
	want = want[5:]
	// An update of the oldest kept call neither moves it nor evicts another.
	events = append(events, event(6, activity.Read, activity.Completed, "Read", "/p/f06.go"))
	want[0] = "read f06.go: completed"
	if got := observed(events...).Actions; len(got) != 40 || !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestProgressHoldsNoRawDetails(t *testing.T) {
	const raw = "curl -H 'Authorization: secret' https://host.example/secret"
	var events []activity.Event
	for i, e := range []activity.Event{
		event(0, activity.Command, activity.Running, "Bash", raw),
		event(0, activity.Command, activity.Running, "Bash", "zsh -lc \""+raw+"\""),
		event(0, activity.Command, activity.Running, "Bash", "TOKEN=secret ./run"),
		event(0, activity.Read, activity.Running, "Read", "/p/secret.go"),
		event(0, activity.Search, activity.Running, "Grep", "secret"),
		event(0, activity.MCP, activity.Running, "mcp__secret__secret", raw),
	} {
		e.Item.Number, e.Input = i+1, raw // as in a run with details
		events = append(events, e)
		e.Item.State, e.Output = activity.Completed, "secret"
		events = append(events, e)
		e.Delta = true
		events = append(events, e)
	}
	got := observed(events...)
	data, err := json.Marshal(got)
	if err != nil || strings.Contains(string(data), "secret") || strings.Contains(string(data), "Authorization") {
		t.Fatal(string(data), err)
	}
	if want := []string{"command Bash curl: completed", "command Bash curl: completed", "command Bash: completed", "read: completed", "search Grep: completed", "mcp: completed"}; !slices.Equal(got.Actions, want) {
		t.Fatal(got.Actions)
	}
}

type translatingTurn struct {
	scriptedTurn
	translate func(thread, project, language, text string) (usecase.Translation, error)
}

func (s translatingTurn) Translate(_ context.Context, thread, project, language, text string) (usecase.Translation, error) {
	return s.translate(thread, project, language, text)
}

func TestTranslate(t *testing.T) {
	l := New(Services{Turns: translatingTurn{translate: func(thread, project, language, text string) (usecase.Translation, error) {
		if text == "bad" {
			return usecase.Translation{}, domain.ErrMissing
		}
		return usecase.Translation{Text: strings.Join([]string{thread, project, language, text}, " ")}, nil
	}}})
	ask := func(text *string) (Response, error) {
		return l.Call(t.Context(), Request{Op: Translate, Thread: "t", Project: "/p", Language: "ja", Value: text}, Events{})
	}
	if r, err := ask(new("why")); err != nil || r.Translation == nil || r.Translation.Text != "t /p ja why" {
		t.Fatal(r, err)
	}
	if _, err := ask(new("bad")); !errors.Is(err, domain.ErrMissing) {
		t.Fatal(err)
	}
	if r, err := ask(nil); err == nil || r.Translation != nil {
		t.Fatal(r, err)
	}
}
