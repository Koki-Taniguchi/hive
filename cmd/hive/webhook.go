package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	managedinfra "github.com/Koki-Taniguchi/hive/internal/infra/managed"
	"github.com/Koki-Taniguchi/hive/internal/webhook"
)

const webhookUsage = `usage: hive webhook <command> [flags]

Commands:
  list        List configured webhooks
  add         Create a webhook trigger
  show        Show webhook configuration and endpoint path
  enable      Enable a webhook
  disable     Disable a webhook
  delete      Delete a webhook
  deliveries  Show recent webhook delivery history
  test        Send a signed synthetic delivery locally
  serve       Run the local HTTP webhook receiver
`

type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }
func (s *stringList) Set(v string) error {
	*s = append(*s, v)
	return nil
}

func manageWebhooks(ctx context.Context, home string, args []string, exec host.Executor, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, webhookUsage)
		return nil
	}
	// The interactive session comes here too, long after hive has started.
	pol, _, active, err := managedinfra.Load(home)
	if err != nil {
		return err
	}
	if active && !pol.WebhooksAllowed() {
		return errors.New("webhooks are disabled by managed policy")
	}
	store := automation.NewWebhookStore(home)
	now := time.Now().UTC()

	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("webhook list", flag.ContinueOnError)
		project := fs.String("project", "", "only this project directory")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		hooks, err := store.ListHooks()
		if err != nil {
			return err
		}
		filterProj := ""
		if strings.TrimSpace(*project) != "" {
			filterProj, _ = filepath.Abs(*project)
		}
		count := 0
		for _, h := range hooks {
			if filterProj != "" && h.Project != filterProj {
				continue
			}
			count++
			state := "disabled"
			if h.Enabled {
				state = "enabled"
			}
			rate := h.RateLimitPerMin
			if rate == 0 {
				rate = webhook.DefaultRateLimitPerMin
			}
			fmt.Fprintf(out, "%-18s  %-8s  coalesce=%-5s  rate=%d/m  /webhooks/%s  %s\n",
				h.ID, state, fmt.Sprintf("%ds", h.CoalesceSeconds), rate, h.ID, h.Name)
		}
		if count == 0 {
			fmt.Fprintln(out, "No webhooks configured.")
		}
		return nil

	case "add":
		fs := flag.NewFlagSet("webhook add", flag.ContinueOnError)
		name := fs.String("name", "", "webhook name")
		prompt := fs.String("prompt", "", "prompt template (e.g. 'Triage {{event}}: {{issue.title}}')")
		project := fs.String("project", "", "project directory")
		secret := fs.String("secret", "", "HMAC-SHA256 secret (auto-generated if omitted)")
		target := fs.String("target", string(webhook.TargetNewThread), "new_thread | reuse_thread | fresh_session")
		threadID := fs.String("thread", "", "target thread ID")
		coalesce := fs.Int("coalesce", 0, "coalesce window in seconds (0 or 10..3600)")
		rateLimit := fs.Int("rate-limit", 0, "requests per minute (0 = default 60)")
		providerName := fs.String("provider", "", "provider override")
		modelName := fs.String("model", "", "model override")
		effort := fs.String("effort", "", "reasoning effort override")
		mode := fs.String("mode", "", "permission mode ("+modeNames+")")
		disabled := fs.Bool("disabled", false, "create in disabled state")
		var filterFlags stringList
		fs.Var(&filterFlags, "filter", "filter rule path:op:value (repeatable)")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		if err := checkMode(*mode); err != nil {
			return err
		}
		proj := strings.TrimSpace(*project)
		if proj == "" {
			wd, err := os.Getwd()
			if err != nil {
				return err
			}
			proj = wd
		} else if abs, err := filepath.Abs(proj); err == nil {
			proj = abs
		}
		filters, err := parseWebhookFilters(filterFlags)
		if err != nil {
			return err
		}
		created, err := store.CreateHook(ctx, webhook.Hook{
			Name:            *name,
			Project:         proj,
			Secret:          *secret,
			PromptTemplate:  *prompt,
			Provider:        *providerName,
			Model:           *modelName,
			Effort:          *effort,
			Mode:            *mode,
			ThreadID:        *threadID,
			TargetKind:      webhook.TargetKind(*target),
			Enabled:         !*disabled,
			Filters:         filters,
			CoalesceSeconds: *coalesce,
			RateLimitPerMin: *rateLimit,
		}, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Created webhook %s (%s)\n", created.ID, created.Name)
		fmt.Fprintf(out, "Endpoint: POST /webhooks/%s\n", created.ID)
		fmt.Fprintf(out, "Secret:   %s\n", created.Secret)
		return nil

	case "show":
		if len(args) < 2 {
			return errors.New("usage: hive webhook show <id> [--show-secret]")
		}
		id := args[1]
		fs := flag.NewFlagSet("webhook show <id>", flag.ContinueOnError)
		showSecret := fs.Bool("show-secret", false, "print the HMAC secret")
		if err := parseOptions(fs, afterID(args[1:]), out); err != nil {
			return err
		}
		h, ok, err := store.GetHook(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("webhook %q not found", id)
		}
		fmt.Fprintf(out, "ID:       %s\n", h.ID)
		fmt.Fprintf(out, "Name:     %s\n", h.Name)
		fmt.Fprintf(out, "Enabled:  %v\n", h.Enabled)
		fmt.Fprintf(out, "Project:  %s\n", h.Project)
		fmt.Fprintf(out, "Endpoint: POST /webhooks/%s\n", h.ID)
		if *showSecret {
			fmt.Fprintf(out, "Secret:   %s\n", h.Secret)
		} else {
			fmt.Fprintf(out, "Secret:   %s (use --show-secret to reveal)\n", maskSecret(h.Secret))
		}
		fmt.Fprintf(out, "Target:   %s", h.TargetKind)
		if h.ThreadID != "" {
			fmt.Fprintf(out, " (thread %s)", h.ThreadID)
		}
		fmt.Fprintln(out)
		rate := h.RateLimitPerMin
		if rate == 0 {
			rate = webhook.DefaultRateLimitPerMin
		}
		fmt.Fprintf(out, "Limits:   coalesce=%ds  rate=%d/min\n", h.CoalesceSeconds, rate)
		if len(h.Filters) > 0 {
			fmt.Fprintln(out, "Filters:")
			for _, f := range h.Filters {
				fmt.Fprintf(out, "  - %s %s %q\n", f.Path, f.Op, f.Value)
			}
		}
		fmt.Fprintf(out, "Template: %s\n", h.PromptTemplate)
		return nil

	case "enable":
		id, err := parseID("webhook enable <id>", args[1:], out)
		if err != nil {
			return err
		}
		h, err := store.SetEnabled(ctx, id, true, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Enabled webhook %s (%s)\n", h.ID, h.Name)
		return nil

	case "disable":
		id, err := parseID("webhook disable <id>", args[1:], out)
		if err != nil {
			return err
		}
		h, err := store.SetEnabled(ctx, id, false, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Disabled webhook %s (%s)\n", h.ID, h.Name)
		return nil

	case "delete", "rm":
		id, err := parseID("webhook delete <id>", args[1:], out)
		if err != nil {
			return err
		}
		ok, err := store.DeleteHook(ctx, id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("webhook %q not found", id)
		}
		fmt.Fprintf(out, "Deleted webhook %s\n", id)
		return nil

	case "deliveries":
		fs := flag.NewFlagSet("webhook deliveries [id]", flag.ContinueOnError)
		limit := fs.Int("limit", 20, "max entries")
		hookID := ""
		rest := args[1:]
		if len(rest) > 0 && !strings.HasPrefix(rest[0], "-") {
			hookID = rest[0]
			rest = rest[1:]
		}
		if err := parseOptions(fs, rest, out); err != nil {
			return err
		}
		records, err := store.ListDeliveries(hookID, *limit)
		if err != nil {
			return err
		}
		if len(records) == 0 {
			fmt.Fprintln(out, "No webhook deliveries recorded.")
			return nil
		}
		for _, rec := range records {
			fmt.Fprintf(out, "%s  %-18s  %-17s  event=%-14s  thread=%-12s  %s\n",
				rec.ReceivedAt.UTC().Format(time.RFC3339), rec.HookID, rec.Status, rec.EventType, rec.ThreadID, rec.Reason)
		}
		return nil

	case "test":
		if len(args) < 2 {
			return errors.New("usage: hive webhook test <id> [--event NAME] [--payload JSON]")
		}
		id := args[1]
		fs := flag.NewFlagSet("webhook test <id>", flag.ContinueOnError)
		evType := fs.String("event", "test", "event type header")
		payload := fs.String("payload", `{"action":"test"}`, "JSON payload")
		if err := parseOptions(fs, afterID(args[1:]), out); err != nil {
			return err
		}
		h, ok, err := store.GetHook(id)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("webhook %q not found", id)
		}
		var disp automation.Dispatcher
		if exec != nil {
			disp = automation.HostDispatcher{Host: exec}
		}
		recv := &automation.WebhookReceiver{Store: store, Dispatch: disp}
		body := []byte(*payload)
		rec, status, err := recv.Receive(ctx, id, webhook.IncomingEvent{
			DeliveryID: fmt.Sprintf("test_%d", now.UnixNano()),
			EventType:  *evType,
			Signature:  webhook.Sign(h.Secret, body),
			Body:       body,
			ReceivedAt: now,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "HTTP %d  status=%s  thread=%s  %s\n", status, rec.Status, rec.ThreadID, rec.Reason)
		return nil

	case "serve":
		fs := flag.NewFlagSet("webhook serve", flag.ContinueOnError)
		listen := fs.String("listen", "127.0.0.1:8787", "address to bind (default localhost-only)")
		if err := parseOptions(fs, args[1:], out); err != nil {
			return err
		}
		var disp automation.Dispatcher
		if exec != nil {
			disp = automation.HostDispatcher{Host: exec}
		}
		recv := &automation.WebhookReceiver{Store: store, Dispatch: disp}
		go recv.StartLoop(ctx)
		srv := &http.Server{
			Addr:              *listen,
			Handler:           recv.Handler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			<-ctx.Done()
			shutCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			_ = srv.Shutdown(shutCtx)
		}()
		fmt.Fprintf(out, "Listening for webhooks on http://%s/webhooks/<id>\n", *listen)
		err := srv.ListenAndServe()
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err

	default:
		return fmt.Errorf("unknown webhook command %q\n\n%s", args[0], webhookUsage)
	}
}

func parseWebhookFilters(raw []string) ([]webhook.Filter, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]webhook.Filter, 0, len(raw))
	for _, spec := range raw {
		parts := strings.SplitN(spec, ":", 3)
		if len(parts) < 2 {
			return nil, fmt.Errorf("invalid --filter %q (use path:op or path:op:value)", spec)
		}
		f := webhook.Filter{
			Path: strings.TrimSpace(parts[0]),
			Op:   webhook.FilterOp(strings.TrimSpace(parts[1])),
		}
		if len(parts) == 3 {
			f.Value = parts[2]
		}
		out = append(out, f)
	}
	return out, nil
}

func maskSecret(secret string) string {
	if len(secret) <= 8 {
		return "****"
	}
	return secret[:4] + "…" + secret[len(secret)-4:]
}
