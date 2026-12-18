package terminal

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func (c Client) ask(ctx context.Context, in lineReader, q agent.Question) []string {
	if ctx.Err() != nil || !q.Valid() {
		return nil
	}
	st := c.style()
	fmt.Fprintf(c.Err, "\n%s %s\n%s\n", st.boldCyan(fmt.Sprintf("【質問 %s · %s】", field(q.Run), field(q.Origin))), st.bold(field(q.Header)), field(q.Text))
	for i, o := range q.Options {
		fmt.Fprintf(c.Err, "  %s %q  %s\n", st.bold(fmt.Sprintf("%d.", i+1)), o.Label, st.dim(field(o.Description)))
	}
	fmt.Fprintln(c.Err, st.dim("空欄で質問全体を辞退します。秘密情報は入力しないでください。"))
	if q.ConfirmSend {
		fmt.Fprintln(c.Err, st.yellow("Codex は外部アプリの操作確認にもこの形式を使います。回答の送信前に再確認します。"))
	}
	if values, ok := c.askOverlay(ctx, in, q); ok {
		return values
	}
	hint := "回答"
	if len(q.Options) != 0 {
		hint = "番号"
		if q.Multiple {
			hint += "（複数は 1,2 のように指定）"
		}
		if q.Freeform {
			hint += " または =自由記述"
		}
	}
	for ctx.Err() == nil {
		fmt.Fprint(c.Err, hint, " > ")
		line, err := in.ReadLine(ctx)
		if err != nil || ctx.Err() != nil || strings.TrimSpace(line) == "" || line == "\x1b" {
			return nil
		}
		values := parseAnswer(q, line)
		if len(values) == 0 {
			fmt.Fprintln(c.Err, "回答を確認してください。")
			continue
		}
		if q.ConfirmSend {
			fmt.Fprintf(c.Err, "Codex に %q を送るには yes を入力 > ", values)
			if confirm, err := in.ReadLine(ctx); err != nil || ctx.Err() != nil || confirm != "yes" {
				return nil
			}
		}
		return values
	}
	return nil
}

func parseAnswer(q agent.Question, line string) []string {
	if len(q.Options) == 0 {
		return q.Check([]string{line})
	}
	if text, ok := strings.CutPrefix(line, "="); ok && q.Freeform {
		return q.Check([]string{text})
	}
	var values []string
	for part := range strings.SplitSeq(line, ",") {
		id := strings.TrimSpace(part)
		n, err := strconv.Atoi(id)
		if err != nil || n < 1 || n > len(q.Options) || strconv.Itoa(n) != id || len(values) >= len(q.Options) {
			return nil
		}
		values = append(values, q.Options[n-1].Label)
	}
	return q.Check(values)
}
