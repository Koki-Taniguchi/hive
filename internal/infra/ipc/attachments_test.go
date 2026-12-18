package ipc

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestSendSnapshotThroughWire(t *testing.T) {
	q := start("snapshot")
	const selected = `[{"path":"not-on-server.go","first_line":7,"last_line":9,"comment":"review","text":"local-only\n"}]`
	if err := json.Unmarshal([]byte(`{"directory":"/tmp","items":`+selected+`}`), &q.Submit.Files); err != nil {
		t.Fatal(err)
	}
	ctx, remote := setup(t, func(_ context.Context, req agent.Request, _ agent.Hooks) (agent.Result, error) {
		if !req.Ephemeral || req.Prompt != "hello" || req.Context != `{"files":`+selected+"}" {
			t.Error(req)
		}
		return agent.Result{Text: "reviewed"}, nil
	})
	for _, replay := range []bool{false, true} {
		r := call(t, ctx, remote, q)
		raw, err := json.Marshal(r)
		if err != nil || strings.Contains(string(raw), "local-only") || r.Outcome == nil || r.Outcome.Replayed != replay || len(r.Outcome.Turn.Files) != 1 || r.Outcome.Turn.Files[0].String() != "not-on-server.go#L7-L9" {
			t.Fatal(string(raw), err)
		}
	}
	c, err := remote.dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := json.NewEncoder(c).Encode(command{Version: 5, Token: remote.token, Request: q}); err != nil {
		t.Fatal(err)
	}
	var f frame
	if err := json.NewDecoder(c).Decode(&f); err != nil || !strings.Contains(f.Error, "version") {
		t.Fatal(f, err)
	}
}
