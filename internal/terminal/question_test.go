package terminal

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestQuestionScreen(t *testing.T) {
	q := agent.Question{Run: "a", Origin: "test", Text: "Which?\n\x1b[2J", Header: "Choices", Multiple: true, Options: []agent.Option{{Label: "a", Description: "one\x1b]8;;"}, {Label: "b", Description: "two\nconfirm?"}}}
	for _, tt := range []struct {
		in                       string
		multi, freeform, confirm bool
		want                     []string
	}{
		{"1\n", false, false, false, []string{"a"}},
		{"2, 1\n", true, false, false, []string{"b", "a"}},
		{"1,2\nyes\n", true, false, true, []string{"a", "b"}},
		{"2\nno\n", false, false, true, nil}, {"1\nYES\n", false, false, true, nil}, {"1\nyes \n", false, false, true, nil},
		{"2\n", false, false, true, nil}, {"1, 1\n\n", true, false, false, nil},
		{"0\n-1\n+1\n01\n3\nxx\n1,2,1\n=invalid\n1,2\n2\n", false, false, false, []string{"b"}},
		{"=1\n", false, true, false, []string{"1"}},
		{"=some other answer\n", true, true, false, []string{"some other answer"}},
		{"", true, true, false, nil}, {"\n", true, true, false, nil}, {"\x1b\n", true, true, false, nil},
	} {
		var b bytes.Buffer
		q.Multiple, q.Freeform, q.ConfirmSend = tt.multi, tt.freeform, tt.confirm
		v := (Client{Err: &b}).ask(t.Context(), script(t, tt.in), q)
		if !slices.Equal(v, tt.want) || strings.Contains(b.String(), "\x1b") || strings.Contains(b.String(), "\nconfirm?") || !strings.Contains(b.String(), "Choices") || strings.Contains(b.String(), "yes") != tt.confirm {
			t.Fatalf("input %q got %v %q", tt.in, v, b.String())
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if (Client{}).ask(ctx, nil, q) != nil || (Client{}).ask(t.Context(), nil, agent.Question{}) != nil {
		t.Fatal("bad input")
	}
}

func TestREPLQuestionReadsExactlyOneLine(t *testing.T) {
	calls := 0
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		calls++
		v := h.Input(ctx, agent.Question{Run: "test", Origin: "claude", Freeform: true, Text: "Choose?"})
		if !slices.Equal(v, []string{"first answer"}) {
			t.Fatal(v)
		}
		return answerFor(q, domain.Turn{Status: domain.Completed}), nil
	})
	if n, _, log := client(t, api, "start\nfirst answer\n/exit\n", true); n != 0 || calls != 1 || !strings.Contains(log, "Choose?") {
		t.Fatal(n, log, calls)
	}
}
