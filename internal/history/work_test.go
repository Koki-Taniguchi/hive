package history

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

type workContext struct {
	Work    []Work          `json:"recent_work"`
	History json.RawMessage `json:"history"`
}

func TestWorkKeepsTheLatestTurnsAndCommands(t *testing.T) {
	var many []Command
	for range 200 {
		many = append(many, Command{Run: strings.Repeat("x", 100)})
	}
	many = append(many, Command{Run: "./send.sh p8.sh", Exit: 2})
	in := Input{Prompt: "ask", Turns: []Exchange{{User: "go"}}, Work: []Work{
		{Request: "dropped", Commands: many}, {Request: "first", Edited: []string{"a.go"}}, {Request: "empty"}, {Request: "last", Commands: many, Notes: []string{"found it"}},
	}}
	h, err := in.Prepare()
	var v workContext
	if err != nil || json.Unmarshal([]byte(h.Context), &v) != nil || len(v.Work) != 2 {
		t.Fatal(h, err)
	}
	last := v.Work[1]
	n := len(last.Commands)
	if v.Work[0].Request != "first" || last.Request != "last" || last.Notes[0] != "found it" || n < 20 || last.Older != 201-n || last.Commands[n-1] != many[200] {
		t.Fatal(v.Work)
	}
	if !strings.Contains(string(v.History), `"user":"go"`) || len(h.Context) > DefaultCap {
		t.Fatal(h)
	}
}

func TestWorkGivesWayToTheConversation(t *testing.T) {
	work := []Work{{Request: "r", Commands: []Command{{Run: strings.Repeat("c", 390)}}}}
	in := Input{Prompt: "ask", Turns: []Exchange{{User: "old"}, {User: "new", Assistant: strings.Repeat("a", 3700)}}, Limit: 4000}
	plain, err := in.Prepare()
	if err != nil || plain.Excerpt {
		t.Fatal(plain, err)
	}
	in.Work = work
	if h, err := in.Prepare(); err != nil || h != plain {
		t.Fatal("work turned the last exchange into an excerpt", h, err)
	}
	in.Limit = 2047 // a quarter is too little for a useful record
	in.Turns = in.Turns[:1]
	if h, err := in.Prepare(); err != nil || strings.Contains(h.Context, "recent_work") {
		t.Fatal(h, err)
	}
	in.Limit = 0
	in.Work = []Work{{Request: strings.Repeat("r", 20000), Edited: []string{"a.go"}}}
	if h, err := in.Prepare(); err != nil || strings.Contains(h.Context, "recent_work") {
		t.Fatal(h, err)
	}
	in.Work, in.Turns = work, nil
	if h, err := in.Prepare(); err != nil || h.Context != "" {
		t.Fatal("work without a conversation", h, err)
	}
}

func TestWorkAlwaysFitsProperty(t *testing.T) {
	testprop.Config{Cases: 300}.Check(t, func(a, b uint16, n uint8) bool {
		w := Work{Request: "問", Notes: []string{strings.Repeat("<", int(a)%600), "last"}}
		for i := range int(n) {
			w.Commands = append(w.Commands, Command{Run: strings.Repeat("&問", (int(b)+i)%130), Exit: i})
		}
		in := Input{Prompt: "p", Files: mention.Batch{}, Turns: []Exchange{{User: strings.Repeat("u", int(a)%3000)}, {User: "end"}},
			Work: []Work{w, w, w, w}, Limit: 1024 + int(b)%30000, Compacted: int(n) % 3}
		h, err := in.Prepare()
		return err == nil && json.Valid([]byte(h.Context)) && len(h.Context) <= in.Limit
	})
}
