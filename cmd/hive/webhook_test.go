package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/webhook"
)

func TestManageWebhooksCLI(t *testing.T) {
	home := t.TempDir()
	proj := t.TempDir()
	ctx := context.Background()
	stub := &stubHost{reply: "Handled webhook"}

	var out bytes.Buffer
	if err := manageWebhooks(ctx, home, []string{"list"}, stub, &out); err != nil {
		t.Fatalf("list empty: %v", err)
	}
	if !strings.Contains(out.String(), "No webhooks configured") {
		t.Fatalf("expected empty list message, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{
		"add",
		"--name", "Deploy Hook",
		"--prompt", "Deploy {{event}}: {{ref}}",
		"--project", proj,
		"--filter", "ref:prefix:refs/heads/",
		"--rate-limit", "30",
	}, stub, &out); err != nil {
		t.Fatalf("add failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	fields := strings.Fields(lines[0])
	if len(fields) < 3 || fields[0] != "Created" {
		t.Fatalf("unexpected add output: %q", out.String())
	}
	id := fields[2]

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"show", id}, stub, &out); err != nil {
		t.Fatalf("show failed: %v", err)
	}
	if !strings.Contains(out.String(), "Deploy Hook") || !strings.Contains(out.String(), "--show-secret") {
		t.Fatalf("unexpected show output: %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"test", id, "--event", "push", "--payload", `{"ref":"refs/heads/main"}`}, stub, &out); err != nil {
		t.Fatalf("test delivery failed: %v", err)
	}
	if !strings.Contains(out.String(), "status=dispatched") {
		t.Fatalf("expected dispatched status, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"deliveries", id}, stub, &out); err != nil {
		t.Fatalf("deliveries failed: %v", err)
	}
	if !strings.Contains(out.String(), "dispatched") {
		t.Fatalf("expected delivery record, got %q", out.String())
	}

	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"disable", id}, stub, &out); err != nil {
		t.Fatalf("disable failed: %v", err)
	}
	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"enable", id}, stub, &out); err != nil {
		t.Fatalf("enable failed: %v", err)
	}
	out.Reset()
	if err := manageWebhooks(ctx, home, []string{"delete", id}, stub, &out); err != nil {
		t.Fatalf("delete failed: %v", err)
	}
}

func TestWebhookCommandsObeyTheManagedPolicy(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "managed-policy.json")
	for body, want := range map[string]string{
		`{"version":1,"allow_webhooks":false}`: "disabled by managed policy",
		"broken":                               "invalid managed policy",
	} {
		if err := os.WriteFile(file, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := manageWebhooks(t.Context(), home, []string{"list"}, nil, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", body, err)
		}
	}
	if err := os.WriteFile(file, []byte(`{"version":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := manageWebhooks(t.Context(), home, []string{"list"}, nil, io.Discard); err != nil {
		t.Error(err)
	}
}

func TestServeObeysManagedWebhookPolicy(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	t.Setenv("HIVE_MANAGED_POLICY", "")
	t.Setenv("HIVE_MODEL_AUTO_REFRESH", "0")
	home := filepath.Join(w.dir, "store")
	now := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)

	store := automation.NewWebhookStore(home)
	hook, err := store.CreateHook(t.Context(), webhook.Hook{
		Name:           "Held Hook",
		Project:        w.dir,
		Secret:         "secret",
		PromptTemplate: "echo {{msg}}",
		Provider:       "codex",
		Enabled:        true,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"msg":"held-before-policy"}`)
	recv := &automation.WebhookReceiver{Store: store, Now: func() time.Time { return now }}
	rec, status, err := recv.Receive(t.Context(), hook.ID, webhook.IncomingEvent{
		DeliveryID: "d-held-1",
		EventType:  "push",
		Signature:  webhook.Sign("secret", body),
		Body:       body,
		ReceivedAt: now,
	})
	if err != nil || status != http.StatusAccepted || rec.Status != webhook.StatusQueued {
		t.Fatalf("seed held batch: status=%d rec=%+v err=%v", status, rec, err)
	}

	policyFile := filepath.Join(home, "managed-policy.json")
	if err := os.WriteFile(policyFile, []byte(`{"version":1,"allow_webhooks":false}`), 0600); err != nil {
		t.Fatal(err)
	}

	// CLI commands remain refused under allow_webhooks:false.
	for _, args := range [][]string{
		{"serve", "--webhook-listen", "127.0.0.1:0"},
		{"webhook", "list"},
		{"webhook", "test", hook.ID},
		{"webhook", "serve", "--listen", "127.0.0.1:0"},
	} {
		if got := invoke(t, 1, args...); !strings.Contains(got, "disabled by managed policy") {
			t.Errorf("%v: got %q, want disabled by managed policy", args, got)
		}
	}

	// Interactive TUI /webhook command also stays refused under allow_webhooks:false.
	tuiIn, err := os.CreateTemp(t.TempDir(), "stdin")
	if err != nil {
		t.Fatal(err)
	}
	defer tuiIn.Close()
	if _, err := tuiIn.WriteString("/webhook list\n/exit\n"); err != nil {
		t.Fatal(err)
	}
	if _, err := tuiIn.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	var tuiOut, tuiErr bytes.Buffer
	if code := (endpoints{
		connect:     func(string) (host.Executor, error) { return &stubHost{}, nil },
		interactive: true,
	}).run(t.Context(), []string{"--no-orch", "-C", w.dir}, tuiIn, &tuiOut, &tuiErr); code != 0 {
		t.Fatalf("interactive TUI exited %d: %s %s", code, tuiOut.String(), tuiErr.String())
	}
	if !strings.Contains(tuiErr.String(), "webhooks are disabled by managed policy") {
		t.Fatalf("TUI /webhook stderr = %q, want disabled by managed policy", tuiErr.String())
	}

	// Plain `hive serve` must not start whRecv.StartLoop or dispatch held batches.
	runServe := func(wait func(context.Context, host.Executor)) {
		t.Helper()
		var out, stderr bytes.Buffer
		in, err := os.CreateTemp(t.TempDir(), "stdin")
		if err != nil {
			t.Fatal(err)
		}
		defer in.Close()
		code := endpoints{
			serve: func(ctx context.Context, _ string, _ tx.Locker, local host.Executor) error {
				wait(ctx, local)
				return nil
			},
		}.run(t.Context(), []string{"serve"}, in, &out, &stderr)
		if code != 0 {
			t.Fatalf("serve exited %d: %s %s", code, out.String(), stderr.String())
		}
	}

	readOfflineCount := func() int {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(home, "userdata", "webhooks.json"))
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			OfflineQueue []json.RawMessage `json:"offline_queue"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		return len(doc.OfflineQueue)
	}

	runServe(func(ctx context.Context, local host.Executor) {
		deadline := time.Now().Add(200 * time.Millisecond)
		for time.Now().Before(deadline) {
			res, err := local.Call(ctx, host.Request{Op: host.List}, host.Events{})
			if err == nil && len(res.Threads) > 0 {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	})

	if n := readOfflineCount(); n != 1 {
		t.Fatalf("held batches on disk = %d, want 1 while allow_webhooks is false", n)
	}
	if dlvs, err := store.ListDeliveries(hook.ID, 10); err != nil || len(dlvs) != 1 {
		t.Fatalf("deliveries while forbidden = %+v (err=%v), want only the initial queued entry", dlvs, err)
	}

	// Once policy allows webhooks again, serve dispatches the held batch.
	if err := os.WriteFile(policyFile, []byte(`{"version":1,"allow_webhooks":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	runServe(func(ctx context.Context, local host.Executor) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if readOfflineCount() == 0 {
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	})
	if n := readOfflineCount(); n != 0 {
		t.Fatalf("held batches on disk after re-enabling = %d, want 0", n)
	}
}
