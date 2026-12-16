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
	"syscall"
	"time"

	"hive/internal/provider"
)

const maxFrame = 8 << 20

type Lines struct {
	scanner *bufio.Scanner
	enc     *json.Encoder
}

func NewLines(r io.Reader, w io.Writer) *Lines {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 4096), maxFrame)
	return &Lines{scanner: s, enc: json.NewEncoder(w)}
}
func (l *Lines) Send(v any) error { return l.enc.Encode(v) }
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

type Process struct{}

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

func (Process) Exchange(ctx context.Context, c provider.Launch, f func(provider.Wire) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	processCtx, kill := context.WithCancel(ctx)
	defer kill()
	cmd := exec.CommandContext(processCtx, c.Binary, c.Args...)
	cmd.Dir = c.Dir
	// A nil Cmd.Env would inherit every ambient credential.
	cmd.Env = append([]string{}, c.Env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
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
		return fmt.Errorf("start %s: %w", c.Binary, err)
	}
	defer func() {
		in.Close()
		// After EOF give the CLI time to flush its native history.
		stop := time.AfterFunc(3*time.Second, kill)
		_ = cmd.Wait()
		stop.Stop()
	}()
	err = f(NewLines(out, in))
	if err != nil && ctx.Err() != nil {
		return ctx.Err()
	}
	if errors.Is(err, io.ErrUnexpectedEOF) {
		return fmt.Errorf("%s exited before completing the turn", c.Binary)
	}
	return err
}
