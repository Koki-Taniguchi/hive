// Package tty toggles raw terminal mode and queries terminal size using only
// the Go standard library and platform ioctls.
package tty

import (
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"sync"
)

const (
	bracketedPasteOn  = "\033[?2004h"
	bracketedPasteOff = "\033[?2004l"
	defaultWidth      = 80
)

// Terminal controls raw mode and reports the width of an interactive terminal.
type Terminal struct {
	fd  uintptr
	out io.Writer
}

// New wraps an input file descriptor and output writer.
func New(in *os.File, out io.Writer) *Terminal {
	return &Terminal{fd: in.Fd(), out: out}
}

// Raw switches the terminal into raw mode with bracketed paste enabled.
// The returned restore function is idempotent and always resets the terminal.
func (t *Terminal) Raw() (func(), error) {
	orig, err := getTermios(t.fd)
	if err != nil {
		return nil, err
	}
	raw := makeRaw(orig)
	if err := setTermios(t.fd, raw); err != nil {
		return nil, err
	}
	if t.out != nil {
		fmt.Fprint(t.out, bracketedPasteOn)
	}
	var once sync.Once
	restore := func() {
		once.Do(func() {
			if t.out != nil {
				fmt.Fprint(t.out, bracketedPasteOff)
			}
			_ = setTermios(t.fd, orig)
		})
	}
	return restore, nil
}

// Width returns the current terminal width in columns, falling back to 80.
func (t *Terminal) Width() int {
	if cols, _ := winSize(t.fd); cols > 0 {
		return cols
	}
	return defaultWidth
}

func (t *Terminal) Height() int {
	_, rows := winSize(t.fd)
	return rows
}

// CopySelection only writes to the local terminal's clipboard. Base64 keeps
// selected text out of the control sequence grammar, including over SSH.
func (t *Terminal) CopySelection(text string) {
	if t.out == nil || text == "" || len(text) > 100_000 {
		return
	}
	fmt.Fprintf(t.out, "\033]52;c;%s\007", base64.StdEncoding.EncodeToString([]byte(text)))
}

// HasInput reports whether at least one byte is immediately readable from the
// terminal input descriptor without blocking.
func (t *Terminal) HasInput() bool {
	return hasInput(t.fd)
}
