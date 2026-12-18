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

	st := c.style()
	fmt.Fprintf(c.Err, "\n%s\n%q\n", st.boldYellow(fmt.Sprintf("【承認要求 %s】", field(a.Run))), a.Action)
	if a.Action == agent.FileChangeAction {
		for row := range strings.SplitSeq(a.Details, "\n") {
			fmt.Fprintf(c.Err, "%s %s\n", st.dim("│"), st.diffLine(row))
		}
	} else {
		fmt.Fprintf(c.Err, "%q\n", a.Details)
	}
	if dec, ok := c.reviewOverlay(ctx, in, a); ok {
		return dec
	}
	if a.Feedback {
		fmt.Fprintln(c.Err, st.dim("no または空欄で拒否。ほかの文は拒否理由として Claude に渡します。"))
	}
	fmt.Fprint(c.Err, st.boldYellow("今回のみ許可するには yes を入力 > "))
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
