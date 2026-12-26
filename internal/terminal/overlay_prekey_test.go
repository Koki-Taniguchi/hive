package terminal

import (
	"bytes"
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// slowKeys types one part per read and lets a dialog become ready before the next.
type slowKeys struct{ parts []string }

func pausedKeys(parts ...string) *slowKeys { return &slowKeys{parts} }

func (k *slowKeys) Read(p []byte) (int, error) {
	if len(k.parts) == 0 {
		return 0, io.EOF
	}
	time.Sleep(2 * dialogGrace)
	n := copy(p, k.parts[0])
	if k.parts[0] = k.parts[0][n:]; k.parts[0] == "" {
		k.parts = k.parts[1:]
	}
	return n, nil
}

func TestIdleShellConfirmationIgnoresPretypedKeys(t *testing.T) {
	t.Run("pretyped enter does not approve idle bang", func(t *testing.T) {
		var out, errOut bytes.Buffer
		var sent []usecase.Submit
		sh := &fakeShell{}
		c := Client{
			Projects:    fixtureProjects{},
			API:         shellStubHost(&sent),
			Shell:       sh,
			Interactive: true,
			ANSI:        true,
			Raw:         func() (func(), error) { return func() {}, nil },
			Width:       func() int { return 80 },
			In:          strings.NewReader("!echo first\r\r/exit\r"),
			Out:         &out,
			Err:         &errOut,
		}
		if err := c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err)); err != nil {
			t.Fatal(err)
		}
		if sh.count() != 0 {
			t.Fatalf("pretyped Enter approved idle shell command: calls=%+v", sh.calls)
		}
	})

	for _, prekey := range []string{"\r", "y"} {
		t.Run("pretyped "+strings.ReplaceAll(prekey, "\r", "enter")+" during grace", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var out, errOut lockedBuffer
				var sent []usecase.Submit
				sh := &fakeShell{}
				in := new(typedKeys)
				in.typed = sync.NewCond(&in.mu)
				c := Client{
					Projects:    fixtureProjects{},
					API:         shellStubHost(&sent),
					Shell:       sh,
					Interactive: true,
					ANSI:        true,
					HasInput:    in.waiting,
					Raw:         func() (func(), error) { return func() {}, nil },
					Width:       func() int { return 80 },
					In:          in,
					Out:         &out,
					Err:         &errOut,
				}
				done := make(chan error, 1)
				go func() {
					done <- c.repl(t.Context(), launch{dir: "/repo", provider: "codex"}, lineinput.New(c.In, c.Err))
				}()
				synctest.Wait()
				in.write("!echo first\r" + prekey)
				synctest.Wait()
				if sh.count() != 0 {
					t.Fatalf("pretyped %q approved idle shell command: calls=%+v", prekey, sh.calls)
				}
				if !strings.Contains(errOut.String(), "Typing is ignored here") {
					t.Fatalf("expected typing guard notice, got %q", errOut.String())
				}
				// Clear typing guard with Enter, wait past grace, then deny with 'n' and exit.
				in.write("\r")
				synctest.Wait()
				time.Sleep(dialogGrace)
				in.write("n/exit\r")
				if err := <-done; err != nil {
					t.Fatal(err)
				}
				if sh.count() != 0 {
					t.Fatalf("denied command still ran: calls=%+v", sh.calls)
				}
			})
		})
	}
}

func TestConfirmSendIgnoresPretypedKeys(t *testing.T) {
	q := agent.Question{
		Run:         "r1",
		Origin:      "codex",
		Header:      "Confirm action",
		Text:        "Pick one",
		ConfirmSend: true,
		Options: []agent.Option{
			{Label: "First", Description: "option one"},
			{Label: "Second", Description: "option two"},
		},
	}

	t.Run("leftover enter after hotkey does not confirm send", func(t *testing.T) {
		var errOut bytes.Buffer
		c := Client{
			ANSI: true,
			Err:  &errOut,
			Raw:  func() (func(), error) { return func() {}, nil },
		}
		got := c.ask(context.Background(), lineinput.New(strings.NewReader("1\r"), &errOut), q)
		if len(got) != 0 {
			t.Fatalf("leftover Enter confirmed send: got %v", got)
		}
	})

	for _, second := range []string{"\r", "y"} {
		t.Run("pretyped "+strings.ReplaceAll(second, "\r", "enter")+" during grace", func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var errOut lockedBuffer
				in := new(typedKeys)
				in.typed = sync.NewCond(&in.mu)
				c := Client{
					ANSI:     true,
					Err:      &errOut,
					HasInput: in.waiting,
					Raw:      func() (func(), error) { return func() {}, nil },
				}
				ans := make(chan []string, 1)
				go func() {
					ans <- c.ask(t.Context(), lineinput.New(in, &errOut), q)
				}()
				synctest.Wait()
				in.write("1" + second)
				synctest.Wait()
				select {
				case got := <-ans:
					t.Fatalf("pretyped %q confirmed send: got %v", second, got)
				default:
				}
				if !strings.Contains(errOut.String(), "Typing is ignored here") {
					t.Fatalf("expected typing guard notice, got %q", errOut.String())
				}
				// Release typing guard, wait past grace, and explicitly confirm.
				in.write("\r")
				synctest.Wait()
				time.Sleep(dialogGrace)
				in.write("y")
				if got := <-ans; !slices.Equal(got, []string{"First"}) {
					t.Fatalf("explicit confirm got %v, want [First]", got)
				}
			})
		})
	}
}
