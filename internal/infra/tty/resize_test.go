//go:build darwin || linux

package tty

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestWatchResize(t *testing.T) {
	changes, stop := WatchResize()
	if err := syscall.Kill(os.Getpid(), syscall.SIGWINCH); err != nil {
		stop()
		t.Fatal(err)
	}
	select {
	case <-changes:
	case <-time.After(3 * time.Second):
		stop()
		t.Fatal("SIGWINCH did not notify the active view")
	}
	stop()
	for range changes {
		// Drain a possible last notification and wait for the watcher to exit.
	}
}
