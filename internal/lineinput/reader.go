// Package lineinput reads bounded terminal lines with cancellable waits.
package lineinput

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// MaxBytes bounds a UTF-8 submission, including four-byte characters.
const MaxBytes = 4 * 120_000

var errLineTooLong = errors.New("input too large")

// A generic reader cannot be interrupted by context cancellation. A cancelled
// read owns the line until the delimiter arrives. Its result is discarded.
type Reader struct {
	in   *input
	warn io.Writer
	busy chan struct{}
}

func New(r io.Reader, warn io.Writer) *Reader {
	return &Reader{in: &input{Reader: bufio.NewReader(r)}, warn: warn, busy: make(chan struct{}, 1)}
}

// input is the buffer that all readers of one terminal share. A cancelled wait
// for a key goes on in the background but consumes nothing, so that the next
// reader takes over the wait and the key. Nobody else may use the buffer
// until the wait ends.
type input struct {
	*bufio.Reader
	waiting   chan error
	discarded bool // first buffered byte was already delivered as Escape
	pasting   bool
	escAt     time.Time // deadline for a lone ESC held across cancelled reads
	arrived   time.Time // of the last awaited byte
}

// wait reports the arrival of a byte that is not buffered yet. The receiver
// then resets waiting.
func (in *input) wait() <-chan error {
	if in.waiting == nil {
		done := make(chan error, 1)
		in.waiting = done
		n := in.Reader.Buffered() + 1
		go func() {
			_, err := in.Peek(n)
			in.arrived = time.Now()
			done <- err
		}()
	}
	return in.waiting
}

// loneEscape takes a held ESC once its time is over, unless the rest of a
// sequence arrived before.
func (in *input) loneEscape() bool {
	if in.escAt.IsZero() || time.Now().Before(in.escAt) {
		return false
	}
	joined := false
	// More than the ESC is buffered only after a wait, which then set arrived.
	if in.Buffered() > 1 && !in.arrived.After(in.escAt) {
		b, _ := in.Peek(2)
		joined = escapePrefix(b[1])
	}
	in.escAt = time.Time{}
	if joined {
		return false
	}
	if in.waiting != nil {
		in.discarded = true // the wait still uses the buffer
	} else {
		_, _ = in.Reader.Discard(1)
	}
	return true
}

// Buffered is 0 during a wait and after one that failed, whose error stays
// for the next reader.
func (in *input) Buffered() int {
	select {
	case err := <-in.waiting:
		if in.discarded {
			in.discarded = false
			_, _ = in.Reader.Discard(1)
		}
		if err != nil {
			in.waiting <- err
			return 0
		}
		in.waiting = nil
	default:
		if in.waiting != nil {
			return 0
		}
	}
	return in.Reader.Buffered()
}

// Buffered reports the number of unread bytes already buffered in memory.
func (c *Reader) Buffered() int {
	if c == nil || c.in == nil {
		return 0
	}
	return c.in.Buffered()
}

// Pasting reports a paste whose end is still to come, whoever read its start.
func (c *Reader) Pasting() bool { return c.in.pasting }

type result struct {
	text string
	err  error
}

// If both the answer and cancellation are ready, do not let the select
// randomly forward a late approval.
func (v result) deliver(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return v.text, v.err
}

func (c *Reader) ReadLine(ctx context.Context) (string, error) {
	select {
	case c.busy <- struct{}{}:
	default:
		if err := ctx.Err(); err != nil {
			return "", err
		}
		fmt.Fprintln(c.warn, "Previous input was canceled. Press Enter to discard that line, then try again.")
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case c.busy <- struct{}{}:
		}
	}
	// Cancellation wins races both at acquisition and at delivery.
	if err := ctx.Err(); err != nil {
		<-c.busy
		return "", err
	}
	done := make(chan result, 1)
	waiting := c.in.waiting
	discarded := c.in.discarded
	c.in.waiting = nil
	c.in.discarded = false
	c.in.escAt = time.Time{}
	go func() {
		var v result
		if waiting != nil {
			v.err = <-waiting
			if discarded {
				_, _ = c.in.Reader.Discard(1)
			}
		}
		if v.err == nil {
			v.text, v.err = readBoundedLine(c.in.Reader)
		}
		<-c.busy
		done <- v
	}()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case v := <-done:
		return v.deliver(ctx)
	}
}

// Keep room for a CRLF split across reads. Once the line is rejected, no
// further fragment may grow the buffer or become a separate command.
type lineBuffer struct {
	data     strings.Builder
	overflow bool
}

func (b *lineBuffer) append(part []byte) {
	if b.overflow {
		return
	}
	if len(part) > MaxBytes+2-b.data.Len() {
		b.overflow = true
		b.data.Reset()
		return
	}
	b.data.Write(part)
}

func (b *lineBuffer) finish() (string, error) {
	if b.overflow {
		return "", errLineTooLong
	}
	s := b.data.String()
	if s == "" {
		return "", io.EOF
	}
	if body, newline := strings.CutSuffix(s, "\n"); newline {
		s = strings.TrimSuffix(body, "\r")
	}
	if len(s) > MaxBytes {
		return "", errLineTooLong
	}
	return s, nil
}

func readBoundedLine(in *bufio.Reader) (string, error) {
	var b lineBuffer
	for {
		// ReadLine hides an I/O error after a partial line. For approvals
		// only a delimiter or a clean EOF can terminate a valid answer.
		part, err := in.ReadSlice('\n')
		b.append(part)
		if err == bufio.ErrBufferFull {
			continue
		}
		if err != nil && err != io.EOF {
			return "", err
		}
		return b.finish()
	}
}
