package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

type liveWire struct {
	ctx    context.Context
	input  chan string
	output chan object
	fail   error
}

func (w liveWire) Send(v any) error {
	if w.fail != nil {
		return w.fail
	}
	select {
	case w.output <- v.(object):
		return nil
	case <-w.ctx.Done():
		return w.ctx.Err()
	}
}

func (w liveWire) Receive(v any) error {
	select {
	case b := <-w.input:
		return json.Unmarshal([]byte(b), v)
	case <-w.ctx.Done():
		return w.ctx.Err()
	}
}

func event[T any](t *testing.T, ctx context.Context, ch <-chan T) T {
	t.Helper()
	select {
	case x := <-ch:
		return x
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		var zero T
		return zero
	}
}

func TestLiveSteering(t *testing.T) {
	for _, tc := range []struct {
		provider string
		response string
		want     agent.Delivery
	}{
		{"codex", `{"id":"hive-steer-1","result":{"turnId":"T"}}`, agent.Accepted},
		{"codex", `{"id":"hive-steer-1","result":{"turnId":"different"}}`, agent.Unknown},
		{"codex", `{"id":"hive-steer-1","error":{"code":-32600}}`, agent.Rejected},
		{"codex", "", agent.Unknown},
		{"pi", `{"id":"hive-steer-1","type":"response","command":"steer","success":true,"data":{"disposition":"queued"}}`, agent.Queued},
		{"pi", `{"id":"hive-steer-1","type":"response","command":"steer","success":true,"data":{"disposition":"handled"}}`, agent.Rejected},
		{"pi", `{"id":"hive-steer-1","type":"response","command":"steer","success":false}`, agent.Rejected},
		{"pi", `{"id":"hive-steer-1","type":"response","command":"prompt","success":true,"data":{"disposition":"queued"}}`, agent.Unknown},
		{"pi", "", agent.Unknown},
	} {
		t.Run(tc.provider+"-"+string(tc.want), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
				defer cancel()
				w := liveWire{ctx: ctx, input: make(chan string, 10), output: make(chan object, 10)}
				hook := make(chan agent.SteerFunc, 1)
				done := make(chan error, 1)
				h := agent.Hooks{Steering: func(f agent.SteerFunc) { hook <- f }}
				out := &answer{}
				req := agent.Request{Key: "original", Dir: "/project", Prompt: "work"}
				run, prelude := codexRun, 5
				if tc.provider == "codex" {
					w.input <- `{"id":1,"result":{"userAgent":"codex"}}`
					w.input <- codexConfig
					w.input <- `{"id":3,"result":{"thread":{"id":"native"}}}`
					w.input <- `{"id":4,"result":{"turn":{"id":"T"}}}`
				} else {
					run, prelude = piRun, 2
					w.input <- `{"type":"response","id":"state","success":true}`
					w.input <- `{"type":"response","id":"turn","success":true,"data":{"disposition":"started"}}`
				}
				go func() { done <- run(w, req, h, out) }()
				steer := event(t, ctx, hook)
				for range prelude {
					event(t, ctx, w.output)
				}
				delivery := make(chan agent.Delivery, 1)
				go func() {
					status, err := steer(ctx, "caller", "方向を変更\nsecond line")
					if err != nil {
						t.Error(err)
					}
					delivery <- status
				}()
				request := event(t, ctx, w.output)
				want := object{"type": "steer", "id": "hive-steer-1", "message": "方向を変更\nsecond line"}
				if tc.provider == "codex" {
					want = object{"method": "turn/steer", "id": "hive-steer-1", "params": object{
						"threadId": "native", "expectedTurnId": "T", "input": []object{{"type": "text", "text": "方向を変更\nsecond line"}},
					}}
				}
				if !reflect.DeepEqual(request, want) {
					t.Fatal(request)
				}
				if status, err := steer(ctx, "concurrent", "no"); err == nil || status != agent.Rejected {
					t.Fatal(status, err)
				}
				if tc.provider == "codex" {
					w.input <- `{"id":"late","result":{"turnId":"T"}}`
					w.input <- `{"method":"item/agentMessage/delta","params":{"threadId":"native","turnId":"T","itemId":"a","delta":"reply"}}`
					w.input <- `{"id":"hive-steer-1","method":"item/commandExecution/requestApproval","params":{"threadId":"native","turnId":"T","command":"ls","cwd":"/x"}}`
					if ack := event(t, ctx, w.output); ack["result"].(object)["decision"] != "decline" {
						t.Fatal(ack)
					}
				} else {
					w.input <- `{"id":"late","type":"response","command":"steer","success":true,"data":{"disposition":"queued"}}`
					w.input <- `{"type":"message_update","assistantMessageEvent":{"type":"text_delta","delta":"reply"}}`
				}
				if tc.response != "" {
					w.input <- tc.response
				}
				if tc.provider == "codex" {
					w.input <- `{"method":"turn/completed","params":{"threadId":"native","turn":{"id":"T","status":"completed"}}}`
				} else {
					w.input <- `{"type":"agent_settled"}`
				}
				if got := event(t, ctx, delivery); got != tc.want {
					t.Fatal(got, tc.want)
				}
				if err := event(t, ctx, done); err != nil || out.body.String() != "reply" {
					t.Fatal(out.body.String(), err)
				}
				if status, err := steer(ctx, "stale", "later"); err == nil || status != agent.Rejected || len(w.output) != 0 {
					t.Fatal(status, err, len(w.output))
				}
			})
		})
	}
}

func TestControlLossAndCancellation(t *testing.T) {
	synctest.Test(t, testControlLossAndCancellation)
}

func testControlLossAndCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	message := func(id, text string) object { return object{"id": id} }
	s := steering{wire: liveWire{fail: io.ErrClosedPipe}, message: message}
	if status, err := s.submit(ctx, "", ""); status != agent.Unknown || !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(status, err)
	}
	if !s.closed || s.pending != nil {
		t.Fatal("write failure retained a pending request")
	}
	w := liveWire{ctx: ctx, output: make(chan object)}
	c := steering{wire: w, message: message}
	result := make(chan error, 1)
	go func() {
		d, err := c.submit(ctx, "", "")
		if d != agent.Unknown || !errors.Is(err, context.Canceled) {
			err = fmt.Errorf("%v %v", d, err)
		} else {
			err = nil
		}
		result <- err
	}()
	event(t, ctx, w.output)
	cancel()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if !c.closed || c.pending != nil {
		t.Fatal("cancellation retained a pending request")
	}
	c.resolve("hive-steer-1", agent.Accepted)
	if d, err := c.submit(ctx, "", ""); d != agent.Rejected || !errors.Is(err, context.Canceled) {
		t.Fatal(d, err)
	}
}
