package mcpdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

// A provider sees only the proxy command and a private FIFO pair. The owner
// starts the upstream only when the proxy connects. Tokens stay in the owner.
// Darwin does not register FIFOs with the Go network poller. Use short
// nonblocking retries on EAGAIN. A Close during cancellation interrupts
// both directions on Darwin and Linux.
type pipe struct{ file *os.File }

func (p *pipe) Close() error { return p.file.Close() }
func (p *pipe) Read(buf []byte) (int, error) {
	for delay := time.Millisecond; ; delay = min(25*time.Millisecond, delay*2) {
		n, err := p.file.Read(buf)
		if !errors.Is(err, syscall.EAGAIN) {
			return n, err
		}
		time.Sleep(delay)
	}
}
func (p *pipe) Write(data []byte) (int, error) {
	n := 0
	for n < len(data) {
		written, err := p.file.Write(data[n:])
		n += written
		if errors.Is(err, syscall.EAGAIN) {
			time.Sleep(time.Millisecond)
			continue
		}
		if err != nil && !(written > 0 && errors.Is(err, io.ErrShortWrite)) {
			return n, err
		}
	}
	return n, nil
}
func openPipe(path string, mode int) (*pipe, error) {
	f, err := os.OpenFile(path, mode|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err != nil || info.Mode()&os.ModeNamedPipe == 0 || info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		f.Close()
		return nil, errUnavailable
	}
	return &pipe{f}, nil
}

// Hold a temporary writer during rendezvous so the read side waits for the
// peer's handshake byte rather than treating the initial lack of peers as EOF.
type pending struct{ reader, guard *pipe }

func preparePipe(path string) (pending, error) {
	r, err := openPipe(path, os.O_RDONLY)
	if err != nil {
		return pending{}, err
	}
	guard, err := openPipe(path, os.O_WRONLY)
	if err != nil {
		r.Close()
		return pending{}, err
	}
	return pending{r, guard}, nil
}

func (p pending) accept(ctx context.Context) error {
	defer p.guard.Close()
	stop := context.AfterFunc(ctx, func() { p.reader.Close() })
	defer stop()
	var hello [1]byte
	if _, err := io.ReadFull(p.reader, hello[:]); err != nil || hello[0] != 1 {
		return errUnavailable
	}
	return nil
}

// One rendezvous FIFO per server. Each connection writes one atomic ticket
// smaller than PIPE_BUF. Tool discovery and a later call may overlap.
func controlPath(dir, name string) string { return filepath.Join(dir, "connect-"+name) }

type ticket [16]byte

func (id ticket) paths(dir string) (string, string) {
	prefix := filepath.Join(dir, "channel-"+hex.EncodeToString(id[:]))
	return prefix + ".in", prefix + ".out"
}
func startStreams(ctx context.Context, dir string, servers map[string]agent.Upstream) (func(), error) {
	run, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	closeAll := func() { cancel(); group.Wait() }
	for name, handler := range servers {
		if !mcpconfig.ValidName(name) || handler == nil {
			closeAll()
			return nil, errUnavailable
		}
		ctrl := controlPath(dir, name)
		if err := syscall.Mkfifo(ctrl, 0600); err != nil {
			closeAll()
			return nil, err
		}
		p, err := preparePipe(ctrl)
		if err != nil {
			closeAll()
			return nil, err
		}
		group.Go(func() {
			defer p.guard.Close()
			defer p.reader.Close()
			stop := context.AfterFunc(run, func() { p.reader.Close() })
			defer stop()
			slots := make(chan struct{}, 8)
			for {
				var id ticket
				if _, err := io.ReadFull(p.reader, id[:]); err != nil {
					return
				}
				select {
				case slots <- struct{}{}:
					group.Go(func() {
						defer func() { <-slots }()
						acceptStream(run, dir, id, handler)
					})
				case <-run.Done():
					return
				}
			}
		})
	}
	return closeAll, nil
}

func acceptStream(ctx context.Context, dir string, id ticket, handler agent.Upstream) {
	in, out := id.paths(dir)
	p, err := preparePipe(in)
	if err != nil {
		return
	}
	defer p.reader.Close()
	defer p.guard.Close()
	w, err := openPipe(out, os.O_WRONLY)
	if err != nil {
		return
	}
	defer w.Close()
	stop := context.AfterFunc(ctx, func() { p.reader.Close(); w.Close() })
	defer stop()
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if _, err = w.Write([]byte{1}); err != nil || p.accept(ready) != nil {
		return
	}
	cancel()
	_ = handler(ctx, p.reader, w)
}

func Proxy(ctx context.Context, dir, name string, in io.Reader, out io.Writer) error {
	if !mcpconfig.ValidName(name) || ctx.Err() != nil {
		return errUnavailable
	}
	control, err := openPipe(controlPath(dir, name), os.O_WRONLY)
	if err != nil {
		return errUnavailable
	}
	defer control.Close()
	var id ticket
	rand.Read(id[:])
	input, output := id.paths(dir)
	for _, path := range []string{input, output} {
		if err := syscall.Mkfifo(path, 0600); err != nil {
			return errUnavailable
		}
		defer os.Remove(path)
	}
	p, err := preparePipe(output)
	if err != nil {
		return errUnavailable
	}
	defer p.reader.Close()
	defer p.guard.Close()
	ready, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	stopRequest := context.AfterFunc(ready, func() { control.Close() })
	defer stopRequest()
	if _, err = control.Write(id[:]); err != nil || p.accept(ready) != nil {
		return errUnavailable
	}
	cancel()
	w, err := openPipe(input, os.O_WRONLY)
	if err != nil {
		return errUnavailable
	}
	defer w.Close()
	if _, err = w.Write([]byte{1}); err != nil {
		return errUnavailable
	}
	stop := context.AfterFunc(ctx, func() { p.reader.Close(); w.Close() })
	defer stop()
	sent := make(chan error, 1)
	go func() {
		_, err := io.Copy(w, in)
		w.Close()
		sent <- err
	}()
	_, err = io.Copy(out, p.reader)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	select {
	case inputErr := <-sent:
		return errors.Join(inputErr, err)
	default:
		return err
	}
}
