package tty

import (
	"bytes"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestRawNonTerminalAndWidthFallback(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()

	var out bytes.Buffer
	term := New(r, &out)
	if _, err := term.Raw(); err == nil {
		t.Fatal("expected ioctl error on pipe")
	}
	if out.Len() != 0 {
		t.Fatalf("unexpected escape sequence on failure: %q", out.String())
	}
	if got := term.Width(); got != defaultWidth {
		t.Fatalf("got %d want %d", got, defaultWidth)
	}
	if term.HasInput() {
		t.Fatal("expected HasInput=false on empty pipe")
	}
	if _, err := w.Write([]byte("hello\n")); err != nil {
		t.Fatal(err)
	}
	if !term.HasInput() {
		t.Fatal("expected HasInput=true after writing to pipe")
	}
}

func TestSelectionClipboardWritesOnlyEncodedText(t *testing.T) {
	var out bytes.Buffer
	term := &Terminal{out: &out}
	term.CopySelection("")
	term.CopySelection(strings.Repeat("x", 100001))
	term.CopySelection("abc\033\a")
	if out.String() != "\033]52;c;YWJjGwc=\007" {
		t.Fatalf("clipboard escape %q", out.String())
	}
}

func TestRawSuccessRestoreAndErrors(t *testing.T) {
	origIoctl := ioctl
	t.Cleanup(func() { ioctl = origIoctl })

	saved := syscall.Termios{
		Iflag: syscall.ICRNL | syscall.IXON,
		Lflag: syscall.ECHO | syscall.ICANON | syscall.ISIG | syscall.IEXTEN,
		Cflag: syscall.PARENB,
	}
	var current syscall.Termios
	var setCount int
	ioctl = func(_ uintptr, req uintptr, arg unsafe.Pointer) syscall.Errno {
		switch req {
		case ioctlGetTermios:
			*(*syscall.Termios)(arg) = saved
			return 0
		case ioctlSetTermios:
			setCount++
			current = *(*syscall.Termios)(arg)
			return 0
		case syscall.TIOCGWINSZ:
			ws := (*winsize)(arg)
			ws.Col = 120
			ws.Row = 34
			return 0
		default:
			return syscall.ENOTTY
		}
	}

	var out bytes.Buffer
	term := &Terminal{fd: 99, out: &out}
	if got := term.Width(); got != 120 {
		t.Fatalf("got %d want 120", got)
	}
	if got := term.Height(); got != 34 {
		t.Fatal(got)
	}
	restore, err := term.Raw()
	if err != nil {
		t.Fatal(err)
	}
	if current.Lflag&(syscall.ECHO|syscall.ICANON|syscall.ISIG) != 0 {
		t.Fatalf("raw flags not cleared: %#x", current.Lflag)
	}
	if current.Cc[syscall.VMIN] != 1 || current.Cc[syscall.VTIME] != 0 {
		t.Fatalf("unexpected VMIN/VTIME: %d/%d", current.Cc[syscall.VMIN], current.Cc[syscall.VTIME])
	}
	if out.String() != bracketedPasteOn {
		t.Fatalf("got %q", out.String())
	}
	restore()
	restore() // idempotent
	if setCount != 2 {
		t.Fatalf("expected 2 setTermios calls, got %d", setCount)
	}
	if current != saved {
		t.Fatalf("terminal state not restored: %+v != %+v", current, saved)
	}
	if out.String() != bracketedPasteOn+bracketedPasteOff {
		t.Fatalf("got %q", out.String())
	}

	ioctl = func(_ uintptr, req uintptr, arg unsafe.Pointer) syscall.Errno {
		if req == ioctlGetTermios {
			*(*syscall.Termios)(arg) = saved
			return 0
		}
		return syscall.EIO
	}
	if _, err := term.Raw(); err == nil {
		t.Fatal("expected setTermios error")
	}
}
