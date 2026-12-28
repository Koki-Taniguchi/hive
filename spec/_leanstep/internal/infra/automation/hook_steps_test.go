package automation

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"strconv"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/webhook"
	"github.com/Koki-Taniguchi/leanstep"
)

type hookEvent struct {
	name   string
	item   int
	closed bool
	out    string
}

func (e hookEvent) MarshalJSON() ([]byte, error) {
	args := map[string]any{"closed": e.closed, "out": e.out}
	switch e.name {
	case "disable":
		return json.Marshal(e.name)
	case "arrive":
		args["item"] = e.item
	}
	return json.Marshal(map[string]any{e.name: args})
}

type batchView struct {
	Items []int `json:"items"`
	Tries int   `json:"tries"`
}

type hookView struct {
	Window []int       `json:"window"`
	Held   []batchView `json:"held"`
	Turns  int         `json:"turns"`
}

func items(b webhook.PendingBatch) []int {
	out := []int{}
	for _, e := range b.Events {
		n, _ := strconv.Atoi(e.DeliveryID)
		out = append(out, n)
	}
	return out
}

func TestHookSteps(t *testing.T) {
	for window, seconds := range map[string]int{"none": 0, "window": 10} {
		t.Run(window, func(t *testing.T) {
			t.Parallel()
			model := leanstep.Start(t, "hook", window)
			random := func(r *rand.Rand) []hookEvent {
				out := make([]hookEvent, 1+r.IntN(12))
				for i := range out {
					outs := []string{"sent", "failed", "failed", "stopped"}
					out[i] = hookEvent{"arrive", r.IntN(6), r.IntN(3) == 0, outs[r.IntN(len(outs))]}
					if n := r.IntN(8); n == 0 {
						out[i].name, out[i].closed = "disable", false
					} else if n < 5 {
						out[i].name = "flush"
					}
				}
				return out
			}
			// A window that closes with a repeated delivery is still there
			// when the user disables the webhook.
			late := func(*rand.Rand) []hookEvent {
				return []hookEvent{{"arrive", 1, false, "sent"}, {"arrive", 1, true, "sent"}, {name: "disable"}, {"flush", 0, false, "sent"}}
			}
			replay := func(events []hookEvent) (out []hookView, err error) {
				started := map[string]bool{} // as the journal does for each key
				var stop context.CancelFunc
				var result string
				b := newHookBench(t, seconds, func(_ context.Context, req DispatchRequest) (DispatchResult, error) {
					started[req.Key] = true
					switch result {
					case "failed":
						return DispatchResult{}, errors.New("no")
					case "stopped":
						stop()
						return DispatchResult{}, context.Canceled
					}
					return DispatchResult{ThreadID: "thr"}, nil
				})
				for _, e := range events {
					ctx, cancel := context.WithCancel(t.Context())
					stop, result = cancel, e.out
					if e.closed {
						b.now = b.now.Add(11 * time.Second)
					}
					enable := func(on bool) {
						if _, enableErr := b.store.SetEnabled(ctx, b.hook.ID, on, b.now); enableErr != nil {
							err = enableErr
						}
					}
					receiver := b.restart(b.Dispatch.(dispatchFunc)) // which knows only what is saved
					switch e.name {
					case "arrive":
						b.WebhookReceiver = receiver
						b.deliver(t, ctx, strconv.Itoa(e.item))
					case "disable":
						enable(false)
						_, err = receiver.FlushDue(ctx)
						enable(true)
					case "flush":
						if _, err = receiver.FlushDue(ctx); errors.Is(err, context.Canceled) {
							err = nil
						}
					}
					cancel()
					if err != nil {
						return nil, err
					}
					doc, err := b.store.readDoc()
					if err != nil {
						return nil, err
					}
					v := hookView{Window: []int{}, Held: []batchView{}, Turns: len(started)}
					for _, p := range doc.PendingBatches {
						v.Window = items(p)
					}
					for _, h := range doc.OfflineQueue {
						v.Held = append(v.Held, batchView{items(h.Batch), h.Tries})
					}
					out = append(out, v)
				}
				return out, nil
			}
			leanstep.Random(t, model, 1, 1, late, replay)
			leanstep.Random(t, model, 1, 100, random, replay)
		})
	}
}
