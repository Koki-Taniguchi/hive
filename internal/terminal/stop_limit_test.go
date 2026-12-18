package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestRenderLimit(t *testing.T) {
	var w strings.Builder
	l := &agent.StopLimit{Kind: agent.SessionBudget}
	renderLimit(&w, l, "以前  ")
	if w.String() != "以前  usage limit reached (session budget)\n  reset time unknown\n" {
		t.Fatal(w.String())
	}
	w.Reset()
	x := time.Unix(0, 0)
	l.Windows = []agent.LimitWindow{{Name: "5h\n\u001b"}, {Name: "week", ResetsAt: &x}}
	renderFailure(&w, domain.Turn{Failure: "other", Reply: agent.Result{Usage: agent.Usage{Limit: l}}})
	if strings.ContainsAny(w.String(), "\x1b") || strings.Contains(w.String(), "other") || !strings.Contains(w.String(), `5h\n�  resets unknown`) || !strings.Contains(w.String(), "week  resets "+x.Local().Format(time.RFC3339)) {
		t.Fatal(w.String())
	}
}
