package lineinput

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"
)

type singleRead struct {
	calls int
	data  string
	end   error
}

func (r *singleRead) Read(p []byte) (int, error) {
	r.calls++
	if r.calls != 1 {
		panic("read past end of answer")
	}
	return copy(p, r.data), r.end
}

func TestAnswerDoesNotWaitForASecondRead(t *testing.T) {
	for _, tc := range []struct {
		data string
		end  error
		want string
		err  error
	}{
		{"yes\n", nil, "yes", nil},
		{"yes", io.EOF, "yes", nil},
		{"yes", io.ErrUnexpectedEOF, "", io.ErrUnexpectedEOF},
		{"", io.EOF, "", io.EOF},
	} {
		packet := &singleRead{data: tc.data, end: tc.end}
		got, err := readBoundedLine(bufio.NewReader(packet))
		if got != tc.want || err != tc.err || packet.calls != 1 {
			t.Fatal(got, err, packet.calls)
		}
	}
}

func TestCancelledApprovalWinsOverAnAvailableAnswer(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	got, err := (result{text: "yes"}).deliver(ctx)
	if got != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
}

func TestTerminalReadReturnsOneLineOrTheReadError(t *testing.T) {
	var warn strings.Builder
	r := New(strings.NewReader("first\n\r\nthird"), &warn)
	for _, want := range []string{"first", "", "third"} {
		if line, err := r.ReadLine(t.Context()); err != nil || line != want {
			t.Fatal(line, err)
		}
	}
	if got, err := r.ReadLine(t.Context()); got != "" || !errors.Is(err, io.EOF) || warn.Len() != 0 {
		t.Fatal(got, err, warn.String())
	}
}

func TestBoundedLineDrainsOnlyTheOffendingLine(t *testing.T) {
	for _, size := range []int{0, 1, 479999, 480000, 480001, 512000, 600000} {
		line := strings.Repeat("x", size)
		in := bufio.NewReaderSize(strings.NewReader(line+"\r\nnext\nlast"), 4096)
		got, err := readBoundedLine(in)
		if size > 480000 {
			if got != "" || !errors.Is(err, errLineTooLong) {
				t.Fatal(size, len(got), err)
			}
		} else if err != nil || got != line {
			t.Fatal(size, len(got), err)
		}
		for _, want := range []string{"next", "last"} {
			if got, err := readBoundedLine(in); err != nil || got != want {
				t.Fatal(size, len(got), err)
			}
		}
		if got, err := readBoundedLine(in); got != "" || !errors.Is(err, io.EOF) {
			t.Fatal(size, got, err)
		}
	}
	if got, err := readBoundedLine(bufio.NewReader(iotest.ErrReader(io.ErrUnexpectedEOF))); got != "" || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatal(got, err)
	}
}

func TestFinalFragmentAtExactBufferBoundary(t *testing.T) {
	for _, size := range []int{16, 32, 4096, 8192, 480000, 480016} {
		line := strings.Repeat("x", size)
		buf := bufio.NewReaderSize(strings.NewReader(line), 16)
		got, err := readBoundedLine(buf)
		if size <= MaxBytes {
			if err != nil || got != line {
				t.Errorf("size %d got %d err %v", size, len(got), err)
			}
		} else if got != "" || !errors.Is(err, errLineTooLong) {
			t.Error(size, len(got), err)
		}
		if _, err := readBoundedLine(buf); !errors.Is(err, io.EOF) {
			t.Fatal(size, err)
		}
	}
}

func TestRejectedLineStopsRetainingFragments(t *testing.T) {
	var b lineBuffer
	b.append([]byte(strings.Repeat("x", MaxBytes)))
	b.append([]byte("123"))
	for range 500 {
		b.append([]byte("yes"))
	}
	if b.data.Cap() != 0 {
		t.Fatal("retained input after overflow", b.data.Cap())
	}
	if got, err := b.finish(); got != "" || !errors.Is(err, errLineTooLong) {
		t.Fatal(got, err)
	}
}

func TestOnlyNewlineAndCRLFAreDelimiters(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"\r", "\r"}, {"\r\r\n", "\r"}, {"x\r\n", "x"},
		{"123456789abcdef\r\n", "123456789abcdef"},
		{"123456789abcdef\r", "123456789abcdef\r"},
		{"\r\n", ""}, {"\n", ""},
	} {
		in := bufio.NewReaderSize(strings.NewReader(tc.raw), 16)
		if got, err := readBoundedLine(in); err != nil || got != tc.want {
			t.Fatalf("%q got %q, %v", tc.raw, got, err)
		}
	}
}

func TestOversizedFirstFragmentWithoutDelimiter(t *testing.T) {
	size := MaxBytes + 1
	in := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", size)), size)
	if got, err := readBoundedLine(in); got != "" || !errors.Is(err, errLineTooLong) {
		t.Fatal(len(got), err)
	}
}

func TestReadErrorDoesNotAcceptAPartialAnswer(t *testing.T) {
	for _, partial := range []string{"yes", "123456789abcdefg", "123456789abcdefgyes"} {
		in := bufio.NewReaderSize(io.MultiReader(strings.NewReader(partial), iotest.ErrReader(io.ErrUnexpectedEOF)), 16)
		if got, err := readBoundedLine(in); got != "" || !errors.Is(err, io.ErrUnexpectedEOF) {
			t.Error(partial, got, err)
		}
	}
}

func TestCancelledReadCannotAnswerTheNextQuestion(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer r.Close()
		defer w.Close()
		var warn strings.Builder
		in := New(r, &warn)
		read := func(ctx context.Context) <-chan result {
			done := make(chan result, 1)
			go func() { s, err := in.ReadLine(ctx); done <- result{s, err} }()
			synctest.Wait()
			return done
		}
		// The first read owns stdin, the second waits to acquire it.
		for range 2 {
			ctx, cancel := context.WithCancel(t.Context())
			done := read(ctx)
			cancel()
			if got, err := in.ReadLine(ctx); got != "" || !errors.Is(err, context.Canceled) {
				t.Fatal(got, err)
			}
			if v := <-done; !errors.Is(v.err, context.Canceled) || v.text != "" {
				t.Fatal(v)
			}
		}
		next := read(t.Context())
		if strings.Count(warn.String(), "Enter") != 2 {
			t.Fatal(warn.String())
		}
		if _, err := io.WriteString(w, "yes\nno\nmore\n"); err != nil {
			t.Fatal(err)
		}
		if v := <-next; v.err != nil || v.text != "no" {
			t.Fatal("reused cancelled approval", v)
		}
		if got, err := in.ReadLine(t.Context()); err != nil || got != "more" {
			t.Fatal(got, err)
		}
	})
}

func TestStoppedReaderDoesNotConsumeACommand(t *testing.T) {
	in := New(strings.NewReader("regular\n"), io.Discard)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if got, err := in.ReadLine(ctx); got != "" || !errors.Is(err, context.Canceled) {
		t.Fatal(got, err)
	}
	if got, err := in.ReadLine(t.Context()); err != nil || got != "regular" {
		t.Fatal(got, err)
	}
}

// A key pressed after a cancelled wait belongs to whoever reads next.
func TestCancelledKeyWaitLeavesTheNextKey(t *testing.T) {
	idle := func() bool { return false }
	for name, tc := range map[string]struct {
		keys string
		read func(*Reader, *KeyDecoder) (string, error)
		want string
	}{
		"wait": {"né", func(_ *Reader, d *KeyDecoder) (string, error) {
			a, _ := d.Next(context.Background())
			b, err := d.Next(context.Background())
			return string([]rune{a.Rune, b.Rune}), err
		}, "né"},
		"poll": {"n", func(_ *Reader, d *KeyDecoder) (string, error) {
			k, _, err := d.Poll(idle)
			return string(k.Rune), err
		}, "n"},
		"split poll": {"\x1b", func(in *Reader, d *KeyDecoder) (string, error) {
			if n := in.Buffered(); n != 1 {
				return "", fmt.Errorf("%d bytes buffered", n)
			}
			for range 2 {
				if k, ok, err := d.Poll(idle); ok || err != nil {
					return fmt.Sprint(k), err
				}
			}
			return "", nil
		}, fmt.Sprint(Key{Kind: KeyEscape})},
		"line": {"no\n", func(in *Reader, _ *KeyDecoder) (string, error) {
			return in.ReadLine(context.Background())
		}, "no"},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer w.Close()
				in := New(r, io.Discard)
				d := (&Editor{Reader: in}).KeyDecoder()
				for range 2 { // the second wait joins the first
					ctx, cancel := context.WithCancel(t.Context())
					time.AfterFunc(time.Second, cancel)
					if _, err := d.Next(ctx); !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
				}
				// Nothing has arrived, and nobody may touch the buffer.
				if k, ok, err := d.Poll(idle); ok || err != nil || in.Buffered() != 0 {
					t.Fatal(k, ok, err)
				}
				if _, err := io.WriteString(w, tc.keys); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got, err := tc.read(in, (&Editor{Reader: in}).KeyDecoder()); got != tc.want || err != nil {
					t.Errorf("got %q/%v, want %q", got, err, tc.want)
				}
			})
		})
	}
}

// A key that arrives together with the cancellation is not lost either.
func TestCancelledKeyWaitConsumesNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 50 { // select picks at random
			r, w := io.Pipe()
			in := New(r, io.Discard)
			ctx, cancel := context.WithCancel(t.Context())
			resize := make(chan struct{}, 1)
			resize <- struct{}{}
			d := (&Editor{Reader: in}).KeyDecoder()
			d.Resize = resize
			d.OnResize = func() {
				_, _ = io.WriteString(w, "n")
				synctest.Wait()
				cancel()
			}
			if _, err := d.Next(ctx); !errors.Is(err, context.Canceled) {
				t.Fatal(err)
			}
			if k, ok, err := d.Poll(func() bool { return false }); k.Rune != 'n' || !ok || err != nil {
				t.Fatal(k, ok, err)
			}
			w.Close()
		}
	})
}

// Cancellation must also work between the bytes of a character.
func TestCancelBetweenTheBytesOfAKey(t *testing.T) {
	for _, tc := range []struct {
		before, start, end string
		want               Key
	}{
		{"", "\xe6", "\x97\xa5", Key{Kind: KeyRune, Rune: '日'}},
		{"a", "\xe6\x97", "\xa5", Key{Kind: KeyRune, Rune: '日'}},
		{"", "\x1b[", "A", Key{Kind: KeyUp}},
		{"a", "\x1b[20", "0~", Key{Kind: KeyPasteStart}},
		{"a", "\x1bO", "H", Key{Kind: KeyHome}},
	} {
		t.Run(fmt.Sprintf("%q", tc.before+tc.start), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer w.Close()
				d := newDecoder(r)
				ctx, cancel := context.WithCancel(t.Context())
				go func() {
					_, _ = io.WriteString(w, tc.before+tc.start)
					synctest.Wait()
					cancel()
					synctest.Wait()
					_, _ = io.WriteString(w, tc.end)
				}()
				for _, r := range tc.before {
					if k, err := d.Next(ctx); k.Rune != r || err != nil {
						t.Fatal(k, err)
					}
				}
				if k, err := d.Next(ctx); !errors.Is(err, context.Canceled) {
					t.Fatal(k, err)
				}
				if k, err := d.Next(t.Context()); k != tc.want || err != nil {
					t.Fatal(k, err)
				}
			})
		})
	}
}

// A long paste arrives in pieces that can end at any byte.
func TestSplitPasteEnd(t *testing.T) {
	const end = "\x1b[201~"
	for i := 1; i < len(end); i++ {
		for _, polled := range []bool{false, true} {
			parts := []string{"\x1b[200~a" + end[:i], end[i:]}
			in := New(readerFunc(func(p []byte) (int, error) {
				n := copy(p, parts[0])
				parts = parts[1:]
				return n, nil
			}), io.Discard)
			d := (&Editor{Reader: in}).KeyDecoder()
			polls := 0
			ready := func() bool { polls++; return polls%4 == 0 }
			for _, want := range []Key{{Kind: KeyPasteStart}, {Kind: KeyRune, Rune: 'a'}, {Kind: KeyPasteEnd}} {
				k, ok, err := Key{}, false, error(nil)
				if !polled {
					k, err = d.Next(t.Context())
				}
				for polled && !ok && err == nil {
					k, ok, err = d.Poll(ready)
				}
				if k != want || err != nil || in.Pasting() != (want.Kind != KeyPasteEnd) {
					t.Fatalf("split at %d, polled %v: got %v/%v, want %v", i, polled, k, err, want)
				}
			}
		}
	}
}

// A line that takes over the wait for the rest of a key ends as usual.
func TestLineAfterAPartialKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		in := New(r, io.Discard)
		ctx, cancel := context.WithCancel(t.Context())
		go func() {
			_, _ = io.WriteString(w, "\x1b[")
			synctest.Wait()
			cancel()
			synctest.Wait()
			_, _ = io.WriteString(w, "\n")
		}()
		if _, err := (&Editor{Reader: in}).KeyDecoder().Next(ctx); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if line, err := in.ReadLine(t.Context()); line != "\x1b[" || err != nil {
			t.Fatalf("%q %v", line, err)
		}
	})
}

// The end of input can arrive only once, as Ctrl+D on a terminal does.
func TestCancelledKeyWaitKeepsTheEndOfInput(t *testing.T) {
	for name, read := range map[string]func(*Reader) error{
		"wait": func(in *Reader) error {
			_, err := (&Editor{Reader: in}).KeyDecoder().Next(context.Background())
			return err
		},
		"poll, then wait": func(in *Reader) error {
			d := (&Editor{Reader: in}).KeyDecoder()
			if k, ok, err := d.Poll(func() bool { return true }); ok || err != nil {
				return fmt.Errorf("polled %v/%v", k, err)
			}
			_, err := d.Next(context.Background())
			return err
		},
		"line": func(in *Reader) error {
			_, err := in.ReadLine(context.Background())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				end := make(chan struct{})
				in := New(readerFunc(func([]byte) (int, error) {
					if _, ok := <-end; !ok {
						return 0, errors.New("read again after the end")
					}
					return 0, io.EOF
				}), io.Discard)
				ctx, cancel := context.WithCancel(t.Context())
				time.AfterFunc(time.Second, cancel)
				if _, err := (&Editor{Reader: in}).KeyDecoder().Next(ctx); !errors.Is(err, context.Canceled) {
					t.Fatal(err)
				}
				end <- struct{}{}
				close(end)
				synctest.Wait()
				if n := in.Buffered(); n != 0 {
					t.Fatal(n)
				}
				if err := read(in); !errors.Is(err, io.EOF) {
					t.Error(err)
				}
			})
		})
	}
}

func TestEndOfInputCompletesAPartialKey(t *testing.T) {
	for _, keys := range []string{"\x1b[", "\x1bO"} {
		reads := 0
		d := newDecoder(readerFunc(func(p []byte) (int, error) {
			switch reads++; reads {
			case 1:
				return copy(p, keys), nil
			case 2:
				return 0, io.EOF
			}
			return 0, errors.New("read again after the end")
		}))
		if k, err := d.Next(t.Context()); k.Kind != KeyEscape || err != nil {
			t.Errorf("%q: got %v/%v", keys, k, err)
		}
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

func TestSplitPasteStartAndEnd(t *testing.T) {
	const start, end = "\x1b[200~", "\x1b[201~"
	for i := 1; i < len(start); i++ {
		for j := 1; j < len(end); j++ {
			for _, polled := range []bool{false, true} {
				parts := []string{start[:i], start[i:] + "a" + end[:j], end[j:]}
				in := New(readerFunc(func(p []byte) (int, error) {
					if len(parts) == 0 {
						return 0, io.EOF
					}
					n := copy(p, parts[0])
					parts = parts[1:]
					return n, nil
				}), io.Discard)
				d := (&Editor{Reader: in}).KeyDecoder()
				ready := func() bool { return len(parts) > 0 }
				for _, want := range []Key{{Kind: KeyPasteStart}, {Kind: KeyRune, Rune: 'a'}, {Kind: KeyPasteEnd}} {
					k, ok, err := Key{}, false, error(nil)
					if !polled {
						k, err = d.Next(t.Context())
					}
					for polled && !ok && err == nil {
						k, ok, err = d.Poll(ready)
					}
					if k != want || err != nil {
						t.Fatalf("start=%d end=%d polled=%v: got %v/%v, want %v", i, j, polled, k, err, want)
					}
				}
			}
		}
	}

	// OneByteReader splits ESC from "[200~" and "[201~" on every byte boundary.
	raw := start + "first\r!echo second" + end + "\r"
	ed, _, _ := newTestEditor("")
	ed.Reader = New(iotest.OneByteReader(strings.NewReader(raw)), io.Discard)
	got, err := ed.Edit(t.Context(), "> ")
	if err != nil || got != "first\n!echo second" || !ed.LastPasted() || ed.TypedPrefixBeforePaste() {
		t.Fatalf("OneByteReader paste: got (%q, %v) pasted=%v typedPrefix=%v", got, err, ed.LastPasted(), ed.TypedPrefixBeforePaste())
	}
}

func TestLoneEscapeReturnsPromptlyWithoutSwallowingNextKey(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r, w := io.Pipe()
		defer w.Close()
		in := New(r, io.Discard)
		d := (&Editor{Reader: in}).KeyDecoder()

		start := time.Now()
		go func() {
			_, _ = io.WriteString(w, "\x1b")
		}()
		k, err := d.Next(t.Context())
		elapsed := time.Since(start)
		if err != nil || k.Kind != KeyEscape || elapsed > 50*time.Millisecond {
			t.Fatalf("lone escape: got (%v, %v) after %v", k, err, elapsed)
		}

		// A key pressed afterward arrives intact, without re-delivering Escape.
		go func() {
			_, _ = io.WriteString(w, "a")
		}()
		k2, err := d.Next(t.Context())
		if err != nil || k2 != (Key{Kind: KeyRune, Rune: 'a'}) {
			t.Fatalf("after lone escape: got (%v, %v)", k2, err)
		}

		// ReadLine after a timed-out lone Escape does not see a stale ESC byte.
		go func() {
			_, _ = io.WriteString(w, "\x1b")
		}()
		if k, err := d.Next(t.Context()); err != nil || k.Kind != KeyEscape {
			t.Fatalf("second escape: got (%v, %v)", k, err)
		}
		go func() {
			_, _ = io.WriteString(w, "hello\n")
		}()
		if line, err := in.ReadLine(t.Context()); err != nil || line != "hello" {
			t.Fatalf("ReadLine after escape: got (%q, %v)", line, err)
		}
	})
}

func TestCancelledEscapeHoldHandover(t *testing.T) {
	t.Run("next decoder delivers escape after remaining time and keeps next key", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, w := io.Pipe()
			defer w.Close()
			in := New(r, io.Discard)

			d1 := (&Editor{Reader: in}).KeyDecoder()
			ctx1, cancel1 := context.WithCancel(t.Context())
			go func() {
				_, _ = io.WriteString(w, "\x1b")
			}()
			time.AfterFunc(5*time.Millisecond, cancel1)
			start := time.Now()
			if k, err := d1.Next(ctx1); !errors.Is(err, context.Canceled) {
				t.Fatalf("d1.Next: got (%v, %v), want context.Canceled", k, err)
			}

			// Write "x" after EscapeTimeout has elapsed so a broken takeover swallows it.
			go func() {
				time.Sleep(40 * time.Millisecond)
				_, _ = io.WriteString(w, "x")
			}()

			d2 := (&Editor{Reader: in}).KeyDecoder()
			ctx2, cancel2 := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel2()
			k, err := d2.Next(ctx2)
			elapsed := time.Since(start)
			if err != nil || k.Kind != KeyEscape || elapsed != EscapeTimeout {
				t.Fatalf("d2.Next escape: got (%v, %v) after %v, want KeyEscape after %v", k, err, elapsed, EscapeTimeout)
			}
			k2, err := d2.Next(ctx2)
			if err != nil || k2 != (Key{Kind: KeyRune, Rune: 'x'}) {
				t.Fatalf("d2.Next after escape: got (%v, %v), want 'x'", k2, err)
			}
		})
	})

	t.Run("next decoder after deadline already passed still delivers escape", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, w := io.Pipe()
			defer w.Close()
			in := New(r, io.Discard)

			d1 := (&Editor{Reader: in}).KeyDecoder()
			ctx1, cancel1 := context.WithCancel(t.Context())
			go func() {
				_, _ = io.WriteString(w, "\x1b")
			}()
			time.AfterFunc(5*time.Millisecond, cancel1)
			if _, err := d1.Next(ctx1); !errors.Is(err, context.Canceled) {
				t.Fatalf("d1.Next: got %v, want context.Canceled", err)
			}

			time.Sleep(30 * time.Millisecond)
			d2 := (&Editor{Reader: in}).KeyDecoder()
			ctx2, cancel2 := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel2()
			if k, err := d2.Next(ctx2); err != nil || k.Kind != KeyEscape {
				t.Fatalf("d2.Next expired escape: got (%v, %v)", k, err)
			}
			go func() {
				_, _ = io.WriteString(w, "x")
			}()
			if k, err := d2.Next(ctx2); err != nil || k != (Key{Kind: KeyRune, Rune: 'x'}) {
				t.Fatalf("d2.Next key after expired escape: got (%v, %v)", k, err)
			}
		})
	})

	t.Run("keys that arrive between two readers are not lost", func(t *testing.T) {
		for _, tc := range []struct {
			rest string
			want []Key
		}{
			{"x", []Key{{Kind: KeyEscape}, {Kind: KeyRune, Rune: 'x'}}},
			{"\u3042", []Key{{Kind: KeyEscape}, {Kind: KeyRune, Rune: '\u3042'}}},
			{"\x1b[A", []Key{{Kind: KeyEscape}, {Kind: KeyUp}}},
		} {
			synctest.Test(t, func(t *testing.T) {
				r, w := io.Pipe()
				defer w.Close()
				in := New(r, io.Discard)
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Millisecond)
				defer cancel()
				if _, err := (&Editor{Reader: in}).KeyDecoder().Next(ctx); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatal(err)
				}
				go func() {
					time.Sleep(5 * time.Millisecond)
					_, _ = io.WriteString(w, "\x1b")
					time.Sleep(40 * time.Millisecond)
					_, _ = io.WriteString(w, tc.rest)
				}()
				time.Sleep(60 * time.Millisecond)
				d := (&Editor{Reader: in}).KeyDecoder()
				for _, want := range tc.want {
					next, stop := context.WithTimeout(t.Context(), time.Second)
					k, err := d.Next(next)
					stop()
					if err != nil || k != want {
						t.Fatalf("%q: got %v (%v), want %v", tc.rest, k, err, want)
					}
				}
			})
		}
	})

	// Nobody reads while the next key arrives.
	for _, tc := range []struct {
		after time.Duration
		rest  string
		want  []Key
	}{
		{40 * time.Millisecond, "x", []Key{{Kind: KeyEscape}, {Kind: KeyRune, Rune: 'x'}}},
		{40 * time.Millisecond, "[", []Key{{Kind: KeyEscape}, {Kind: KeyRune, Rune: '['}}},
		{5 * time.Millisecond, "[A", []Key{{Kind: KeyUp}}},
		{5 * time.Millisecond, "x", []Key{{Kind: KeyEscape}, {Kind: KeyRune, Rune: 'x'}}},
		{0, "", []Key{{Kind: KeyEscape}}},
	} {
		for _, polled := range []bool{false, true} {
			t.Run(fmt.Sprintf("%q after %v, polled %t", tc.rest, tc.after, polled), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					r, w := io.Pipe()
					defer w.Close()
					in := New(r, io.Discard)
					ctx, cancel := context.WithCancel(t.Context())
					go func() { _, _ = io.WriteString(w, "\x1b") }()
					time.AfterFunc(5*time.Millisecond, cancel)
					if _, err := (&Editor{Reader: in}).KeyDecoder().Next(ctx); !errors.Is(err, context.Canceled) {
						t.Fatal(err)
					}
					if tc.rest != "" {
						go func() {
							time.Sleep(tc.after)
							_, _ = io.WriteString(w, tc.rest)
						}()
					}
					time.Sleep(60 * time.Millisecond)
					synctest.Wait()
					d := (&Editor{Reader: in}).KeyDecoder()
					for _, want := range tc.want {
						var k Key
						var err error
						if polled {
							k, _, err = d.Poll(func() bool { return false })
						} else {
							next, stop := context.WithTimeout(t.Context(), time.Second)
							k, err = d.Next(next)
							stop()
						}
						if err != nil || k != want {
							t.Fatalf("got %v (%v), want %v", k, err, want)
						}
					}
				})
			})
		}
	}

	t.Run("split sequence arriving during takeover still decodes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r, w := io.Pipe()
			defer w.Close()
			in := New(r, io.Discard)

			d1 := (&Editor{Reader: in}).KeyDecoder()
			ctx1, cancel1 := context.WithCancel(t.Context())
			go func() {
				_, _ = io.WriteString(w, "\x1b")
			}()
			time.AfterFunc(5*time.Millisecond, cancel1)
			if _, err := d1.Next(ctx1); !errors.Is(err, context.Canceled) {
				t.Fatalf("d1.Next: got %v, want context.Canceled", err)
			}

			go func() {
				time.Sleep(5 * time.Millisecond)
				_, _ = io.WriteString(w, "[A")
			}()
			d2 := (&Editor{Reader: in}).KeyDecoder()
			if k, err := d2.Next(t.Context()); err != nil || k.Kind != KeyUp {
				t.Fatalf("d2.Next split CSI: got (%v, %v), want KeyUp", k, err)
			}
		})
	})
}
