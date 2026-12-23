// Package localmt translates on this computer with a PLaMo model that
// llama-server keeps loaded. Text reaches it through a private Unix socket.
package localmt

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// Config names the files chosen by the user. Server is absolute because a
// background hive can have a different PATH.
type Config struct {
	Model  string `json:"model"`
	Server string `json:"server"`
}

const (
	maxReply    = 1 << 20
	idleTimeout = 5 * time.Minute        // the model takes about 2 seconds to return
	socketName  = "translate-%d-%d.sock" // with the process ID of hive and a counter
	// The shell becomes llama-server. When hive crashes, its end of stdin closes
	// and the reader stops the server. A line ends the reader alone.
	watched = `exec 3<&0; (read -r _ <&3 || kill -9 $$) >/dev/null 2>&1 & exec "$@" 3<&- </dev/null`
)

var started atomic.Uint64 // servers of this process

var errStopped = errors.New("llama-server stopped")

// languages maps hive's codes to the ones the model was trained with.
var languages = map[string]string{"ja": "ja", "en": "en", "zh": "zh-hans", "ko": "ko", "es": "es", "fr": "fr", "de": "de"}

// Translator runs at most one llama-server, started by the first translation
// and stopped after the last one.
type Translator struct {
	Dir  string        // private directory for the socket
	Idle time.Duration // before stopping; zero selects the default

	mu  sync.Mutex
	run *server
}

type server struct {
	cfg   Config
	http  *http.Client
	stop  context.CancelFunc
	done  chan struct{} // closed after the process exits, once log is final
	log   tail
	users int         // guarded by Translator.mu
	idle  *time.Timer // set while users is zero after a translation
}

// Translate returns the translation of text into the language named by code.
func (t *Translator) Translate(ctx context.Context, cfg Config, code, text string) (string, error) {
	lang, ok := languages[code]
	if !ok {
		return "", fmt.Errorf("the local model cannot translate into %q", code)
	}
	s, err := t.acquire(ctx, cfg)
	if err != nil {
		return "", err
	}
	defer t.release(s)
	if err := s.ready(ctx); err != nil {
		return "", err
	}
	return s.translate(ctx, lang, text)
}

// Close stops the server and waits for it.
func (t *Translator) Close() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.closeLocked()
}

func (t *Translator) closeLocked() {
	if t.run != nil {
		if t.run.idle != nil {
			t.run.idle.Stop()
		}
		t.run.stop()
		<-t.run.done
		t.run = nil
	}
}

func (t *Translator) acquire(ctx context.Context, cfg Config) (*server, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if t.run == nil || t.run.cfg != cfg || t.run.exited() {
		t.closeLocked()
		s, err := start(t.Dir, cfg)
		if err != nil {
			return nil, err
		}
		t.run = s
	}
	t.run.users++
	if t.run.idle != nil {
		t.run.idle.Stop()
		t.run.idle = nil
	}
	return t.run, nil
}

func (t *Translator) release(s *server) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s.users--; s.users > 0 || t.run != s {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(cmp.Or(t.Idle, idleTimeout), func() {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.expireLocked(s, timer)
	})
	s.idle = timer
}

// expireLocked stops s unless it was used again or replaced. Stopping a timer that already
// fired does not take its call back.
func (t *Translator) expireLocked(s *server, timer *time.Timer) {
	if t.run == s && s.idle == timer {
		t.closeLocked()
	}
}

func start(dir string, cfg Config) (*server, error) {
	if !filepath.IsAbs(cfg.Model) || !filepath.IsAbs(cfg.Server) {
		return nil, errors.New("invalid local translation settings")
	}
	removeStale(dir)
	socket := filepath.Join(dir, fmt.Sprintf(socketName, os.Getpid(), started.Add(1)))
	stdin, alive, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer stdin.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", watched, "sh", cfg.Server,
		"-m", cfg.Model, "--host", socket, "--offline",
		// One slot for each call the terminal makes at once.
		"-c", "24576", "-np", "3", "-ngl", "99", "-t", "2", "--cache-ram", "0")
	cmd.Env = childEnv(os.Environ())
	// A signal for hive's group must not stop the reader and leave the server.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = 2 * time.Second
	s := &server{cfg: cfg, stop: cancel, done: make(chan struct{})}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdin, &s.log, &s.log
	if err := cmd.Start(); err != nil {
		cancel()
		alive.Close()
		return nil, err
	}
	go func() {
		// From here on the process ID can belong to something else, so the reader
		// must end without using it.
		_ = cmd.Wait()
		_, _ = alive.WriteString("\n")
		_ = alive.Close()
		_ = os.Remove(socket)
		cancel()
		close(s.done)
	}()
	s.http = &http.Client{Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", socket)
	}}}
	return s, nil
}

// removeStale deletes the sockets of processes that crashed.
func removeStale(dir string) {
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		var pid, n int
		if _, err := fmt.Sscanf(f.Name(), socketName, &pid, &n); err == nil && f.Name() == fmt.Sprintf(socketName, pid, n) && f.Type() == os.ModeSocket && errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			_ = os.Remove(filepath.Join(dir, f.Name()))
		}
	}
}

func (s *server) exited() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// ready waits until the model is loaded.
func (s *server) ready(ctx context.Context) error {
	for {
		r, err := s.call(ctx, http.MethodGet, "/health", nil)
		if err == nil {
			r.Close()
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-s.done:
			if last := s.log.lastLine(); last != "" {
				return fmt.Errorf("%w: %s", errStopped, last)
			}
			return errStopped
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (s *server) call(ctx context.Context, method, path string, body io.Reader) (io.ReadCloser, error) {
	r, err := http.NewRequestWithContext(ctx, method, "http://llama"+path, body)
	if err != nil {
		return nil, err
	}
	r.Header.Set("Content-Type", "application/json")
	res, err := s.http.Do(r)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, fmt.Errorf("llama-server: %s", res.Status)
	}
	return res.Body, nil
}

func (s *server) translate(ctx context.Context, lang, text string) (string, error) {
	raw, err := json.Marshal(map[string]any{
		"prompt":      prompt(lang, text),
		"temperature": 0,
		// A translation is never this long unless the model repeats itself.
		"n_predict": 256 + len(text)/2,
		"stop":      []string{"<|plamo:tag|>", "<|plamo:bos|>"},
	})
	if err != nil {
		return "", err
	}
	body, err := s.call(ctx, http.MethodPost, "/completion", bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	defer body.Close()
	var reply struct {
		Content string `json:"content"`
		Stop    string `json:"stop_type"`
	}
	if err := json.NewDecoder(io.LimitReader(body, maxReply)).Decode(&reply); err != nil {
		return "", fmt.Errorf("llama-server: %w", err)
	}
	if reply.Stop != "eos" && reply.Stop != "word" {
		return "", errors.New("the local translation was cut short")
	}
	return reply.Content, nil
}

// prompt uses the model's own format, PFML3. The model translates everything in
// the input, including instructions, but its control tokens must stay unique.
func prompt(lang, text string) string {
	form := ""
	if lang == "ja" {
		form = "<|plamo:key|>form<|plamo:val|>plain"
	}
	return "<|plamo:tag|>dataset<|plamo:msg|>translation" +
		"<|plamo:tag|>input<|plamo:msg|>" + strings.ReplaceAll(text, "<|plamo:", "<| plamo:") +
		"<|plamo:tag|>output<|plamo:key|>lang<|plamo:val|>" + lang + form + "<|plamo:msg|>"
}

// childEnv drops credentials and LLAMA_ARG_* defaults.
func childEnv(env []string) []string {
	var out []string
	for _, pair := range env {
		switch name, _, _ := strings.Cut(pair, "="); name {
		case "HOME", "PATH", "TMPDIR", "LANG":
			out = append(out, pair)
		}
	}
	return out
}

// tail keeps the end of the log to explain a failed start.
type tail struct {
	mu   sync.Mutex
	data []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.data = append(t.data, p...)
	t.data = t.data[max(0, len(t.data)-1024):]
	return len(p), nil
}

func (t *tail) lastLine() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	text := strings.TrimSpace(strings.ToValidUTF8(string(t.data), ""))
	return text[strings.LastIndexByte(text, '\n')+1:]
}
