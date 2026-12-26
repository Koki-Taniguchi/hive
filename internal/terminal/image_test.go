package terminal

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const labelled = "[#Image1:/t/a.png] use yellow"

func TestPastedImagesInTheREPL(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const image = "\x1b[200~/t/a.png\x1b[201~"
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		in := pausedKeys(image+image+" compare\r"+"! open "+image+image+"\r", "y"+
			"\x1b[A\x01! echo \r", "n/exit\r") // a recalled message is not a paste any more
		c := Client{
			Projects: fixtureProjects{}, API: shellStubHost(&sent), Shell: sh, Interactive: true, ANSI: true, DefaultDangerousPermission: true,
			Raw:    func() (func(), error) { return func() {}, nil },
			Width:  func() int { return 80 },
			IsFile: func(path string) bool { return path == "/t/a.png" },
			Out:    &out, Err: &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(in, c.Err)); err != nil {
			t.Fatal(err)
		}
		if len(sent) != 2 || sent[0].Text != "[#Image1:/t/a.png][#Image2:/t/a.png] compare" || sent[1].Text != "!open /t/a.png /t/a.png" {
			t.Fatalf("sent %+v", sent)
		}
		if !strings.Contains(out.String(), "› [#Image1][#Image2] compare") || strings.Contains(out.String(), "#Image1:") {
			t.Fatalf("output %q", out.String())
		}
		if sh.count() != 1 || sh.calls[0].command != "open /t/a.png /t/a.png" {
			t.Fatalf("shell %+v", sh.calls)
		}
		if n := strings.Count(errOut.String(), "approval required"); n != 2 {
			t.Fatalf("asked %d times: %s", n, errOut.String())
		}
	})
}

func TestQueuedImagesShowNumbers(t *testing.T) {
	const want = "[#Image1] use yellow"
	if got := latestPreview([]busyItem{{text: labelled}}); got != want {
		t.Fatal(got)
	}
	if got := previewBusyText(labelled); got != want {
		t.Fatal(got)
	}
	var out bytes.Buffer
	renderQueue(&out, &usecase.QueueView{Items: []usecase.Submit{{Text: labelled}}})
	box := &draftBox{items: []savedDraft{{text: labelled}}}
	if _, err := (Client{Out: &out}).handleDraft(&dialogue{}, box, "list", false); err != nil || strings.Count(out.String(), want) != 2 {
		t.Fatal(out.String(), err)
	}
	if got := (style{}).userTurn(labelled); got != "› "+want+"\n" {
		t.Fatal(got)
	}
}

func TestOnlyTheFullHistoryShowsImagePaths(t *testing.T) {
	turn := domain.Turn{Prompt: labelled, Steers: []domain.Steer{{Text: labelled}}}
	for _, op := range []host.Op{host.Context, host.Show} {
		var out bytes.Buffer
		Client{Out: &out}.renderTimeline(op, &usecase.Timeline{Turns: []domain.Turn{turn}}, nil)
		paths, numbers := strings.Count(out.String(), labelled), strings.Count(out.String(), "[#Image1] use yellow")
		if op == host.Show && (paths != 2 || numbers != 0) || op == host.Context && (paths != 0 || numbers != 2) {
			t.Fatalf("%v: %s", op, out.String())
		}
	}
}

func TestSteerWithAnImageNeedsNoRunID(t *testing.T) {
	const image = "\x1b[200~/t/my\\ a.png\x1b[201~"
	var run, text string
	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Send:
			run = q.Submit.Key
			return host.Response{Accepted: &domain.Effect{Thread: run, Key: run}}, nil
		case host.Status:
			return host.Response{Status: &usecase.ThreadStatus{Thread: domain.Thread{ID: q.Thread, Project: "/repo", Active: run, Target: policy.Target{Provider: "codex"}}, CanSteer: run != ""}}, nil
		case host.Steer:
			text = q.Submit.Text
			return host.Response{Steered: &host.SteerResult{Thread: q.Submit.Thread, Run: q.Key, Key: q.Submit.Key, Delivery: agent.Accepted}}, nil
		}
		return host.Response{}, nil
	})
	var errOut bytes.Buffer
	c := Client{
		Projects: fixtureProjects{}, API: api, Interactive: true, ANSI: true, Out: io.Discard, Err: &errOut,
		Raw:    func() (func(), error) { return func() {}, nil },
		Width:  func() int { return 80 },
		IsFile: func(string) bool { return true },
	}
	in := strings.NewReader("/bg work\r/steer " + image + " like this\r/exit\r")
	if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(in, c.Err)); err != nil {
		t.Fatal(err)
	}
	if text != `[#Image1:/t/my\ a.png] like this` {
		t.Fatalf("steered %q: %s", text, errOut.String())
	}
}
