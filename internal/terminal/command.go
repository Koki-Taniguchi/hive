// Package terminal parses CLI commands and renders plain terminal text.
// It knows the host contract, not the storage format or provider protocols.
package terminal

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"hive/internal/domain"
	"hive/internal/host"
)

const Help = `hive [ディレクトリ]                       対話を開始（/help で操作一覧）
hive serve                                ローカルサーバーを常駐
hive providers                            この端末で CLI を検出
hive upgrade [--dry-run] [--json] [名前...]  CLI を一括・個別に更新
hive thread start [オプション] [パス] 本文
hive thread send  [オプション] ID 本文
hive thread list | show ID | clear ID
hive thread configure [--provider 名前] [--model 名前] ID
hive thread stop ID リクエストID          常駐中のその実行だけを停止
hive usage [ID]                            記録した直近の使用量
hive memory list | set 名前 本文 | remove 名前

start / send のオプション
  --provider codex|claude|agy|pi   初期値 codex。Pi は会話のみ
  --model 名前                     Default で CLI の既定に戻す
  --request-id ID                  同じ操作の再送に使用
  --memory                         プロジェクトメモを共有
  --handoff                        保存済み履歴で新しいセッションを使用
  --history-budget 数値            引き継ぎ量の上限（1024〜64000、既定16000）
  --detach                         受理直後に戻る（hive serve が必要）
  本文に - を指定すると標準入力を使用。承認要求は対話画面以外では拒否。
thread / usage / memory は --json 対応。オプションは位置引数の前に指定。
memory の対象はカレントディレクトリ。--project パス で変更。
`

type Client struct {
	API         host.Executor
	In          io.Reader
	Out, Err    io.Writer
	Interactive bool
}

func newID() string {
	var b [16]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
func project(path string) (string, error) {
	if path == "" {
		path = "."
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	abs, err = filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", err
	}
	if !info.IsDir() || !utf8.ValidString(abs) {
		return "", errors.New("有効なプロジェクトディレクトリを指定してください")
	}
	return abs, nil
}

func content(in io.Reader, value string) (string, error) {
	if value != "-" {
		return value, nil
	}
	const max = 4 * 120_000
	data, err := io.ReadAll(io.LimitReader(in, max+1))
	if err != nil {
		return "", err
	}
	if len(data) > max || !utf8.Valid(data) {
		return "", errors.New("標準入力が大きすぎるか UTF-8 ではありません")
	}
	return string(data), nil
}

func parse(in io.Reader, args []string) (q host.Request, machine bool, err error) {
	bad := errors.New("引数を確認してください。hive --help で使い方を表示します")
	group := args[0]
	op := group
	args = args[1:]
	if group != "usage" {
		if len(args) == 0 {
			return q, false, bad
		}
		op = args[0]
		args = args[1:]
	}
	f := flag.NewFlagSet(op, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.BoolVar(&machine, "json", false, "")
	var dir string
	if group == "memory" {
		f.StringVar(&dir, "project", "", "")
	}
	if group == "thread" {
		switch op {
		case "start", "send":
			f.StringVar(&q.Submit.Key, "request-id", "", "")
			f.BoolVar(&q.Submit.IncludeMemory, "memory", false, "")
			f.BoolVar(&q.Submit.ForceHandoff, "handoff", false, "")
			f.IntVar(&q.Submit.HistoryBudget, "history-budget", 0, "")
			f.BoolVar(&q.Detach, "detach", false, "")
			fallthrough
		case "configure":
			f.StringVar(&q.Provider, "provider", "", "")
			f.StringVar(&q.Model, "model", "", "")
		}
	}
	if err = f.Parse(args); err != nil {
		return
	}
	n := f.NArg()
	switch group + "/" + op {
	case "thread/start", "thread/send":
		if n < 1 || n > 2 || op == "send" && n != 2 {
			return q, machine, bad
		}
		q.Op = host.Send
		c := &q.Submit
		c.Provider, c.Model = q.Provider, q.Model
		q.Provider, q.Model = "", ""
		if c.Key == "" {
			c.Key = newID()
		}
		if op == "start" {
			if n == 2 {
				dir = f.Arg(0)
			}
			if c.Project, err = project(dir); err != nil {
				return
			}
		} else {
			c.Thread = f.Arg(0)
		}
		c.Text, err = content(in, f.Arg(n-1))
	case "thread/list":
		if n != 0 {
			return q, machine, bad
		}
		q.Op = host.List
	case "thread/show", "thread/clear", "thread/configure", "thread/stop":
		if (op == "stop" && n != 2) || (op != "stop" && n != 1) {
			return q, machine, bad
		}
		q.Op = host.Op(op)
		q.Thread = f.Arg(0)
		q.Key = f.Arg(1)
	case "usage/usage":
		if n > 1 {
			return q, machine, bad
		}
		q.Op = host.Usage
		q.Thread = f.Arg(0)
	case "memory/list", "memory/set", "memory/remove":
		if n != map[string]int{"list": 0, "set": 2, "remove": 1}[op] {
			return q, machine, bad
		}
		q.Project, err = project(dir)
		if err != nil {
			return
		}
		q.Op = host.Notes
		if op != "list" {
			q.Op = host.EditNote
			q.Name = f.Arg(0)
			if op == "set" {
				var body string
				body, err = content(in, f.Arg(1))
				q.Value = &body
			}
		}
	default:
		return q, machine, bad
	}
	return
}

func (c Client) Run(ctx context.Context, args []string) int {
	var err error
	machine := false
	if len(args) == 0 || (args[0] != "thread" && args[0] != "memory" && args[0] != "usage") {
		if len(args) > 1 || !c.Interactive {
			err = errors.New("対話端末が必要です。標準入力には hive thread start - を使ってください")
		} else {
			dir := ""
			if len(args) == 1 {
				dir = args[0]
			}
			var path string
			if path, err = project(dir); err == nil {
				err = c.repl(ctx, path, bufio.NewReader(c.In))
			}
		}
	} else {
		var q host.Request
		q, machine, err = parse(c.In, args)
		if err == nil {
			var r host.Response
			r, err = c.call(ctx, q, machine, nil)
			if err == nil && r.Outcome != nil {
				switch r.Outcome.Turn.Status {
				case domain.Interrupted:
					return 130
				case domain.Failed:
					return 1
				}
			}
		}
	}
	if err == nil {
		return 0
	}
	if machine {
		_ = json.NewEncoder(c.Err).Encode(map[string]string{"error": err.Error()})
	} else {
		fmt.Fprintln(c.Err, "hive:", Safe(err.Error()))
	}
	if errors.Is(err, context.Canceled) {
		return 130
	}
	return 1
}

func split(s string) (string, string) {
	k, v, _ := strings.Cut(s, " ")
	return k, strings.TrimSpace(v)
}
