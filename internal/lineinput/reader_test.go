package lineinput

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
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
