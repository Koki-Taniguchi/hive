//go:build darwin

package tty

import (
	"syscall"
	"unsafe"
)

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

var ioctl = func(fd, req uintptr, arg unsafe.Pointer) syscall.Errno {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, uintptr(arg))
	return errno
}

const (
	ioctlGetTermios = syscall.TIOCGETA
	ioctlSetTermios = syscall.TIOCSETA
	ioctlFIONREAD   = 0x4004667f // _IOR('f', 127, int) on macOS
)

func getTermios(fd uintptr) (syscall.Termios, error) {
	var state syscall.Termios
	if errno := ioctl(fd, ioctlGetTermios, unsafe.Pointer(&state)); errno != 0 {
		return state, errno
	}
	return state, nil
}

func setTermios(fd uintptr, state syscall.Termios) error {
	if errno := ioctl(fd, ioctlSetTermios, unsafe.Pointer(&state)); errno != 0 {
		return errno
	}
	return nil
}

func makeRaw(state syscall.Termios) syscall.Termios {
	raw := state
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP | syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0
	return raw
}

func winSize(fd uintptr) (cols, rows int) {
	var ws winsize
	if errno := ioctl(fd, syscall.TIOCGWINSZ, unsafe.Pointer(&ws)); errno != 0 {
		return 0, 0
	}
	return int(ws.Col), int(ws.Row)
}

func hasInput(fd uintptr) bool {
	var n int32
	if errno := ioctl(fd, ioctlFIONREAD, unsafe.Pointer(&n)); errno != 0 {
		return false
	}
	return n > 0
}
