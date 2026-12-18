package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestSequentialSteersIgnoreEarlierReplies(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
		defer cancel()
		w := liveWire{ctx: ctx, output: make(chan object, 1)}
		s := &steering{wire: w, message: func(id, text string) object { return object{"id": id, "text": text} }}
		defer s.close()
		last := ""
		for i := 1; i <= 32; i++ {
			id := fmt.Sprintf("hive-steer-%d", i)
			result := make(chan agent.Delivery, 1)
			go func() { d, _ := s.submit(ctx, "", "instruction"); result <- d }()
			select {
			case v := <-w.output:
				if v["id"] != id || v["text"] != "instruction" {
					t.Fatal(v, id)
				}
			case d := <-result:
				t.Fatal("request not sent", i, d)
			case <-ctx.Done():
				t.Fatal(ctx.Err())
			}
			s.resolve(last, agent.Rejected)
			s.resolve(id, agent.Accepted)
			if d := event(t, ctx, result); d != agent.Accepted {
				t.Fatal(i, d)
			}
			last = id
		}
	})
}

func TestNoControlAfterEarlyCompletion(t *testing.T) {
	codex := `{"id":1,"result":{}}
	{"id":2,"result":{"thread":{"id":"s"}}}
	{"method":"turn/started","params":{"threadId":"s","turn":{"id":"t"}}}
	{"method":"turn/completed","params":{"threadId":"s","turn":{"id":"t","status":"completed"}}}
	{"id":3,"result":{"turn":{"id":"t"}}}`
	pi := `{"type":"response","id":"state","success":true}
	{"type":"agent_settled"}
	{"type":"response","id":"turn","success":true}`
	for _, tc := range []struct {
		name, messages string
		want           int
	}{
		{"codex", codex, 0}, {"pi", pi, 0},
		{"pi", `{"type":"response","id":"state","success":true}
		{"type":"response","id":"turn","success":true}
		{"type":"response","id":"turn","success":true}
		{"type":"agent_settled"}`, 1},
	} {
		count := 0
		f := script(tc.messages)
		_, err := f.run(t, tc.name, agent.Request{Dir: "/p", Prompt: "go"}, agent.Hooks{Steering: func(agent.SteerFunc) { count++ }})
		if err != nil || count != tc.want {
			t.Fatal(tc.name, count, err)
		}
	}
}

func TestCodexMissingTurnOrThreadIdentity(t *testing.T) {
	begin := func(thread, id string) packet {
		return packet{Method: "turn/started", Params: json.RawMessage(fmt.Sprintf(`{"threadId":%q,"turn":{"id":%q}}`, thread, id))}
	}
	s := codexTurn{}
	if err := s.notice(begin("", "stale")); err != nil || s.turn != "" {
		t.Fatal(s.turn, err)
	}
	s.thread = "live"
	if err := s.notice(begin("live", "")); err == nil || !strings.Contains(err.Error(), "turn ID") {
		t.Fatal(err)
	}
	if err := s.notice(begin("live", "current")); err != nil || s.turn != "current" {
		t.Fatal(s.turn, err)
	}
}

func TestEmptyAndNullPayloadsFailClosed(t *testing.T) {
	for _, raw := range []string{"", "null", "  null\r\n", "broken"} {
		if decode(json.RawMessage(raw), new(object)) == nil {
			t.Fatal(raw)
		}
	}
	var n int
	if err := decode(json.RawMessage("1"), &n); err != nil || n != 1 {
		t.Fatal(n, err)
	}
}
