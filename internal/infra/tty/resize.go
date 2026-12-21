//go:build darwin || linux

package tty

import (
	"os"
	"os/signal"
	"syscall"
)

// WatchResize coalesces window changes. The active view queries Width when
// it handles a notification, so a drag never queues obsolete dimensions.
func WatchResize() (<-chan struct{}, func()) {
	signals := make(chan os.Signal, 1)
	changes := make(chan struct{}, 1)
	signal.Notify(signals, syscall.SIGWINCH)
	go func() {
		defer close(changes)
		for range signals {
			select {
			case changes <- struct{}{}:
			default:
			}
		}
	}()
	return changes, func() {
		signal.Stop(signals)
		close(signals)
	}
}
