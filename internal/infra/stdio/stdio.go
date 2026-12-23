// Package stdio connects adapters to a single provider child without a shell.
package stdio

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

const maxFrame = 8 << 20

type Lines struct {
	sendMu  sync.Mutex
	scanner *bufio.Scanner
	enc     *json.Encoder
	writer  io.Writer
}

func NewLines(r io.Reader, w io.Writer) *Lines {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), maxFrame)
	return &Lines{scanner: s, enc: json.NewEncoder(w), writer: w}
}

// A live steering request can overlap a reply to a provider approval. Keep
// each JSON line intact, and bound blocked writes to a stalled child pipe.
func (l *Lines) Send(v any) error {
	l.sendMu.Lock()
	defer l.sendMu.Unlock()
	if pipe, ok := l.writer.(interface{ SetWriteDeadline(time.Time) error }); ok {
		if err := pipe.SetWriteDeadline(time.Now().Add(15 * time.Second)); err != nil {
			return err
		}
	}
	return l.enc.Encode(v)
}
func (l *Lines) Receive(v any) error {
	if !l.scanner.Scan() {
		if err := l.scanner.Err(); err != nil {
			return err
		}
		return io.ErrUnexpectedEOF
	}
	if err := json.Unmarshal(l.scanner.Bytes(), v); err != nil {
		return errors.New("invalid JSON from provider")
	}
	return nil
}

// A non-interactive command returns one bounded JSON or text document.
// The adapter must explicitly opt into text. Never return malformed data.
type document struct{ r io.Reader }

func (d document) Send(any) error { return errors.New("command does not accept requests") }
func (d document) Receive(v any) error {
	b, err := io.ReadAll(io.LimitReader(d.r, maxFrame+1))
	if err != nil {
		return err
	}
	if len(b) > maxFrame {
		return errors.New("oversized provider document")
	}
	if raw, ok := v.(*provider.PlainText); ok {
		if !utf8.Valid(b) {
			return errors.New("invalid provider text encoding")
		}
		*raw = provider.PlainText(b)
		return nil
	}
	if json.Unmarshal(b, v) != nil {
		return errors.New("invalid JSON document from provider")
	}
	return nil
}

type Process struct {
	PrivateDir string
	// Exits lets a completed turn return before its CLI has exited: Claude
	// needs about a second for that. Wait for it before hive itself exits.
	// Without it, every exchange waits for the exit.
	Exits *sync.WaitGroup
}

// Only a run without a temporary directory leaves nothing to clean up.
func (p Process) detaches(c provider.Launch) bool {
	return p.Exits != nil && !c.SingleDocument && !c.EmptyDir && !c.TemporaryAgy && c.Binary != "pi"
}

func openPipes(cmd *exec.Cmd) (io.WriteCloser, io.ReadCloser, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		in.Close()
		return nil, nil, err
	}
	return in, out, nil
}

type workspaceWire struct {
	provider.Wire
	dir string
}

func (w workspaceWire) Dir() string { return w.dir }

func (p Process) Exchange(ctx context.Context, c provider.Launch, f func(provider.Wire) error) (result error) {
	exchange := p.exchange
	if c.Binary == "pi" {
		exchange = p.exchangePi
	}
	// agy already has a leased profile containing its own workspace.
	if !c.EmptyDir || c.TemporaryAgy {
		return exchange(ctx, c, f)
	}
	if !filepath.IsAbs(p.PrivateDir) {
		return errors.New("an empty workspace requires an absolute hive data directory")
	}
	dir, err := os.MkdirTemp(p.PrivateDir, "workspace-")
	if err != nil {
		return err
	}
	defer func() {
		if os.RemoveAll(dir) != nil {
			result = errors.Join(result, errors.New("failed to remove temporary workspace"))
		}
	}()
	c.Dir = dir
	// Expose the cwd outside Pi's model verification and discovery wrappers.
	return exchange(ctx, c, func(w provider.Wire) error { return f(workspaceWire{w, dir}) })
}

func (p Process) exchange(ctx context.Context, c provider.Launch, f func(provider.Wire) error) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Once the exchange is complete, cancelling the turn no longer kills the CLI.
	processCtx, kill := context.WithCancel(context.WithoutCancel(ctx))
	unlink := context.AfterFunc(ctx, kill)
	defer unlink()
	cmd := exec.CommandContext(processCtx, c.Binary, c.Args...)
	cmd.Dir = c.Dir
	// A nil Cmd.Env would inherit every ambient credential.
	cmd.Env = append([]string{}, c.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	var profile *agyProfile
	if c.TemporaryAgy {
		var err error
		profile, err = isolateAgy(p.PrivateDir, cmd)
		if err != nil {
			return err
		}
		defer func() {
			if profile.release() != nil {
				result = errors.Join(result, errors.New("failed to remove temporary agy profile"))
			}
		}()
		if c.EmptyDir {
			cmd.Dir = filepath.Join(profile.dir, "workspace")
			if err := os.Mkdir(cmd.Dir, 0700); err != nil {
				return err
			}
		}
	}
	// Never persist raw stderr: some CLIs include credential-bearing URLs.
	cmd.Stderr = nil
	in, out, err := openPipes(cmd)
	if err != nil {
		return err
	}
	cmd.Cancel = func() error {
		// Closing pipes also wakes a reader if a grandchild inherited stdout.
		in.Close()
		out.Close()
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return fmt.Errorf("%s: %w", c.Binary, agent.ErrNotInstalled)
		}
		return fmt.Errorf("start %s: %w", c.Binary, err)
	}
	defer func() {
		in.Close()
		// Allow a clean shutdown after EOF, then tear down the process group.
		wait := func() error {
			defer kill()
			stop := time.AfterFunc(3*time.Second, kill)
			defer stop.Stop()
			return cmd.Wait()
		}
		if result == nil && p.detaches(c) && unlink() {
			p.Exits.Go(func() { _ = wait() })
			return
		}
		waitErr := wait()
		if c.SingleDocument && result == nil && waitErr != nil {
			result = errors.New("provider command failed")
		}
	}()
	if c.SingleDocument {
		in.Close()
		err = f(document{out})
	} else {
		var w provider.Wire = NewLines(out, in)
		if profile != nil {
			w = &agyStartup{Wire: w, dir: profile.dir, work: cmd.Dir}
		}
		err = f(w)
	}
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%s exited before completing the turn", c.Binary)
	}
	return err
}
