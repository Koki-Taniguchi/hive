package ipc

import (
	"context"
	"encoding/json"
	"net"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

// A start frame establishes which turn may ask for permission. Never forward
// an unverified or repeated receipt, including for a detached submission.
func TestRemoteRejectsStaleStartBeforeCallbacks(t *testing.T) {
	good := frame{Started: &domain.Effect{Thread: "thread", Key: "key"}}
	for _, tc := range []struct {
		name       string
		detach     bool
		frames     []frame
		wantStarts int
	}{
		{"wrong-thread", true, []frame{{Started: &domain.Effect{Thread: "other", Key: "key"}}}, 0},
		{"wrong-key", false, []frame{{Started: &domain.Effect{Thread: "thread", Key: "other"}}}, 0},
		{"repeated", false, []frame{good, good}, 1},
		{"early-text", false, []frame{{Text: "stale"}}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			a, b := net.Pipe()
			done := make(chan error, 1)
			go func() {
				defer b.Close()
				if err := json.NewDecoder(b).Decode(&command{}); err != nil {
					done <- err
					return
				}
				w := json.NewEncoder(b)
				for _, m := range tc.frames {
					if err := w.Encode(m); err != nil {
						done <- err
						return
					}
				}
				done <- nil
			}()
			r := Remote{dial: func(context.Context) (net.Conn, error) { return a, nil }}
			q := start("key")
			q.Submit.Project, q.Submit.Thread, q.Detach = "", "thread", tc.detach
			starts := 0
			result, err := r.Call(ctx, q, host.Events{
				Started: func(id, key string) { starts++ },
				Text:    func(string) { t.Error("unexpected text") },
			})
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			if err == nil || err.Error() != "invalid server frame" || result.Accepted != nil || starts != tc.wantStarts {
				t.Fatal(starts, result, err)
			}
		})
	}
}
