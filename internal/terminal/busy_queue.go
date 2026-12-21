package terminal

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

const busyPollInterval = 25 * time.Millisecond

type busyQueue struct {
	panel  *busyComposer
	mu     sync.Mutex
	readMu sync.Mutex
	paused atomic.Bool
	items  []string
}

func (b *busyQueue) pause() {
	b.paused.Store(true)
	b.readMu.Lock()
	if b.panel != nil {
		b.panel.suspend()
	}
}

func (b *busyQueue) resume() {
	if b.panel != nil {
		b.panel.resume()
	}
	b.paused.Store(false)
	b.readMu.Unlock()
}

func (b *busyQueue) push(line string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items = append(b.items, line)
	return len(b.items)
}

func (b *busyQueue) recall() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := len(b.items)
	if n == 0 || !b.panel.form.Recall(b.items[n-1]) {
		return false
	}
	b.items[n-1] = ""
	b.items = b.items[:n-1]
	return true
}

func (b *busyQueue) latest() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return ""
	}
	return truncateCells(field(b.items[len(b.items)-1]), 80)
}

func (b *busyQueue) drain() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := b.items
	b.items = nil
	return out
}

func bufferedBytes(in lineReader) int {
	if r, ok := in.(*lineinput.Reader); ok {
		return r.Buffered()
	}
	return 0
}

// startBusyQueue polls stdin without blocking while a foreground turn is
// executing so users can type and submit follow-up messages mid-turn.
// Approval and question callbacks synchronously pause polling so they never
// race with stdin.
func (c Client) startBusyQueue(ctx context.Context, in lineReader, base host.Events, onQueued func(count int, text string)) (host.Events, func() []string) {
	if c.HasInput == nil || in == nil {
		return base, func() []string { return nil }
	}
	bq := &busyQueue{panel: c.composer()}
	wrapped := base
	if base.Confirm != nil {
		origConfirm := base.Confirm
		wrapped.Confirm = func(ctx context.Context, a agent.Approval) agent.Decision {
			bq.pause()
			defer bq.resume()
			return origConfirm(ctx, a)
		}
	}
	if base.Input != nil {
		origInput := base.Input
		wrapped.Input = func(ctx context.Context, q agent.Question) []string {
			bq.pause()
			defer bq.resume()
			return origInput(ctx, q)
		}
	}

	pollCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(busyPollInterval)
		defer tick.Stop()
		resize := c.Resize
		for {
			select {
			case <-pollCtx.Done():
				return
			case <-tick.C:
				if bq.paused.Load() || pollCtx.Err() != nil {
					continue
				}
				bq.readMu.Lock()
				if bq.paused.Load() || pollCtx.Err() != nil {
					bq.readMu.Unlock()
					continue
				}
				if bq.panel != nil {
					resized := false
					select {
					case _, ok := <-resize:
						resized = ok
						if !ok {
							resize = nil
						}
					default:
					}
					bq.panel.poll(c.HasInput, resized, bq)
					bq.readMu.Unlock()
					continue
				}
				ready := bufferedBytes(in) > 0 || c.HasInput()
				if !ready {
					bq.readMu.Unlock()
					continue
				}
				line, err := in.ReadLine(pollCtx)
				bq.readMu.Unlock()
				if err != nil {
					return
				}
				trimmed := strings.TrimSpace(line)
				if trimmed == "" {
					continue
				}
				n := bq.push(trimmed)
				if onQueued != nil {
					onQueued(n, trimmed)
				}
			}
		}
	}()

	stop := func() []string {
		cancel()
		<-done
		if bq.panel != nil {
			bq.panel.suspend()
		}
		return bq.drain()
	}
	return wrapped, stop
}

func (c Client) announceQueued(count int, text string) {
	st := c.style()
	preview := field(text)
	if runes := []rune(preview); len(runes) > 80 {
		preview = string(runes[:79]) + "…"
	}
	prefix := ""
	if st.on {
		prefix = "\r\033[2K"
	}
	fmt.Fprintf(c.Err, "%s%s\n", prefix, st.cyan(fmt.Sprintf("  ↳ queued (%d): %s", count, preview)))
}
