package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// restarts gives every new process the next recording.
type restarts struct {
	wires []string
	sent  []object
	calls int
}

func (f *restarts) Exchange(ctx context.Context, l Launch, fn func(Wire) error) error {
	wire := script(f.wires[f.calls])
	f.calls++
	err := wire.Exchange(ctx, l, fn)
	f.sent = append(f.sent, wire.sent...)
	return err
}

const (
	hello      = `{"id":1,"result":{"userAgent":"codex"}}`
	noConfig   = hello + `{"id":2,"error":{"code":-32603,"message":"failed to load\n configuration","data":"disk busy"},"mcp_servers":0}`
	codexReply = `{"id":1,"result":{"userAgent":"codex"}}` +
		`{"id":2,"result":{"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"t","ephemeral":true}}}` +
		`{"id":3,"result":{"turn":{"id":"T"}}}` +
		`{"method":"item/completed","params":{"threadId":"t","turnId":"T","item":{"type":"agentMessage","id":"a","text":"OK"}}}` +
		`{"method":"turn/completed","params":{"threadId":"t","turn":{"id":"T","status":"completed"}}}`
	noTurn = `{"id":1,"result":{"userAgent":"codex"}}` +
		`{"id":2,"result":{"approvalPolicy":"on-request","approvalsReviewer":"user","sandbox":{"type":"readOnly","networkAccess":false},"thread":{"id":"t","ephemeral":true}}}` +
		`{"id":3,"error":{"code":-32603,"message":"private"}}`
)

func TestCodexStartsAgainAfterAnInternalError(t *testing.T) {
	const reason = "config/read rejected by provider (code -32603): failed to load configuration · disk busy"
	for name, tc := range map[string]struct {
		wires []string
		calls int
		text  string
		err   string
		waits time.Duration
	}{
		"recovers":      {[]string{noConfig, noConfig, codexReply}, 3, "OK", "", 2500 * time.Millisecond},
		"gives up":      {[]string{noConfig, noConfig, noConfig}, 3, "", reason, 2500 * time.Millisecond},
		"other code":    {[]string{strings.Replace(noConfig, "-32603", "-32602", 1)}, 1, "", "config/read rejected by provider (code -32602)", 0},
		"after sending": {[]string{noTurn}, 1, "", "turn/start rejected by provider (code -32603)", 0},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &restarts{wires: tc.wires}
				conn, err := New(f, nil).Resolve("codex", "")
				if err != nil {
					t.Fatal(err)
				}
				var notices []string
				began := time.Now()
				out, err := conn.Driver.Run(t.Context(), request(), agent.Hooks{Activity: func(e activity.Event) {
					if e.Reconnecting() {
						notices = append(notices, e.Output)
					}
				}})
				got := ""
				if err != nil {
					got = err.Error()
				}
				if got != tc.err || out.Text != tc.text || f.calls != tc.calls || time.Since(began) != tc.waits || len(notices) != 2*(tc.calls-1) {
					t.Fatalf("%q %q, %d calls, %s, %q", got, out.Text, f.calls, time.Since(began), notices)
				}
				if tc.calls > 1 && notices[0] != "codex did not start. Retry 1 of 2 in 500ms" {
					t.Error(notices)
				}
			})
		})
	}
}

func TestStartRetryStopsWithTheTurn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		f := &restarts{wires: []string{noConfig}}
		conn, _ := New(f, nil).Resolve("codex", "")
		if _, err := conn.Driver.Run(ctx, request(), agent.Hooks{}); err == nil || f.calls != 1 {
			t.Fatal(err, f.calls)
		}
	})
}

func TestFailureDetail(t *testing.T) {
	for _, tc := range [][3]string{
		{`"a\u001b[31m\n b"`, `null`, "a [31m b"},
		{`"same"`, `"same"`, "same"},
		{``, `{"path":"/x"}`, `{"path":"/x"}`},
		{`"bad line: api_key = \"abcd1234efgh\""`, ``, "details hidden, they may contain a credential"},
		{`"` + strings.Repeat("あ", 200) + `"`, ``, strings.Repeat("あ", 133) + "…"},
	} {
		if got := failureDetail(json.RawMessage(tc[0]), json.RawMessage(tc[1])); got != tc[2] {
			t.Errorf("%s %s: %q", tc[0], tc[1], got)
		}
	}
}
