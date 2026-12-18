package terminal

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type localFiles func(dir string, at mention.Location) (string, bool, error)

func (f localFiles) Read(_ context.Context, dir string, at mention.Location) (string, bool, error) {
	return f(dir, at)
}

func fixtureFile(dir string, at mention.Location) (string, bool, error) {
	switch at.Path {
	case "dir":
		return "", true, nil
	case "missing":
		return "", false, errors.New("read error")
	case "lines":
		return "first\nsecond\n", false, nil
	default:
		return "selected " + dir + "/" + at.String() + "\x1b\u202e", false, nil
	}
}

func TestMentionPreviewAndRenumber(t *testing.T) {
	var out bytes.Buffer
	c := Client{Out: &out, Files: localFiles(fixtureFile)}
	d := newDialogue(launch{dir: testProject})
	run := func(arg string) string {
		t.Helper()
		out.Reset()
		if err := c.mention(t.Context(), &d, arg); err != nil {
			t.Fatal(arg, err)
		}
		return out.String()
	}
	if s := run("some file#L2-L4 -- 確認"); s != "Attached #1  some file#L2-L4 -- 確認\n" {
		t.Fatal(s)
	}
	if s := run("dir"); s != "Attached #2  dir (directory path only)\n" {
		t.Fatal(s)
	}
	run("lines")
	want := fmt.Sprintf("1  some file#L2-L4 -- 確認\n2  dir (directory path only)\n3  lines\nAttachments: 3  (%d / 64000 bytes)\n%s\n", len(d.files.Content()), fileHelp)
	if s := run(""); s != want || d.choice() != "codex +files:3" {
		t.Fatal(s, d.choice())
	}
	if s := run("--show 1"); s != "1  some file#L2-L4 -- 確認\nselected /project/some file#L2-L4��\n" {
		t.Fatal(s)
	}
	if s := run("--remove 1"); s != "Removed attachment #1\n" || d.files.Len() != 2 {
		t.Fatal(s)
	}
	if s := run("--show 1"); s != "1  dir (directory path only)\n" {
		t.Fatal(s)
	}
	if s := run("--show 2"); s != "2  lines\nfirst\nsecond\n" {
		t.Fatal(s)
	}
	if s := run("--clear"); s != "Cleared all attachments\n" || !d.files.Empty() || d.choice() != "codex" {
		t.Fatal(s, d)
	}
}

func TestMentionFailureKeepsSnapshot(t *testing.T) {
	var out bytes.Buffer
	c := Client{Out: &out, Files: localFiles(fixtureFile)}
	d := dialogue{dir: testProject}
	if e := c.mention(t.Context(), &d, "good"); e != nil {
		t.Fatal(e)
	}
	before := d
	for _, arg := range []string{"--show", "--show 2", "--show 0", "--show 01", "--show 1 x", "--remove 2", "--clear 1", "--unknown", "missing", "file#L2-L1", "../x"} {
		out.Reset()
		if e := c.mention(t.Context(), &d, arg); e == nil || d != before || out.Len() != 0 {
			t.Fatalf("%q %v %v %s", arg, e, d, out.String())
		}
	}
	for _, op := range []host.Op{host.Enqueue, host.Steer} {
		q := host.Request{Op: op}
		if e := d.prepareSubmission(&q, submissionOptions{}); e != usecase.ErrAttachmentDelivery || d != before || !q.Submit.Files.Empty() {
			t.Fatal(op, e, d, q)
		}
	}
}

func TestMentionRejectsMovedProjectBeforeAttachment(t *testing.T) {
	// Batch.Attach also rejects an empty directory. Check the lookup itself
	// so that a missing error here cannot be hidden by the next step.
	c := Client{API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		if q.Op != host.Status || q.Thread != "id" {
			t.Fatal(q)
		}
		moved := domain.Thread{ID: "id", Project: "/moved", Workspace: domain.Workspace{Directory: "/checkout"}}
		return host.Response{Status: &usecase.ThreadStatus{Thread: moved}}, nil
	})}
	dir, err := c.selectionDir(t.Context(), dialogue{dir: testProject, id: "id"})
	if dir != "" || err != mention.ErrDirectory {
		t.Fatalf("directory = %q, error = %v", dir, err)
	}
}

func TestMentionDirectoryIsTheCurrentCheckout(t *testing.T) {
	ctx := t.Context()
	for _, d := range []dialogue{{worktree: true}, {scratch: true}} {
		if _, e := (Client{Out: io.Discard}).selectionDir(ctx, d); e != domain.ErrAttachmentWorkspace {
			t.Fatal(d, e)
		}
	}
	unavailable := errors.New("offline")
	for _, d := range []dialogue{{id: "id", dir: testProject}, {reuse: "id", dir: testProject}, {fork: true, id: "id", dir: testProject}} {
		th := domain.Thread{ID: "id", Project: testProject, Workspace: domain.Workspace{Directory: "/checkout"}}
		var statusErr error
		c := Client{Out: io.Discard, Files: localFiles(fixtureFile), API: fakeAPI(func(ctx context.Context, q host.Request, e host.Events) (host.Response, error) {
			if q.Op != host.Status || q.Thread != "id" {
				t.Fatal(q)
			}
			return host.Response{Status: &usecase.ThreadStatus{Thread: th}}, statusErr
		})}
		if e := c.mention(ctx, &d, "name"); e != nil || !d.files.Matches("/checkout") || !strings.Contains(d.files.Content(), "/checkout/name") {
			t.Fatal(e, d)
		}
		before := d
		th.Project = "/moved"
		if e := c.mention(ctx, &d, "next"); e != mention.ErrDirectory || d != before {
			t.Fatal(e, d)
		}
		statusErr = unavailable
		if e := c.mention(ctx, &d, "next"); e != unavailable || d != before {
			t.Fatal(e, d)
		}
	}
}

func TestMentionLifetimeAcrossOperations(t *testing.T) {
	c := Client{Files: localFiles(fixtureFile), Out: io.Discard}
	var initial dialogue
	initial.dir = testProject
	if e := c.mention(t.Context(), &initial, "a"); e != nil {
		t.Fatal(e)
	}
	for name, run := range map[string]func(*dialogue){
		"clear":     func(d *dialogue) { d.clear(false) },
		"new":       func(d *dialogue) { d.start("/new", "", false, domain.Settings{}) },
		"resume":    func(d *dialogue) { d.resume(domain.Thread{ID: "other"}, false) },
		"accepted":  func(d *dialogue) { d.applied(host.Send, host.Response{Accepted: &domain.Effect{Thread: "id"}}) },
		"completed": func(d *dialogue) { d.applied(host.Send, host.Response{Outcome: &usecase.Outcome{}}) },
	} {
		d := initial
		run(&d)
		if !d.files.Empty() {
			t.Fatal(name, d)
		}
	}
	d := initial
	d.resume(domain.Thread{}, false)
	d.applied(host.Status, host.Response{})
	if d != initial {
		t.Fatal(d)
	}
}

func TestMentionSendRetriesAndDiscard(t *testing.T) {
	var out, log bytes.Buffer
	var seen mention.Batch
	requests := 0
	c := Client{Files: localFiles(fixtureFile), Projects: fixtureProjects{}, Interactive: true, Out: &out, Err: &log,
		In: strings.NewReader("/mention missing\n/mention @claude -- @pi review\none\ntwo\nthree\n/exit\n")}
	c.API = fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		requests++
		s := q.Submit
		if q.Op != host.Send || s.Delegate {
			t.Fatal(q)
		}
		switch s.Text {
		case "one":
			seen = s.Files
			if seen.Empty() {
				t.Fatal(s)
			}
			return host.Response{}, domain.ErrBusy
		case "two":
			if seen != s.Files || s.Files.Len() != 1 {
				t.Fatal(s)
			}
			if responseMatches(q, answerFor(q, domain.Turn{Status: domain.Completed})) {
				t.Fatal("file receipt missing")
			}
		case "three":
			if !s.Files.Empty() {
				t.Fatal(s)
			}
		default:
			t.Fatal(q)
		}
		return answerFor(q, domain.Turn{Status: domain.Completed, Files: s.Files.References(), At: policy.Anchor{Project: testProject, Target: policy.Target{Provider: "codex"}}}), nil
	})
	if code := c.Run(t.Context(), nil); code != 0 || requests != 3 || strings.Count(out.String(), "+files:1") != 2 || !strings.Contains(log.String(), "hive: read error\n") || !strings.Contains(log.String(), domain.ErrBusy.Error()) {
		t.Fatal(code, requests, out.String(), log.String())
	}
	out.Reset()
	c.renderTimeline(host.Show, &usecase.Timeline{Thread: domain.Thread{ID: "a"}, Turns: []domain.Turn{{Prompt: "hello", Files: seen.References()}}}, nil)
	if !strings.Contains(out.String(), "↳ file @claude -- @pi review") || strings.Contains(out.String(), "selected /project") {
		t.Fatal(out.String())
	}
}
