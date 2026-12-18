package terminal

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestResumeCancellationDoesNotOpenAnotherConversation(t *testing.T) {
	for _, tc := range []struct {
		stage, selector string
		calls           int
	}{
		{"before", "", 0}, {"list", "thread-01", 1}, {"answer", "", 1}, {"history", "thread-01", 2},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			rows := pickerRows()[:2]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.stage == "before" {
				cancel()
			}
			var calls int
			var output strings.Builder
			api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
				calls++
				switch q.Op {
				case host.List:
					if tc.stage == "list" {
						cancel()
					}
					return host.Response{Threads: rows}, nil
				case host.Context:
					if tc.stage == "history" {
						cancel()
					}
					return host.Response{Timeline: &usecase.Timeline{Thread: rows[0]}}, nil
				default:
					t.Fatal(q)
					return host.Response{}, nil
				}
			})
			client := Client{Interactive: true, Out: &output, Err: io.Discard, API: api}
			in := lineFunc(func(context.Context) (string, error) {
				if tc.stage != "answer" {
					t.Fatal("unexpected input")
				}
				cancel()
				return "1", nil
			})
			got, err := client.resumeDialogue(ctx, testProject, tc.selector, in)
			if !errors.Is(err, context.Canceled) || got.ID != "" || calls != tc.calls {
				t.Fatal(got.ID, calls, err)
			}
			if tc.stage != "answer" && output.Len() != 0 {
				t.Fatal("output after cancellation", output.String())
			}
		})
	}
}

// Opening a selected thread checks cancellation again. Exercise each
// selection boundary directly so that later check cannot mask a stale ID.
func TestCancelledSelectionNeverReturnsAnID(t *testing.T) {
	rows := pickerRows()[:2]
	t.Run("list", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			cancel()
			return host.Response{Threads: rows}, nil
		})}
		v, err := c.selectThread(ctx, launch{dir: testProject, last: true}, answers(t))
		if v.ID != "" || !errors.Is(err, context.Canceled) {
			t.Fatal(v.ID, err)
		}
	})
	t.Run("input", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		c := Client{Out: io.Discard, Err: io.Discard}
		v, err := c.pickThread(ctx, rows, lineFunc(func(context.Context) (string, error) {
			cancel()
			return rows[1].ID, nil
		}))
		if v.ID != "" || !errors.Is(err, context.Canceled) {
			t.Fatal(v.ID, err)
		}
	})
}

func TestCancellationAfterSelectionSkipsTheHistoryRequest(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
		t.Error("requested history after cancellation")
		return host.Response{}, context.Canceled
	})}
	if got, err := c.openSelected(ctx, pickerRows()[0]); got.ID != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
}

func TestAmbiguousResumeNeverConsumesPipedInput(t *testing.T) {
	rows := pickerRows()[:2]
	for _, interactive := range []bool{false, true} {
		c := Client{Interactive: interactive, Out: io.Discard, Err: io.Discard, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			if q.Op != host.List {
				t.Fatal(q)
			}
			return host.Response{Threads: rows}, nil
		})}
		l := launch{dir: testProject, selector: "review", print: interactive}
		if got, err := c.selectThread(t.Context(), l, answers(t)); err == nil || got.ID != "" {
			t.Fatal(got, err)
		}
	}
}
