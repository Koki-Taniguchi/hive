package mcpdir

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// The provider launches a separate MCP process without inheriting descriptors.
// Route delegation through the short-lived owner-only directory so the parent
// process retains control of the approval UI, context, and child lifetime.
// No listener, shell, provider credentials, or journal polling is required.
// Only MCP processes older than their owner still use these files.
const (
	pollInterval        = 25 * time.Millisecond
	maxRelayConcurrency = 8
	maxRequestBytes     = 256 << 10
	// wait_agents can return up to 8 children with 32 KiB bodies each; JSON
	// escaping (e.g. '<' -> '\u003c' or control bytes -> '\u00xx') expands up
	// to 6x, so worst-case replies need ~1.5 MiB plus JSON framing.
	maxReplyBytes = 2 << 20
)

var errUnavailable = errors.New("delegation unavailable")

type answer struct {
	Child agent.Child `json:"child"`
	OK    bool        `json:"ok"`
}

func publish(root *os.Root, name string, v any) error {
	temp := name + ".pending"
	f, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	err = json.NewEncoder(f).Encode(v)
	if closeErr := f.Close(); err != nil || closeErr != nil {
		return errors.Join(err, closeErr)
	}
	return root.Rename(temp, name)
}

func receive(root *os.Root, name string, limit int64, v any) error {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	entry, linked := root.Lstat(name)
	if err != nil || linked != nil || !os.SameFile(entry, st) || !st.Mode().IsRegular() || st.Mode().Perm()&0077 != 0 || st.Size() > limit || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errUnavailable
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit {
		return errUnavailable
	}
	return json.Unmarshal(raw, v)
}

// Relay is available only after verifying the active grant and requested
// target. The caller has no way to choose a file name or an executable.
func Relay(dir string) agent.Delegate {
	return func(ctx context.Context, input agent.ToolInput) (agent.Child, error) {
		if err := ctx.Err(); err != nil {
			return agent.Child{}, err
		}
		root, err := os.OpenRoot(dir)
		if err != nil {
			return agent.Child{}, err
		}
		defer root.Close()
		var ticket [16]byte
		rand.Read(ticket[:])
		id := hex.EncodeToString(ticket[:])
		q, r := "request-"+id, "reply-"+id
		if err = publish(root, q, input); err != nil {
			return agent.Child{}, err
		}
		defer root.Remove(q)
		defer root.Remove(r)
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return agent.Child{}, ctx.Err()
			case <-ticker.C:
				var v answer
				err = receive(root, r, maxReplyBytes, &v)
				if errors.Is(err, fs.ErrNotExist) {
					if _, err = root.Lstat("grant.json"); err != nil {
						return agent.Child{}, errUnavailable
					}
					continue
				}
				if err != nil || !v.OK {
					return agent.Child{}, errUnavailable
				}
				return v.Child, nil
			}
		}
	}
}

func startRelay(ctx context.Context, dir string, dispatch agent.Delegate) (func(), error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	run, stop := context.WithCancel(ctx)
	joined := make(chan struct{})
	go func() {
		defer close(joined)
		defer root.Close()
		ticker := time.NewTicker(pollInterval)
		defer ticker.Stop()
		var jobs sync.WaitGroup
		defer jobs.Wait()
		slots := make(chan struct{}, maxRelayConcurrency)
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				entries, err := fs.ReadDir(root.FS(), ".")
				if err != nil {
					return
				}
				for _, entry := range entries {
					name := entry.Name()
					id, ok := strings.CutPrefix(name, "request-")
					if !ok || len(id) != 32 || !entry.Type().IsRegular() || strings.Contains(id, ".") {
						continue
					}
					// Claim before dispatch so the next scan cannot start the same job.
					if root.Rename(name, "running-"+id) != nil {
						continue
					}
					select {
					case slots <- struct{}{}:
						jobs.Go(func() {
							defer func() { <-slots }()
							respond(run, root, id, dispatch)
						})
					default:
						_ = root.Remove("running-" + id)
						_ = publish(root, "reply-"+id, answer{})
					}
				}
			}
		}
	}()
	return func() { stop(); <-joined }, nil
}

func respond(ctx context.Context, root *os.Root, id string, dispatch agent.Delegate) {
	var a agent.ToolInput
	var v answer
	name := "running-" + id
	err := receive(root, name, maxRequestBytes, &a)
	_ = root.Remove(name)
	if err == nil && ctx.Err() == nil {
		v.Child, err = dispatch(ctx, a)
		v.OK = err == nil
	}
	_ = publish(root, "reply-"+id, v)
}
