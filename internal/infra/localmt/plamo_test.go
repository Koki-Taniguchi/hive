package localmt

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// The test binary stands in for llama-server and for a hive that crashes.
func TestMain(m *testing.M) {
	if i := slices.Index(os.Args, "--host"); i > 0 {
		os.Exit(fakeServer(os.Args[slices.Index(os.Args, "-m")+1], os.Args[i+1]))
	}
	if dir := os.Getenv("LOCALMT_CRASH_DIR"); dir != "" {
		tr := &Translator{Dir: dir}
		if _, err := tr.Translate(context.Background(), Config{Model: "/ok.gguf", Server: os.Args[0]}, "ja", "pid"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		fmt.Println(tr.run.pid(context.Background()))
		_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
	}
	os.Exit(m.Run())
}

func fakeServer(model, socket string) int {
	if strings.Contains(model, "broken") {
		fmt.Fprintln(os.Stderr, "loading\nerror: failed to load model")
		return 1
	}
	ln, err := net.Listen("unix", socket)
	if err != nil {
		return 1
	}
	loaded := time.Now().Add(100 * time.Millisecond)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		if time.Now().Before(loaded) {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	mux.HandleFunc("POST /completion", func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			Prompt  string `json:"prompt"`
			Predict int    `json:"n_predict"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		reply := map[string]any{"content": q.Prompt, "stop_type": "eos"}
		switch {
		case strings.Contains(q.Prompt, "[pid]"):
			reply["content"] = strconv.Itoa(os.Getpid())
		case strings.Contains(q.Prompt, "[limit]"):
			reply["stop_type"] = "limit"
		case strings.Contains(q.Prompt, "[invalid]"):
			fmt.Fprint(w, "{")
			return
		case strings.Contains(q.Prompt, "[500]"):
			w.WriteHeader(http.StatusInternalServerError)
			return
		case strings.Contains(q.Prompt, "[hang]"):
			<-r.Context().Done()
			return
		case strings.Contains(q.Prompt, "[env]"):
			reply["content"] = strings.Join(os.Environ(), "\n")
		case strings.Contains(q.Prompt, "[exit]"):
			os.Exit(3)
		}
		_ = json.NewEncoder(w).Encode(reply)
	})
	_ = http.Serve(ln, mux)
	return 0
}

func (s *server) pid(ctx context.Context) string {
	text, err := s.translate(ctx, "ja", "[pid]")
	if err != nil {
		return err.Error()
	}
	return text
}

func newTranslator(t *testing.T) (*Translator, Config) {
	t.Helper()
	// t.TempDir can exceed the length limit of a socket path.
	dir, err := os.MkdirTemp("/tmp", "hive-mt-")
	if err != nil {
		t.Fatal(err)
	}
	tr := &Translator{Dir: dir}
	t.Cleanup(func() {
		tr.Close()
		left, _ := filepath.Glob(filepath.Join(dir, "*"))
		if len(left) != 0 {
			t.Error("left behind", left)
		}
		os.RemoveAll(dir)
	})
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return tr, Config{Model: "/ok.gguf", Server: exe}
}

func TestTranslateSharesOneServer(t *testing.T) {
	tr, cfg := newTranslator(t)
	pids := make([]string, 5)
	var jobs sync.WaitGroup
	for i := range pids {
		jobs.Go(func() {
			var err error
			if pids[i], err = tr.Translate(t.Context(), cfg, "ja", "[pid]"); err != nil {
				t.Error(err)
			}
		})
	}
	jobs.Wait()
	if len(slices.Compact(pids)) != 1 {
		t.Fatal("started several servers", pids)
	}
	// Another model replaces the server, and a crash is repaired by the next call.
	cfg.Model = "/other.gguf"
	second, err := tr.Translate(t.Context(), cfg, "ja", "[pid]")
	if err != nil || second == pids[0] {
		t.Fatal(second, err)
	}
	if _, err := tr.Translate(t.Context(), cfg, "ja", "[exit]"); err == nil {
		t.Fatal("translated by a dead server")
	}
	<-tr.run.done
	if third, err := tr.Translate(t.Context(), cfg, "ja", "[pid]"); err != nil || third == second {
		t.Fatal(third, err)
	}
}

func TestPrompt(t *testing.T) {
	tr, cfg := newTranslator(t)
	got, err := tr.Translate(t.Context(), cfg, "ja", "Run <|plamo:tag|>output & `go test`.\n\nNext.")
	want := "<|plamo:tag|>dataset<|plamo:msg|>translation<|plamo:tag|>input<|plamo:msg|>Run <| plamo:tag|>output & `go test`.\n\nNext.<|plamo:tag|>output<|plamo:key|>lang<|plamo:val|>ja<|plamo:key|>form<|plamo:val|>plain<|plamo:msg|>"
	if err != nil || got != want {
		t.Fatalf("%v\n got %q\nwant %q", err, got, want)
	}
	if got, err = tr.Translate(t.Context(), cfg, "zh", "Hi"); err != nil || !strings.HasSuffix(got, "<|plamo:val|>zh-hans<|plamo:msg|>") {
		t.Fatal(got, err)
	}
	if _, err := tr.Translate(t.Context(), cfg, "pt", "Hi"); err == nil {
		t.Fatal("accepted a language the model does not know")
	}
}

func TestFailures(t *testing.T) {
	tr, cfg := newTranslator(t)
	for _, text := range []string{"[limit]", "[invalid]", "[500]"} {
		if got, err := tr.Translate(t.Context(), cfg, "ja", text); err == nil || got != "" {
			t.Errorf("%s = %q, %v", text, got, err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := tr.Translate(ctx, cfg, "ja", "[hang]"); err == nil || ctx.Err() == nil {
		t.Fatal("ignored the deadline", err)
	}
	tr.Close()
	// Loading takes longer than this caller waits. The server stays for the next.
	ctx, cancel = context.WithTimeout(t.Context(), time.Millisecond)
	defer cancel()
	if _, err := tr.Translate(ctx, cfg, "ja", "Hi"); err != context.DeadlineExceeded {
		t.Fatal(err)
	}
	broken := cfg
	broken.Model = "/broken.gguf"
	if _, err := tr.Translate(t.Context(), broken, "ja", "Hi"); err == nil || err.Error() != "llama-server stopped: error: failed to load model" {
		t.Fatal(err)
	}
	for _, bad := range []Config{{}, {Model: "m.gguf", Server: cfg.Server}, {Model: cfg.Model, Server: "llama-server"}} {
		if _, err := tr.Translate(t.Context(), bad, "ja", "Hi"); err == nil {
			t.Error("started", bad)
		}
	}
}

func TestChildEnvironmentHasNoCredentials(t *testing.T) {
	t.Setenv("SOME_API_KEY", "hidden")
	t.Setenv("LLAMA_ARG_HOST", "0.0.0.0")
	tr, cfg := newTranslator(t)
	got, err := tr.Translate(t.Context(), cfg, "ja", "[env]")
	if err != nil || strings.Contains(got, "SOME_API_KEY") || strings.Contains(got, "LLAMA_ARG") || !strings.Contains(got, "PATH=") {
		t.Fatal(got, err)
	}
}

func TestServerStopsWhenUnused(t *testing.T) {
	tr, cfg := newTranslator(t)
	tr.Idle = 50 * time.Millisecond
	first, err := tr.Translate(t.Context(), cfg, "ja", "[pid]")
	if err != nil {
		t.Fatal(err)
	}
	// A translation in progress keeps it alive.
	ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer cancel()
	if _, err := tr.Translate(ctx, cfg, "ja", "[hang]"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	tr.mu.Lock()
	run := tr.run
	tr.mu.Unlock()
	if run == nil {
		t.Fatal("stopped during a translation")
	}
	select {
	case <-run.done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
	if second, err := tr.Translate(t.Context(), cfg, "ja", "[pid]"); err != nil || second == first {
		t.Fatal(second, err)
	}
}

func TestFiredTimerDoesNotStopAUsedServer(t *testing.T) {
	tr, cfg := newTranslator(t)
	var timers []*time.Timer
	for range 2 {
		if _, err := tr.Translate(t.Context(), cfg, "ja", "Hi"); err != nil {
			t.Fatal(err)
		}
		timers = append(timers, tr.run.idle)
	}
	run := tr.run
	tr.mu.Lock()
	defer tr.mu.Unlock()
	if tr.expireLocked(run, timers[0]); tr.run != run {
		t.Fatal("stopped by the timer of an earlier translation")
	}
	if tr.expireLocked(run, timers[1]); tr.run != nil {
		t.Fatal("still running")
	}
}

// The shell can be killed before or after it starts the reader.
func TestCloseLeavesNoProcess(t *testing.T) {
	tr, cfg := newTranslator(t)
	for i := range 20 {
		s, err := start(tr.Dir, cfg)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Duration(i) * time.Millisecond)
		s.stop()
		<-s.done
	}
	// Both the server and the reader have the directory in their arguments.
	var left []byte
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if left, _ = exec.Command("pgrep", "-f", tr.Dir).Output(); len(left) == 0 {
			return
		}
	}
	t.Fatalf("left behind %q", left)
}

func TestCancelledCallKeepsTheCurrentModel(t *testing.T) {
	tr, cfg := newTranslator(t)
	first, err := tr.Translate(t.Context(), cfg, "ja", "[pid]")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := tr.Translate(ctx, Config{Model: "/other.gguf", Server: cfg.Server}, "ja", "Hi"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	// Another translator of this process does not disturb it either.
	other := &Translator{Dir: tr.Dir}
	if _, err := other.Translate(t.Context(), cfg, "ja", "Hi"); err != nil {
		t.Fatal(err)
	}
	other.Close()
	if got, err := tr.Translate(t.Context(), cfg, "ja", "[pid]"); err != nil || got != first {
		t.Fatal(got, err)
	}
}

func TestServerStopsWhenHiveCrashes(t *testing.T) {
	dir, err := os.MkdirTemp("/tmp", "hive-mt-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), "LOCALMT_CRASH_DIR="+dir)
	out, err := cmd.Output()
	pid, convErr := strconv.Atoi(strings.TrimSpace(string(out)))
	if err == nil || convErr != nil {
		t.Fatal("the stand-in did not crash", string(out), err, convErr)
	}
	for deadline := time.Now().Add(5 * time.Second); syscall.Kill(pid, 0) == nil; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
			t.Fatal("llama-server outlived hive")
		}
	}
	// Only the crash above left a socket that nobody uses.
	keep := []string{fmt.Sprintf(socketName, os.Getppid(), 1), "translate-99999999-1.sock.backup", "translate-99999999-1.sock"}
	for _, name := range keep[:2] {
		ln, err := net.Listen("unix", filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		defer ln.Close()
	}
	if err := os.WriteFile(filepath.Join(dir, keep[2]), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if files, _ := os.ReadDir(dir); len(files) != 4 {
		t.Fatal("expected a stale socket", files)
	}
	removeStale(dir)
	files, _ := os.ReadDir(dir)
	left := make([]string, len(files))
	for i, f := range files {
		left[i] = f.Name()
	}
	slices.Sort(keep)
	if !slices.Equal(left, keep) {
		t.Fatal("wrong files left", left)
	}
}
