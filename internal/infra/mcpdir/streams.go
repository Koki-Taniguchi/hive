package mcpdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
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
// Darwin does not register FIFOs with the Go network poller. Retry on EAGAIN
// at an interval that grows with the time already waited: short handshakes
// lose little, a turn idle for hours polls rarely. Close interrupts both
// directions on Darwin and Linux.
type pipe struct {
	file   *os.File
	closed chan struct{}
	once   sync.Once
}

func (p *pipe) Close() error {
	p.once.Do(func() { close(p.closed) })
	return p.file.Close()
}

func (p *pipe) pause(since time.Time) {
	select {
	case <-p.closed:
	case <-time.After(min(100*time.Millisecond, max(time.Millisecond, time.Since(since)/40))):
	}
}
func (p *pipe) Read(buf []byte) (int, error) {
	for start := time.Now(); ; {
		n, err := p.file.Read(buf)
		if !errors.Is(err, syscall.EAGAIN) {
			return n, err
		}
		p.pause(start)
	}
}
func (p *pipe) Write(data []byte) (int, error) {
	n, start := 0, time.Now()
	for n < len(data) {
		written, err := p.file.Write(data[n:])
		n += written
		if errors.Is(err, syscall.EAGAIN) {
			if written > 0 {
				start = time.Now()
			}
			p.pause(start)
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
	return &pipe{file: f, closed: make(chan struct{})}, nil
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

// The hive tools use the one name that mcpconfig.ValidName reserves.
const ownServer = "hive"

// Owned reports whether the process running the turn serves the hive tools and
// authorizes every connection. Owners from older versions do neither.
func Owned(dir string) bool {
	_, err := os.Lstat(controlPath(dir, ownServer))
	return !errors.Is(err, fs.ErrNotExist)
}

type ticket [16]byte

func (id ticket) paths(dir string) (string, string) {
	prefix := filepath.Join(dir, "channel-"+hex.EncodeToString(id[:]))
	return prefix + ".in", prefix + ".out"
}
func startStreams(ctx context.Context, dir string, servers map[string]agent.Upstream, authorize func(context.Context, string) error) (func(), error) {
	run, cancel := context.WithCancel(ctx)
	var group sync.WaitGroup
	closeAll := func() { cancel(); group.Wait() }
	for name, handler := range servers {
		if handler == nil {
			closeAll()
			return nil, errUnavailable
		}
		allow := func(ctx context.Context) error {
			if authorize == nil {
				return nil
			}
			return authorize(ctx, name)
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
						acceptStream(run, dir, id, allow, handler)
					})
				case <-run.Done():
					return
				}
			}
		})
	}
	return closeAll, nil
}

func acceptStream(ctx context.Context, dir string, id ticket, allow func(context.Context) error, handler agent.Upstream) {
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
	if allow(ready) != nil {
		// Any other greeting makes the client fail at once.
		_, _ = w.Write([]byte{0})
		return
	}
	if _, err = w.Write([]byte{1}); err != nil || p.accept(ready) != nil {
		return
	}
	cancel()
	_ = handler(ctx, p.reader, w)
}

const probeInterval = 500 * time.Millisecond

// A client may close its requests and still wait for the last reply, so EOF
// does not mean that it left. Cancel a running call once nobody can read the
// reply. Opening a FIFO for writing fails without a reader.
func whileConnected(serve agent.Upstream) agent.Upstream {
	return func(ctx context.Context, in io.ReadCloser, out io.WriteCloser) error {
		run, cancel := context.WithCancel(ctx)
		path := out.(*pipe).file.Name()
		var probe sync.WaitGroup
		probe.Go(func() {
			ticker := time.NewTicker(probeInterval)
			defer ticker.Stop()
			for {
				select {
				case <-run.Done():
					return
				case <-ticker.C:
					f, err := os.OpenFile(path, os.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
					if err == nil {
						f.Close()
					} else if errors.Is(err, syscall.ENXIO) || errors.Is(err, fs.ErrNotExist) {
						cancel()
						return
					}
				}
			}
		})
		defer probe.Wait()
		defer cancel()
		return serve(run, in, out)
	}
}

// Proxy connects to one upstream server of the session.
func Proxy(ctx context.Context, dir, name string, in io.Reader, out io.Writer) error {
	if !mcpconfig.ValidName(name) {
		return errUnavailable
	}
	return connect(ctx, dir, name, in, out)
}

// ProxyTools connects to the hive tools served by the owner.
func ProxyTools(ctx context.Context, dir string, in io.Reader, out io.Writer) error {
	return connect(ctx, dir, ownServer, in, out)
}

func connect(ctx context.Context, dir, name string, in io.Reader, out io.Writer) error {
	if ctx.Err() != nil {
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
	received := make(chan error, 1)
	go func() {
		_, err := io.Copy(out, p.reader)
		received <- err
	}()
	// The client may have stopped reading, so do not wait for its side.
	select {
	case <-ctx.Done():
	case err = <-received:
	}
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
