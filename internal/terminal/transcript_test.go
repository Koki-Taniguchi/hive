package terminal

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"

	"hive/internal/agent"
	"hive/internal/domain"
	"hive/internal/host"
	"hive/internal/policy"
	"hive/internal/usecase"
)

func TestBackgroundTranscript(t *testing.T) {
	var out, logs bytes.Buffer
	script := strings.Join([]string{
		"", "/help", "/model", "/provider claude", "/model little", "/memory bad", "/memory list",
		"/bg question", "/threads", "/history", "/stop running", "/clear", "/usage", "/bad", "/open unknown", "",
	}, "\n")
	dir := t.TempDir()
	target := policy.Target{Provider: "claude", Model: "little"}
	th := domain.Thread{ID: "id", Active: "running", Epoch: 2, Target: target, Project: dir}
	var ops []host.Op
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		ops = append(ops, q.Op)
		switch q.Op {
		case host.Send:
			if !q.Detach || q.Submit.Text != "question" || q.Submit.Model != "little" || q.Submit.Provider != "claude" {
				t.Fatal(q)
			}
			return host.Response{Accepted: &domain.Effect{Thread: "id", Key: "running"}}, nil
		case host.List:
			return host.Response{Threads: []domain.Thread{th}}, nil
		case host.Show:
			if q.Thread == "unknown" {
				return host.Response{}, errors.New("unknown id")
			}
			if q.Thread != "id" {
				t.Fatal(q)
			}
			return host.Response{Timeline: &usecase.Timeline{Thread: th, Turns: []domain.Turn{
				{At: policy.Anchor{Target: target, Epoch: 1}, Prompt: "do it", Reply: agent.Result{Text: "partial"}, Status: domain.Failed, Failure: "failed"},
			}}}, nil
		case host.Notes:
			return host.Response{Memory: &domain.Memory{Project: q.Project, Notes: map[string]string{"note": "hello"}}}, nil
		case host.Usage:
			return host.Response{Usage: []usecase.Observation{{Target: target, Thread: "id"}}}, nil
		case host.Clear, host.Stop:
			if q.Thread != "id" || q.Op == host.Stop && q.Key != "running" {
				t.Fatal(q)
			}
		}
		return host.Response{}, nil
	})
	c := Client{API: api, In: strings.NewReader(script), Interactive: true, Out: &out, Err: &logs}
	if n := c.Run(t.Context(), []string{dir}); n != 0 || len(ops) != 8 {
		t.Fatal(n, ops, logs.String())
	}
	for _, msg := range []string{"/threads", "[note] hello", "受理", "実行中 request=running", "claude/little", "会話 1", "partial", "failed", "会話 2（未送信）", "停止を要求", "履歴は保持", "利用枠は未取得"} {
		if !strings.Contains(out.String(), msg) {
			t.Fatal(msg, out.String())
		}
	}
	for _, msg := range []string{"名前を指定", "/memory on", "未対応", "unknown id"} {
		if !strings.Contains(logs.String(), msg) {
			t.Fatal(msg, logs.String())
		}
	}
}
func TestPayloadAndEmptyStates(t *testing.T) {
	var out bytes.Buffer
	c := Client{Out: &out, Err: &out}
	c.render(host.List, host.Response{}, "")
	c.render(host.Usage, host.Response{}, "")
	c.render(host.EditNote, host.Response{}, "")
	c.render(host.Send, host.Response{Outcome: &usecase.Outcome{Replayed: true, Turn: domain.Turn{Omitted: 3, Failure: "error", Reply: agent.Result{Text: "final"}}}}, "partial")
	for _, s := range []string{"スレッドはありません", "使用量の記録はありません", "更新しました", "確定した応答", "final", "再送", "省略したターン 3", "error"} {
		if !strings.Contains(out.String(), s) {
			t.Fatal(s, out.String())
		}
	}
	for _, tt := range []struct {
		op   host.Op
		r    host.Response
		want string
	}{
		{host.Send, host.Response{Accepted: &domain.Effect{Thread: "a", Key: "b"}}, `"accepted"`},
		{host.List, host.Response{}, "[]"},
		{host.List, host.Response{Threads: []domain.Thread{{ID: "one"}}}, `"id":"one"`},
		{host.Show, host.Response{Timeline: &usecase.Timeline{}}, `"turns"`},
		{host.Notes, host.Response{Memory: &domain.Memory{Project: "dir"}}, `"project":"dir"`},
		{host.Usage, host.Response{}, "[]"},
		{host.Usage, host.Response{Usage: []usecase.Observation{{Key: "k"}}}, `"key":"k"`},
		{host.Clear, host.Response{}, `"ok":true`},
	} {
		b, err := json.Marshal(payload(tt.op, tt.r))
		if err != nil || !strings.Contains(string(b), tt.want) {
			t.Fatal(tt.op, string(b), err)
		}
	}
}

func TestInputFailures(t *testing.T) {
	big := strings.Repeat("x", 4*120000+1)
	for _, input := range []io.Reader{iotest.ErrReader(io.ErrClosedPipe), strings.NewReader(big), strings.NewReader("\xff")} {
		if _, err := content(input, "-"); err == nil {
			t.Fatal("accepted invalid stdin")
		}
	}
	if code, _, _ := client(t, nil, "", false); code == 0 {
		t.Fatal("noninteractive without explicit command")
	}
	if code, _, _ := client(t, nil, big, true); code == 0 {
		t.Fatal("oversized line accepted")
	}
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"thread", "start", file, "hi"}, {"memory", "list", "--project", file + "absent"}} {
		if code, _, _ := client(t, nil, "", false, args...); code == 0 {
			t.Fatal(args)
		}
	}
	api := fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{}, context.Canceled
	})
	if code, _, _ := client(t, api, "", false, "thread", "list"); code != 130 {
		t.Fatal(code)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	pipe, w := io.Pipe()
	defer pipe.Close()
	defer w.Close()
	in := bufio.NewReader(pipe)
	if _, err := readLine(ctx, in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	c := Client{API: api, Out: io.Discard, Err: io.Discard}
	if err := c.repl(ctx, "/", in); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
