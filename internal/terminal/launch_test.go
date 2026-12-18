package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestLaunchValidation(t *testing.T) {
	for _, line := range []string{"--cd", "-C ./no-such-directory", "--resume=", "./not-a-project-here", "--resume --resume", "-c -r", "-r -c", "--last", "--continue=false", "--other", "--all", "--fork-session", "--json", "-p --output-format xxx", "--resume=a --last", "resume a b c"} {
		if _, err := parseLaunch(fixtureProjects{}, strings.Fields(line)); err == nil {
			t.Fatal(line)
		}
	}
	if _, err := parseLaunch(fixtureProjects{}, []string{"--resume", ""}); err == nil {
		t.Fatal("empty selector")
	}
	for _, tc := range []struct {
		line, input string
		tty         bool
	}{{"--print", "", true}, {"-p", " ", false}, {"-p -", "\xff", false}, {"--resume", "", false}} {
		if code, _, _ := client(t, nil, tc.input, tc.tty, strings.Fields(tc.line)...); code == 0 {
			t.Fatal(tc)
		}
	}
	l, err := parseLaunch(fixtureProjects{}, []string{"--provider=claude", "-m", "opus", "-C", ".", "-p", "--output-format", "json", "--no-memory", "--", "-text"})
	if err != nil || l.provider != "claude" || l.model != "opus" || l.prompt != "-text" || !l.json || !l.skip || !l.print {
		t.Fatal(l, err)
	}
}
func TestLaunchCandidates(t *testing.T) {
	a := domain.Thread{ID: "a", Project: "/p", Title: "name", Layout: catalog.Layout{Position: catalog.Position{Pinned: true}}}
	b := domain.Thread{ID: "b", Project: "/p", Title: "name", Updated: time.Unix(1, 0), Workspace: domain.Workspace{Directory: "/work"}}
	other := domain.Thread{ID: "d", Project: "/d", Title: "a", Updated: time.Unix(100, 0)}
	archived := domain.Thread{ID: "c", Project: "/p", Layout: catalog.Layout{Position: catalog.Position{Section: catalog.Archived}}}
	for _, tt := range []struct {
		l    launch
		want []domain.Thread
	}{
		{launch{dir: "/p"}, []domain.Thread{b, a}},
		{launch{dir: "/work"}, []domain.Thread{b}},
		{launch{dir: "/other"}, nil},
		{launch{all: true}, []domain.Thread{other, b, a}},
		{launch{all: true, selector: "a"}, []domain.Thread{a}},
		{launch{all: true, selector: "name"}, []domain.Thread{b, a}},
	} {
		rows := []domain.Thread{archived, other, a, b}
		for range len(rows) {
			if !slices.Equal(choices(rows, tt.l), tt.want) {
				t.Fatal(tt)
			}
			rows = append(rows[1:], rows[0])
		}
	}
}

func TestLaunchPrintAndInteractive(t *testing.T) {
	dir := testProject
	thread := domain.Thread{ID: "id", Project: dir, Title: "title", Target: policy.Target{Provider: "pi", Model: "previous"}}
	for _, tt := range []struct {
		args, input, text, parent, id string
		tty                           bool
	}{
		{"-c -p hello", "", "hello", "", "id", false},
		{"--continue --print --output-format json", "hello\n", "hello\n", "", "id", false},
		{"exec resume --last --json -", "ask", "ask", "", "id", false},
		{"--resume=id -p --fork-session fork", "", "fork", "id", "", false},
		{"-r title -p query", "", "query", "", "id", false},
		{"exec ask", "", "ask", "", "", false},
		{"resume --last", "hello\n/exit\n", "hello", "", "id", true},
		{"resume --all", "1\nhello\n/exit\n", "hello", "", "id", true},
		{"-r", "id\nhello\n/exit\n", "hello", "", "id", true},
		{"fork id", "hello\n/exit\n", "hello", "id", "", true},
		{"-c --provider claude --model opus hello", "/exit\n", "hello", "", "id", true},
		{"hello", "/quit\n", "hello", "", "", true},
	} {
		count := 0
		api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
			switch q.Op {
			case host.List:
				return host.Response{Threads: []domain.Thread{thread}}, nil
			case host.Context:
				return host.Response{Timeline: &usecase.Timeline{Thread: thread}}, nil
			case host.Send:
				count++
				s := q.Submit
				if s.Text != tt.text || s.Thread != tt.id || s.Parent != tt.parent || (s.Thread == "" && s.Parent == "") != (s.Project == dir) || s.Key == "" || tt.tty != (h.Confirm != nil) {
					t.Fatal(tt, s)
				}
				if strings.Contains(tt.args, "claude") && (s.Provider != "claude" || s.Model != "opus") {
					t.Fatal(s)
				}
				return answerFor(q, domain.Turn{Status: domain.Completed, At: policy.Anchor{Target: thread.Target}}), nil
			}
			t.Fatal(q)
			return host.Response{}, nil
		})
		code, out, log := client(t, api, tt.input, tt.tty, strings.Fields(tt.args)...)
		if code != 0 || count != 1 || strings.Contains(tt.args, "json") && !json.Valid([]byte(out)) {
			t.Fatal(tt, code, out, log)
		}
	}
}
func TestResumePickerFailures(t *testing.T) {
	dir := testProject
	rows := make([]domain.Thread, 15)
	for i := range rows {
		rows[i] = domain.Thread{ID: fmt.Sprintf("id-%02d", i), Title: "same", Project: dir, Active: "yes"}
	}
	api := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
		return host.Response{Threads: rows, Timeline: &usecase.Timeline{Thread: domain.Thread{ID: "changed"}}}, nil
	})
	c := Client{API: api, Interactive: true, Out: io.Discard, Err: io.Discard}
	for input, want := range map[string]string{"n\np\nn\n14\n": "id-13", "wrong\nid-01\n": "id-01", "q\n": "", "": ""} {
		v, err := c.selectThread(t.Context(), launch{dir: dir, selector: "same"}, lineinput.New(strings.NewReader(input), io.Discard))
		if err != nil || v.ID != want {
			t.Fatal(v, err)
		}
	}
	if _, err := c.selectThread(t.Context(), launch{dir: dir}, lineinput.New(iotest.ErrReader(io.ErrUnexpectedEOF), io.Discard)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(err)
	}
	if code, _, _ := client(t, api, "\n", true, "-r"); code != 0 {
		t.Fatal(code)
	}
	for _, tt := range []string{"--resume missing", "-p -r same question", "--continue"} {
		if code, _, _ := client(t, api, "", true, strings.Fields(tt)...); code == 0 {
			t.Fatal(tt)
		}
	}
	for _, tt := range []string{"-c", "hello", "--continue hello"} {
		for _, op := range []host.Op{host.List, host.Context, host.Send} {
			if tt == "hello" && op != host.Send || tt == "-c" && op == host.Send {
				continue
			}
			fail := fakeAPI(func(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
				if q.Op == op {
					return host.Response{}, context.Canceled
				}
				return host.Response{Threads: rows, Timeline: &usecase.Timeline{Thread: rows[0]}}, nil
			})
			if code, _, log := client(t, fail, "", true, strings.Fields(tt)...); code != 130 {
				t.Fatal(tt, op, code, log)
			}
		}
	}
}
