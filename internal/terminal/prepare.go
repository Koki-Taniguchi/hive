package terminal

import (
	"context"
	"io"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
)

// earlyStart asks the server once per message to start the CLI while the user
// is typing. The guess may be wrong: the message then starts its own CLI.
type earlyStart struct{ asked bool }

func (e *earlyStart) typed(ctx context.Context, c Client, text string, d dialogue, orch orchestratorState, opts submissionOptions) {
	text = strings.TrimSpace(text)
	if e.asked || c.API == nil || text == "" || strings.ContainsAny(text[:1], `/!\`) || d.fork || d.reuse != "" || d.access.plan || d.id == "" && (d.worktree || d.scratch) {
		return
	}
	e.asked = true
	go c.prepareTurn(ctx, text, d, orch, opts)
}

// prepareTurn works on copies, so it changes nothing that the user sees.
func (c Client) prepareTurn(ctx context.Context, text string, d dialogue, orch orchestratorState, opts submissionOptions) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	c.Out, c.Err = io.Discard, io.Discard
	d.files, opts.skipShell = mention.Batch{}, true
	var targets string
	if orch.enabled {
		_, targets, _ = c.routeOrchestrated(ctx, &d, &orch, text)
	}
	q, err := c.routeMessage(ctx, d, "", false)
	if err != nil || q.Op != host.Send || d.prepareSubmission(&q, opts) != nil {
		return
	}
	if targets != "" {
		q.Submit.Delegate, q.Submit.AutoDelegate, q.Submit.DelegateTargets = true, true, targets
	}
	q.Op, q.Background = host.Prepare, true
	_, _ = c.API.Call(ctx, q, host.Events{})
}
