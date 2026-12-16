package terminal

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"hive/internal/agent"
	"hive/internal/host"
	"hive/internal/usecase"
)

const commands = `/new [provider]   新しいスレッド     /threads          一覧
/open ID          別の会話を開く     /history          履歴を表示
/provider 名前    次の接続先を変更   /model 名前       次のモデルを変更
/memory on|off    メモの共有を切替   /memory list      メモを表示
/usage            使用量を表示       /clear            次回から文脈をリセット
/bg 本文          常駐中に別送       /stop リクエストID  現在のスレッドで停止
/quit             終了               //で始めると先頭の / を本文として送信
`

func readLine(ctx context.Context, in *bufio.Reader) (string, error) {
	type input struct {
		s   string
		err error
	}
	ch := make(chan input, 1)
	go func() {
		var b strings.Builder
		for {
			line, more, err := in.ReadLine()
			if err != nil {
				ch <- input{err: err}
				return
			}
			if b.Len()+len(line) > 4*120_000 {
				ch <- input{err: errors.New("input too large")}
				return
			}
			b.Write(line)
			if !more {
				ch <- input{s: b.String()}
				return
			}
		}
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case v := <-ch:
		return v.s, v.err
	}
}

func (c Client) repl(ctx context.Context, dir string, in *bufio.Reader) error {
	fmt.Fprintf(c.Out, "hive  %s  /help で操作一覧\n", field(dir))
	var id, model string
	provider := "codex"
	share := false
	events := host.Events{Confirm: func(ctx context.Context, a agent.Approval) bool {
		fmt.Fprintf(c.Err, "\n【承認要求 %s】\n%q\n%q\n今回のみ許可するには yes を入力 > ", field(a.Run), a.Action, a.Details)
		line, err := readLine(ctx, in)
		return err == nil && line == "yes"
	}}
	for ctx.Err() == nil {
		label := id
		if label == "" {
			label = "新規"
		}
		choice := provider
		if model != "" {
			choice += "/" + model
		}
		if share {
			choice += " +メモ"
		}
		fmt.Fprintf(c.Out, "[%s %s] › ", field(label), field(choice))
		line, err := readLine(ctx, in)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(line) == "" {
			continue
		}
		var q host.Request
		cmd, arg := split(line)
		switch cmd {
		case "/quit", "/exit":
			return nil
		case "/help":
			fmt.Fprint(c.Out, commands)
			continue
		case "/new":
			id, model, share = "", "", false
			if arg != "" {
				provider = arg
			}
			continue
		case "/threads":
			q.Op = host.List
		case "/open":
			q.Op, q.Thread = host.Show, arg
		case "/provider", "/model":
			if arg == "" {
				fmt.Fprintln(c.Err, "名前を指定してください")
				continue
			}
			if cmd == "/provider" {
				provider, model = arg, ""
			} else {
				model = arg
			}
			continue
		case "/history":
			q.Op, q.Thread = host.Show, id
		case "/clear":
			q.Op, q.Thread = host.Clear, id
		case "/stop":
			q.Op, q.Thread, q.Key = host.Stop, id, arg
		case "/usage":
			q.Op, q.Thread = host.Usage, id
		case "/memory":
			switch arg {
			case "on", "off":
				share = arg == "on"
				continue
			case "list", "":
				q.Op, q.Project = host.Notes, dir
			default:
				fmt.Fprintln(c.Err, "/memory on|off|list")
				continue
			}
		default:
			switch {
			case cmd == "/bg":
				q.Detach = true
				line = arg
			case strings.HasPrefix(line, "//"):
				line = line[1:]
			case strings.HasPrefix(line, "/"):
				fmt.Fprintln(c.Err, "未対応の操作です。/help で一覧を表示できます")
				continue
			}
			q.Op = host.Send
			q.Submit = usecase.Submit{Thread: id, Key: newID(), Provider: provider, Model: model, IncludeMemory: share, Text: line}
			if id == "" {
				q.Submit.Project = dir
			}
		}
		r, err := c.call(ctx, q, false, &events)
		if err != nil {
			fmt.Fprintln(c.Err, "hive:", Safe(err.Error()))
			continue
		}
		if r.Timeline != nil && cmd == "/open" {
			t := r.Timeline.Thread
			id, dir, provider, model, share = t.ID, t.Project, t.Target.Provider, t.Target.Model, false
		}
		if r.Accepted != nil {
			id = r.Accepted.Thread
		}
		if r.Outcome != nil {
			t := r.Outcome.Turn
			id, provider, model = t.At.Thread, t.At.Target.Provider, t.At.Target.Model
		}
	}
	return ctx.Err()
}
