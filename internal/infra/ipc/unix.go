package ipc

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

const (
	socketFile = "hive.sock"
	tokenFile  = "server.token"
	// As long as socketFile, so that the path limit is the same for both.
	bindFile = "bind.sock"
)

type Settings struct {
	Idle            time.Duration
	Profile         string
	Build           string
	Version         string
	BinaryUpdated   func() bool
	BinaryCheckTick time.Duration
}

type Server struct {
	settings Settings
	control  *lifecycle
	api      host.Executor
	token    string
}

// Keep endpoint discovery and binding separate from authentication and
// dispatch. Tests can substitute a local stream without binding a path.
type sockets struct {
	settings Settings
	stat     func(string) (os.FileInfo, error)
	listen   func(string, string) (net.Listener, error)
	dial     func(context.Context, string, string) (net.Conn, error)
}

func unix() sockets {
	d := net.Dialer{Timeout: 5 * time.Second}
	return sockets{stat: os.Lstat, listen: net.Listen, dial: d.DialContext}
}

// The caller opens the private journal directory first. The reserved lock
// identity cannot be a thread ID, and only its owner may remove a stale socket.
func Serve(ctx context.Context, dir string, locks tx.Locker, api host.Executor) error {
	return Settings{}.Serve(ctx, dir, locks, api)
}

func (cfg Settings) Serve(ctx context.Context, dir string, locks tx.Locker, api host.Executor) error {
	u := unix()
	u.settings = cfg
	return u.serve(ctx, dir, locks, api)
}

func (u sockets) serve(ctx context.Context, dir string, locks tx.Locker, api host.Executor) error {
	lease, err := AcquireServer(ctx, locks)
	if err != nil {
		return err
	}
	defer lease.Release()
	return u.serveOwned(ctx, dir, api)
}

// ServerLease covers startup and shutdown as well as serving the socket.
// Acquire it before recovering work or starting background monitors.
type ServerLease struct {
	mu      sync.Mutex
	release func()
}

func AcquireServer(ctx context.Context, locks tx.Locker) (*ServerLease, error) {
	release, ok, err := locks.TryThreadLock(ctx, "@server")
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("hive serve is already running")
	}
	return &ServerLease{release: release}, nil
}

func (l *ServerLease) Release() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.release != nil {
		l.release()
		l.release = nil
	}
}

func (l *ServerLease) Serve(ctx context.Context, dir string, cfg Settings, api host.Executor) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.release == nil {
		return errors.New("hive server lease expired")
	}
	u := unix()
	u.settings = cfg
	return u.serveOwned(ctx, dir, api)
}

func (u sockets) serveOwned(ctx context.Context, dir string, api host.Executor) error {
	if closer, ok := api.(io.Closer); ok {
		defer closer.Close()
	}

	// A server that died before the rename in publish leaves bindFile behind.
	for _, name := range []string{socketFile, bindFile} {
		path := filepath.Join(dir, name)
		if fi, err := u.stat(path); err == nil {
			if fi.Mode()&os.ModeSocket == 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
				return fmt.Errorf("refusing to replace %s", path)
			}
			if err := os.Remove(path); err != nil {
				return err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}

	server := Server{api: api, token: secret(), settings: u.settings}
	// Publish the new credential before exposing a new listener. A client
	// must never pick up a crashed predecessor's token for this server.
	if err := saveToken(dir, server.token); err != nil {
		return err
	}
	defer os.Remove(filepath.Join(dir, tokenFile))
	ln, err := u.publish(dir)
	if err != nil {
		return err
	}
	defer ln.Close()
	return server.serve(ctx, ln)
}

// publish binds under another name first. Clients must only ever find a
// socket that has its final mode and accepts connections. A umask would also
// apply to files that other goroutines create meanwhile.
func (u sockets) publish(dir string) (net.Listener, error) {
	path, bound := filepath.Join(dir, socketFile), filepath.Join(dir, bindFile)
	ln, err := u.listen("unix", bound)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(bound, 0600); err != nil {
		ln.Close()
		return nil, err
	}
	if err := os.Rename(bound, path); err != nil {
		ln.Close()
		return nil, err
	}
	return &published{Listener: ln, path: path}, nil
}

// published removes the socket on Close. The listener itself only knows the
// name it was bound to.
type published struct {
	net.Listener
	path string
	once sync.Once
}

func (p *published) Close() error {
	// A repeated Close must not remove the socket of the next server.
	p.once.Do(func() { os.Remove(p.path) })
	return p.Listener.Close()
}

func (s *Server) serve(ctx context.Context, ln net.Listener) error {
	ctx, cancel := context.WithCancel(ctx)
	instance := *s
	instance.control = newLifecycle(instance.settings, instance.api, cancel)
	s = &instance
	var clients sync.WaitGroup
	defer clients.Wait()
	stop := context.AfterFunc(ctx, func() { ln.Close() })
	defer stop()
	defer cancel()
	if s.settings.Idle > 0 {
		clients.Go(func() { s.control.expire(ctx) })
	}
	if s.settings.BinaryUpdated != nil {
		clients.Go(func() { s.control.watchBinary(ctx) })
	}
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		clients.Go(func() { s.handle(ctx, conn) })
	}
}

func saveToken(dir, token string) error {
	f, err := os.CreateTemp(dir, ".token-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(token); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(dir, tokenFile))
}

// Connect only falls back to an embedded executor when no server is present.
// A transport error must never cause an automatic local retry.
func Connect(dir string) (host.Executor, error) {
	remote, err := unix().connect(dir)
	if remote == nil {
		return nil, err
	}
	return remote, nil
}

func (u sockets) connect(dir string) (*Remote, error) {
	path := filepath.Join(dir, socketFile)
	fi, err := u.stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("unsafe hive socket")
	}
	f, err := os.OpenFile(filepath.Join(dir, tokenFile), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0077 != 0 || fi.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("unsafe hive token")
	}
	data, err := io.ReadAll(io.LimitReader(f, 65))
	if err != nil {
		return nil, err
	}
	if len(data) != 64 {
		return nil, errors.New("invalid hive token")
	}
	return &Remote{token: string(data), dial: func(ctx context.Context) (net.Conn, error) {
		c, err := u.dial(ctx, "unix", path)
		if err != nil {
			return nil, fmt.Errorf("cannot connect to hive, restart hive serve: %w", err)
		}
		return c, nil
	}}, nil
}
