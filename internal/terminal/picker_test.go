package terminal

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func pickerRows() []domain.Thread {
	rows := make([]domain.Thread, 25)
	for i := range rows {
		th := domain.Thread{ID: fmt.Sprintf("thread-%02d", i+1), Title: "review", Project: testProject,
			Target:  policy.Target{Provider: "codex", Model: "model"},
			Updated: time.Date(2026, 1, 2, 12, 34, 0, 0, time.Local)}
		th.Plan = i%2 == 1
		if i%4 >= 2 {
			th.Active = "run"
		}
		rows[i] = th
	}
	return rows
}

func TestPickerHasStableNumbersAndStopsAtBothEnds(t *testing.T) {
	rows := pickerRows()
	for _, n := range []int{24, 25} {
		var b, log strings.Builder
		c := Client{Out: &b, Err: &log}
		pages := []int{1, 1, 13, 13, 13, 1}
		if n == 25 {
			pages = []int{1, 1, 13, 25, 25, 13}
		}
		commands := []string{"p", "n", "n", "n", "p", "  13 "}
		idx := 0
		one := lineFunc(func(context.Context) (string, error) {
			if idx >= len(pages) {
				t.Fatal("read beyond selection")
			}
			first := pages[idx]
			lines := strings.Split(b.String(), "\n")
			if len(lines) != 1+min(12, n-first+1) || !strings.Contains(lines[len(lines)-1], "Number or ID to resume") {
				t.Fatalf("page %d: %q", idx, b.String())
			}
			for i, row := range lines[:len(lines)-1] {
				state := []string{"", " plan", " running", " plan running"}[(i+first-1)%4]
				want := fmt.Sprintf("%2d  01-02 12:34  codex/model%s  review  [thread-%02d]  /project", first+i, state, first+i)
				if row != want {
					t.Errorf("page %d, row %d: got %q want %q", idx, i, row, want)
				}
			}
			b.Reset()
			idx++
			return commands[idx-1], nil
		})
		got, err := c.pickThread(t.Context(), rows[:n], one)
		if err != nil || got != rows[12] || idx != len(commands) || log.Len() != 0 {
			t.Fatal(n, idx, got, err, log.String())
		}
	}
}

func TestPickerSelectionAndNonSelections(t *testing.T) {
	rows := pickerRows()[:2]
	for answer, index := range map[string]int{"1": 0, "2": 1, "thread-02": 1, " thread-01 ": 0, "": -1, "q": -1} {
		var log strings.Builder
		c := Client{Out: io.Discard, Err: &log}
		got, err := c.pickThread(t.Context(), rows, answers(t, "0", "3", answer))
		var want domain.Thread
		if index >= 0 {
			want = rows[index]
		}
		if err != nil || got != want || strings.Count(log.String(), "Enter a valid number or thread ID") != 2 {
			t.Fatal(answer, got, err, log.String())
		}
	}
	c := Client{Out: io.Discard, Err: io.Discard}
	if got, err := c.pickThread(t.Context(), rows, script(t, "")); err != nil || got.ID != "" {
		t.Fatal(got, err)
	}
}

func TestResumeAllNeverFollowsAnEmptySelection(t *testing.T) {
	th := pickerRows()[0]
	th.Project = "/other"
	for _, action := range []string{"cancel", "error", "accepted"} {
		calls := 0
		c := Client{Interactive: true, Out: io.Discard, Err: io.Discard, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			calls++
			switch q.Op {
			case host.List:
				if q.Query.State != "all" {
					t.Fatal(q)
				}
				return host.Response{Threads: []domain.Thread{th}}, nil
			case host.Context:
				if action != "accepted" || q.Thread != th.ID {
					t.Fatal(action, q)
				}
				return host.Response{}, io.ErrClosedPipe
			}
			t.Fatal(q.Op)
			return host.Response{}, nil
		})}
		read := false
		in := lineFunc(func(context.Context) (string, error) {
			if read {
				t.Fatal("duplicate selection")
			}
			read = true
			switch action {
			case "cancel":
				return "", nil
			case "error":
				return "", io.ErrClosedPipe
			default:
				return "1", nil
			}
		})
		got, err := c.resumeDialogue(t.Context(), testProject, "--all", in)
		if got.ID != "" || (calls == 2) != (action == "accepted") || (action == "cancel") != (err == nil) || err != nil && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatal(action, calls, got, err)
		}
	}
}

func TestContinueBreaksTiesByIDAndSkipsDelegatedConversations(t *testing.T) {
	rows := pickerRows()[:3]
	rows[2].DelegatedBy = "parent"
	rows[2].Updated = rows[2].Updated.Add(time.Hour)
	for _, order := range [][]domain.Thread{rows, {rows[2], rows[1], rows[0]}} {
		got := choices(order, launch{dir: testProject, last: true})
		if !slices.Equal(got, rows[:2]) {
			t.Fatal(got)
		}
	}
}

func TestResumeNamesTheSelectorThatMatchedNothing(t *testing.T) {
	api := fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		return host.Response{Threads: pickerRows()}, nil
	})
	if code, _, log := client(t, api, "", true, "-r", "nonexistent", "-p", "hi"); code != 1 || !strings.Contains(log, `no conversations to resume match "nonexistent"`) {
		t.Error(code, log)
	}
}
