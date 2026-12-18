package terminal

import (
	"encoding/csv"
	"errors"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Slash commands validate one line. Only the caller can assign a request ID,
// select a provider or carry a permission choice across lines.
func noteCommand(scope, arg string) (host.Request, error) {
	action, rest := split(arg)
	name, body := split(rest)
	q := host.Request{Op: host.Notes, Project: scope}
	switch {
	case action == "auto" && scope != domain.GlobalMemory && (rest == "on" || rest == "off"):
		q.Op, q.Enable = host.AutoMemory, rest == "on"
	case (action == "" || action == "list") && rest == "":
	case action == "show" && rest != "":
		q.Name = rest
	case action == "search" && rest != "":
		q.Match = rest
	case action == "set" && body != "":
		q.Op, q.Name, q.Value = host.EditNote, name, &body
	case action == "remove" && rest != "":
		q.Op, q.Name = host.EditNote, rest
	case action == "undo" && rest == "":
		q.Op, q.Undo = host.EditNote, true
	default:
		return host.Request{}, errors.New("/memory on|off|auto|list|show|search|set|remove|undo")
	}
	return q, nil
}

func queueCommand(id, arg string) (host.Request, error) {
	if id == "" {
		return host.Request{}, errors.New("先にスレッドを開いてください")
	}
	action, rest := split(arg)
	key, body := split(rest)
	q := host.Request{Thread: id, Op: host.ChangeQueue}
	q.Change = usecase.QueueChange{Action: action, Key: key, Text: body}
	switch {
	case (action == "" || action == "list") && rest == "":
		return host.Request{Op: host.Queue, Thread: id}, nil
	case action == "add" && rest != "":
		return host.Request{Op: host.Enqueue, Submit: usecase.Submit{Thread: id, Text: rest}}, nil
	case (action == "pause" || action == "resume") && rest == "":
		return q, nil
	case (action == "now" || action == "cancel") && key != "" && body == "":
		return q, nil
	case action == "edit" && body != "":
		return q, nil
	}
	return host.Request{}, errors.New("/queue [list|add|edit|cancel|now|pause|resume] の引数を確認してください")
}

func (d *dialogue) threadCommand(cmd, arg string) (host.Request, error) {
	if cmd == "/compact" && (arg != "" || d.id == "" || d.fork) {
		return host.Request{}, errors.New("会話を開いてから /compact と入力してください")
	}
	if d.id == "" {
		return host.Request{}, errors.New("先に /resume でスレッドを開き、もう一度操作してください")
	}
	q := host.Request{Thread: d.id}
	switch {
	case cmd == "/compact":
		q.Op = host.Compact
	case cmd == "/git" && arg == "":
		q.Op, q.Inspection.Action = host.Inspect, "status"
	case cmd == "/diff":
		return diffCommand(d.id, arg)
	case cmd == "/context" && arg == "":
		q.Op = host.Context
	case cmd == "/history" && arg == "":
		q.Op = host.Show
	case cmd == "/rewind" && arg != "":
		q.Op, q.Key = host.Rewind, arg
	case cmd == "/stop" && arg != "":
		q.Op, q.Key = host.Stop, arg
	case cmd == "/fork":
		if arg != "" {
			return host.Request{Op: host.Send, Submit: usecase.Submit{Parent: d.id, Text: arg}}, nil
		}
		// Defer creation until the next prompt. A new branch only carries
		// plan mode. A saved grant or one-off override stays with its owner.
		d.fork = true
		d.access = permissionChoice{plan: d.access.plan}
		return host.Request{}, nil
	default:
		return host.Request{}, errors.New("引数を確認してください。/help で操作一覧を表示できます")
	}
	return q, nil
}

// Read one line of space-separated arguments. CSV quoting supports paths
// and search terms containing spaces without shell expansion.
func diffCommand(id, arg string) (host.Request, error) {
	var args []string
	if arg != "" {
		parser := csv.NewReader(strings.NewReader(arg))
		parser.Comma, parser.TrimLeadingSpace = ' ', true
		rows, err := parser.ReadAll()
		if err != nil || len(rows) != 1 {
			return host.Request{}, errors.New("/diff のパスや検索語に空白がある場合は二重引用符で囲んでください")
		}
		args = rows[0]
	}
	q, _, err := parseInspection("diff", args, id)
	if err != nil {
		return host.Request{}, errors.New("/diff [--source working|base|commit|turn] [--revision 参照] [--path パス] [--search 文字列] [--ignore-space] [実行ID]")
	}
	return q, nil
}

func steerCommand(id, arg string) (host.Request, error) {
	run, text := split(arg)
	if id == "" || run == "" || text == "" {
		return host.Request{}, errors.New("スレッドを開き /steer リクエストID 本文 と入力してください")
	}
	return host.Request{Op: host.Steer, Key: run, Submit: usecase.Submit{Thread: id, Text: text}}, nil
}
