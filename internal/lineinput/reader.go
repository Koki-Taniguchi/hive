// Package lineinput reads bounded terminal lines with cancellable waits.
package lineinput

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
)

// MaxBytes bounds a UTF-8 submission, including four-byte characters.
const MaxBytes = 4 * 120_000

var errLineTooLong = errors.New("input too large")

// A generic reader cannot be interrupted by context cancellation. A cancelled
// read owns the line until the delimiter arrives. Its result is discarded.
type Reader struct {
	in   *bufio.Reader
	warn io.Writer
	busy chan struct{}
}

func New(r io.Reader, warn io.Writer) *Reader {
	return &Reader{in: bufio.NewReader(r), warn: warn, busy: make(chan struct{}, 1)}
}

// Buffered reports the number of unread bytes already buffered in memory.
func (c *Reader) Buffered() int {
	if c == nil || c.in == nil {
		return 0
	}
	return c.in.Buffered()
}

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
	go func() {
		line, err := readBoundedLine(c.in)
		<-c.busy
		done <- result{line, err}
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
