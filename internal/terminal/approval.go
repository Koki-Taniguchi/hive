package terminal

import (
	"context"
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// An approval consumes exactly one line. End of input or a cancelled
// interaction must never release a command, even if a partial answer exists.
func (c Client) review(ctx context.Context, in lineReader, a agent.Approval) agent.Decision {
	if ctx.Err() != nil {
		return agent.Decision{}
	}

	fmt.Fprintf(c.Err, "\n【承認要求 %s】\n%q\n", field(a.Run), a.Action)
	if a.Action == agent.FileChangeAction {
		for row := range strings.SplitSeq(a.Details, "\n") {
			fmt.Fprintln(c.Err, "│", Safe(row))
		}
	} else {
		fmt.Fprintf(c.Err, "%q\n", a.Details)
	}
	if a.Feedback {
		fmt.Fprintln(c.Err, "no または空欄で拒否。ほかの文は拒否理由として Claude に渡します。")
	}
	fmt.Fprint(c.Err, "今回のみ許可するには yes を入力 > ")
	line, err := in.ReadLine(ctx)
	if err != nil || ctx.Err() != nil {
		return agent.Decision{}
	}
	if line == "yes" {
		return agent.Decision{Allow: true}
	}
	if !a.Feedback || line == "no" {
		return agent.Decision{}
	}
	return a.Check(agent.Decision{Message: line})
}
