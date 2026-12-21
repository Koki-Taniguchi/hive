package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/scm"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

const prUsage = `usage: hive pr <command> [flags]

Commands:
  list     List PR watches and thread-linked pull requests
  watch    Watch a pull request and wake a thread on CI/review/conflict/merge events
           [url] --thread <id> [--fix [--owner <thread-id>] [--max-attempts 3]]
  unwatch  Stop watching a pull request
  status   Show details for a PR watch or read a PR snapshot
  check    Poll a watched pull request immediately
  link     Link a pull request to a thread
  unlink   Unlink a pull request from a thread
  create   Open a pull request via gh and optionally link/watch it
  comment  Post a comment on a pull request
  merge    Merge a pull request (rejects if HEAD commit moved since last read)
`

func managePRs(ctx context.Context, home string, args []string, exec host.Executor, client scm.Client, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		fmt.Fprint(out, prUsage)
		return nil
	}
	if client == nil {
		client = scm.GitHub{}
	}
	store := automation.NewPRWatchStore(home)
	now := time.Now().UTC()

	switch args[0] {
	case "list", "ls":
		fs := flag.NewFlagSet("pr list", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		all := fs.Bool("all", false, "include stopped watches")
		threadFilter := fs.String("thread", "", "filter by thread ID")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		watches, err := store.ListWatches(!*all)
		if err != nil {
			return err
		}
		links, err := store.Links(*threadFilter)
		if err != nil {
			return err
		}
		shownW := 0
		for _, w := range watches {
			if *threadFilter != "" && w.ThreadID != *threadFilter {
				continue
			}
			if shownW == 0 {
				fmt.Fprintln(out, "Watches:")
			}
			shownW++
			state := "active"
			if !w.Active {
				state = "stopped(" + w.StopReason + ")"
			}
			fmt.Fprintf(out, "  %-18s  %-22s  thread=%-12s  %s\n", w.ID, state, shortID(w.ThreadID), prDisplay(w.Ref))
		}
		if len(links) > 0 {
			fmt.Fprintln(out, "Linked PRs:")
			for _, l := range links {
				fmt.Fprintf(out, "  thread=%-12s  head=%-10s  %s\n", shortID(l.ThreadID), shortSHA(l.LastReadSHA), prDisplay(l.Ref))
			}
		}
		if shownW == 0 && len(links) == 0 {
			fmt.Fprintln(out, "No PR watches or linked pull requests.")
		}
		return nil

	case "watch":
		fs := flag.NewFlagSet("pr watch", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		threadID := fs.String("thread", "", "thread ID to wake on PR events (required)")
		project := fs.String("project", "", "project directory")
		selfAuthor := fs.String("self", "", "ignore comments from this author (default: gh authenticated user)")
		fix := fs.Bool("fix", false, "route failing checks and requested changes to the branch owner")
		owner := fs.String("owner", "", "repair thread ID (defaults to the watching thread)")
		limit := fs.Int("max-attempts", prwatch.DefaultAttempts, "maximum repair attempts for this watch")
		rest, rawURL := extractPositionalURL(args[1:])
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if rawURL == "" && fs.NArg() > 0 {
			rawURL = fs.Arg(0)
		}
		if strings.TrimSpace(*threadID) == "" {
			return errors.New("usage: hive pr watch [pr-url] --thread <thread-id> [--fix [--owner <id>] [--max-attempts 3]]")
		}
		if !*fix && (*owner != "" || *limit != prwatch.DefaultAttempts) {
			return errors.New("--owner and --max-attempts require --fix")
		}
		proj := resolveProjectDir(*project)
		var target automation.RepairWorkspace
		if *fix {
			if *owner == "" {
				*owner = *threadID
			}
			var err error
			target, err = (automation.HostDispatcher{Host: exec}).RepairWorkspace(ctx, *threadID, *owner)
			if err != nil {
				return err
			}
			proj = target.Directory
		}
		ref, err := resolvePRRef(ctx, client, proj, rawURL)
		if err != nil {
			return err
		}
		isSubagent := false
		if exec != nil {
			_, isSub, err := (automation.HostDispatcher{Host: exec}).ThreadInactive(ctx, *threadID)
			if err == nil {
				isSubagent = isSub
			}
		}
		self := strings.TrimSpace(*selfAuthor)
		if self == "" {
			self = client.CurrentUser(ctx, proj)
		}
		var repair prwatch.Repair
		if *fix {
			snap, err := client.FetchSnapshot(ctx, proj, ref)
			if err != nil {
				return err
			}
			if snap.Ref.Key() != ref.Key() {
				return errors.New("PR reference changed during registration")
			}
			if err := automation.CheckRepairCheckout(ctx, target, snap, checkoutReader(client)); err != nil {
				return err
			}
			repair = prwatch.Repair{Owner: *owner, Branch: snap.HeadBranch, Limit: *limit, State: "watching"}
		}
		watch, err := store.StartWatchWithRepair(ctx, *threadID, proj, ref, self, isSubagent, now, repair)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Watching %s (%s) -> thread %s (poll every %s)\n",
			prDisplay(watch.Ref), watch.ID, shortID(watch.ThreadID), prwatch.DefaultPollInterval)
		printRepair(out, watch.Repair)
		return nil

	case "unwatch":
		if len(args) < 2 {
			return errors.New("usage: hive pr unwatch <watch-id-or-pr-url>")
		}
		updated, err := store.StopWatch(ctx, args[1], "stopped", now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Stopped watching %s (%s)\n", prDisplay(updated.Ref), updated.ID)
		return nil

	case "status", "read":
		if len(args) < 2 {
			return errors.New("usage: hive pr status <watch-id-or-pr-url>")
		}
		if w, ok, err := store.GetWatch(args[1]); err == nil && ok {
			fmt.Fprintf(out, "Watch:    %s  active=%v  stop_reason=%s\n", w.ID, w.Active, w.StopReason)
			fmt.Fprintf(out, "PR:       %s\n", prDisplay(w.Ref))
			fmt.Fprintf(out, "Thread:   %s\n", w.ThreadID)
			fmt.Fprintf(out, "HEAD SHA: %s\n", w.LastHeadSHA)
			printRepair(out, w.Repair)
			fmt.Fprintf(out, "Counters: comment_wakes=%d/%d  read_failures=%d/%d\n",
				w.CommentOnlyWakes, prwatch.MaxCommentOnlyWakes, w.ReadFailures, prwatch.MaxReadFailures)
			if !w.LastCheckedAt.IsZero() {
				fmt.Fprintf(out, "Checked:  %s\n", w.LastCheckedAt.UTC().Format(time.RFC3339))
			}
			return nil
		}
		proj := resolveProjectDir("")
		ref, err := resolvePRRef(ctx, client, proj, args[1])
		if err != nil {
			return err
		}
		snap, err := client.FetchSnapshot(ctx, proj, ref)
		if err != nil {
			return err
		}
		_ = store.RecordReadSHA(ctx, ref, snap.HeadSHA)
		fmt.Fprintf(out, "PR:       %s\n", prDisplay(snap.Ref))
		fmt.Fprintf(out, "Title:    %s\n", terminal.Safe(snap.Title))
		fmt.Fprintf(out, "State:    %s  draft=%v  mergeable=%v  conflicts=%v\n", snap.State, snap.Draft, snap.Mergeable, snap.HasConflicts)
		fmt.Fprintf(out, "Branch:   %s -> %s  HEAD=%s\n", terminal.Safe(snap.HeadBranch), terminal.Safe(snap.BaseBranch), terminal.Safe(snap.HeadSHA))
		if snap.Incomplete {
			fmt.Fprintln(out, "Incomplete PR data. Automatic repair waits for a complete snapshot.")
		} else if snap.State == prwatch.StateOpen {
			inline := 0
			for _, c := range snap.Comments {
				if c.Inline {
					inline++
				}
			}
			fmt.Fprintf(out, "Reviews:  %d unresolved inline comment(s)\n", inline)
		}
		if len(snap.Checks) > 0 {
			fmt.Fprintln(out, "Checks:")
			for _, c := range snap.Checks {
				fmt.Fprintf(out, "  - %-30s %s\n", terminal.Safe(c.Name), c.State)
			}
		}
		return nil

	case "check":
		if len(args) < 2 {
			return errors.New("usage: hive pr check <watch-id>")
		}
		var disp automation.Dispatcher
		var insp automation.ThreadInspector
		if exec != nil {
			hd := automation.HostDispatcher{Host: exec}
			disp = hd
			insp = hd
		}
		mon := &automation.PRMonitor{
			Store:     store,
			Fetcher:   client,
			Dispatch:  disp,
			Inspector: insp,
			Checkout:  checkoutReader(client),
		}
		updated, events, err := mon.CheckWatch(ctx, args[1])
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Checked %s (%s)  active=%v  events=%d\n", prDisplay(updated.Ref), updated.ID, updated.Active, len(events))
		printRepair(out, updated.Repair)
		for _, ev := range events {
			fmt.Fprintf(out, "  - [%s] %s\n", ev.Kind, ev.Summary)
		}
		return nil

	case "link":
		fs := flag.NewFlagSet("pr link", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		threadID := fs.String("thread", "", "thread ID (required)")
		project := fs.String("project", "", "project directory")
		rest, rawURL := extractPositionalURL(args[1:])
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if rawURL == "" && fs.NArg() > 0 {
			rawURL = fs.Arg(0)
		}
		if strings.TrimSpace(*threadID) == "" {
			return errors.New("usage: hive pr link <pr-url> --thread <thread-id>")
		}
		proj := resolveProjectDir(*project)
		ref, err := resolvePRRef(ctx, client, proj, rawURL)
		if err != nil {
			return err
		}
		link, err := store.Link(ctx, *threadID, proj, ref, now)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Linked %s to thread %s\n", prDisplay(link.Ref), shortID(link.ThreadID))
		return nil

	case "unlink":
		fs := flag.NewFlagSet("pr unlink", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		threadID := fs.String("thread", "", "thread ID (required)")
		rest, rawURL := extractPositionalURL(args[1:])
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if rawURL == "" && fs.NArg() > 0 {
			rawURL = fs.Arg(0)
		}
		if strings.TrimSpace(*threadID) == "" || rawURL == "" {
			return errors.New("usage: hive pr unlink <pr-url> --thread <thread-id>")
		}
		ref, err := prwatch.ParsePRURL(rawURL)
		if err != nil {
			return err
		}
		ok, err := store.Unlink(ctx, *threadID, ref)
		if err != nil {
			return err
		}
		if !ok {
			return errors.New("pull request link not found")
		}
		fmt.Fprintf(out, "Unlinked %s from thread %s\n", prDisplay(ref), shortID(*threadID))
		return nil

	case "create":
		fs := flag.NewFlagSet("pr create", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		title := fs.String("title", "", "pull request title (required)")
		body := fs.String("body", "", "pull request description")
		base := fs.String("base", "", "base branch")
		head := fs.String("head", "", "head branch")
		draft := fs.Bool("draft", false, "create as draft PR")
		project := fs.String("project", "", "project directory")
		threadID := fs.String("thread", "", "thread ID to auto-link")
		watch := fs.Bool("watch", false, "also start watching the created PR (requires --thread)")
		if err := fs.Parse(args[1:]); err != nil {
			return err
		}
		proj := resolveProjectDir(*project)
		ref, err := client.CreatePR(ctx, proj, scm.CreateRequest{
			Title: *title,
			Body:  *body,
			Base:  *base,
			Head:  *head,
			Draft: *draft,
		})
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "Created PR %s\n", prDisplay(ref))
		if strings.TrimSpace(*threadID) != "" {
			_, _ = store.Link(ctx, *threadID, proj, ref, now)
			if *watch {
				self := client.CurrentUser(ctx, proj)
				if w, err := store.StartWatch(ctx, *threadID, proj, ref, self, false, now); err == nil {
					fmt.Fprintf(out, "Watching %s (%s) -> thread %s\n", prDisplay(w.Ref), w.ID, shortID(w.ThreadID))
				}
			}
		}
		return nil

	case "comment":
		fs := flag.NewFlagSet("pr comment", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		body := fs.String("body", "", "comment text (required)")
		project := fs.String("project", "", "project directory")
		rest, rawURL := extractPositionalURL(args[1:])
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if rawURL == "" && fs.NArg() > 0 {
			rawURL = fs.Arg(0)
		}
		proj := resolveProjectDir(*project)
		ref, err := resolvePRRef(ctx, client, proj, rawURL)
		if err != nil {
			return err
		}
		if err := client.CommentPR(ctx, proj, ref, *body); err != nil {
			return err
		}
		fmt.Fprintf(out, "Commented on %s\n", prDisplay(ref))
		return nil

	case "merge":
		fs := flag.NewFlagSet("pr merge", flag.ContinueOnError)
		fs.SetOutput(io.Discard)
		method := fs.String("method", "squash", "merge | squash | rebase")
		deleteBranch := fs.Bool("delete-branch", false, "delete remote branch after merge")
		headSHA := fs.String("head-sha", "", "expected HEAD commit SHA (defaults to last read SHA)")
		project := fs.String("project", "", "project directory")
		rest, rawURL := extractPositionalURL(args[1:])
		if err := fs.Parse(rest); err != nil {
			return err
		}
		if rawURL == "" && fs.NArg() > 0 {
			rawURL = fs.Arg(0)
		}
		proj := resolveProjectDir(*project)
		ref, err := resolvePRRef(ctx, client, proj, rawURL)
		if err != nil {
			return err
		}
		expected := strings.TrimSpace(*headSHA)
		if expected == "" {
			expected, _ = store.LastReadSHA(ref)
		}
		if err := client.MergePR(ctx, proj, ref, scm.MergeRequest{
			ExpectedHeadSHA: expected,
			Method:          *method,
			DeleteBranch:    *deleteBranch,
		}); err != nil {
			return err
		}
		fmt.Fprintf(out, "Merged %s (%s)\n", prDisplay(ref), *method)
		return nil

	default:
		return fmt.Errorf("unknown pr command %q\n\n%s", args[0], prUsage)
	}
}

func checkoutReader(client scm.Client) automation.CheckoutReader {
	if reader, ok := client.(interface {
		CheckoutHead(context.Context, string) (string, string, error)
	}); ok {
		return reader.CheckoutHead
	}
	return scm.GitHub{}.CheckoutHead
}

func printRepair(out io.Writer, r prwatch.Repair) {
	if !r.Enabled() {
		return
	}
	fmt.Fprintf(out, "Repair owner=%s branch=%s attempts=%d/%d state=%s\n", terminal.Safe(r.Owner), terminal.Safe(r.Branch), r.Attempts, r.Limit, r.State)
	if r.VerifiedHead != "" {
		fmt.Fprintf(out, "Checks passed at %s\n", terminal.Safe(r.VerifiedHead))
	}
}

func resolveProjectDir(project string) string {
	proj := strings.TrimSpace(project)
	if proj == "" {
		wd, err := os.Getwd()
		if err == nil {
			return wd
		}
		return ""
	}
	if abs, err := filepath.Abs(proj); err == nil {
		return abs
	}
	return proj
}

func resolvePRRef(ctx context.Context, client scm.Client, projectDir, rawURL string) (prwatch.PRRef, error) {
	if strings.TrimSpace(rawURL) != "" {
		return prwatch.ParsePRURL(rawURL)
	}
	return client.DetectBranchPR(ctx, projectDir)
}

func extractPositionalURL(args []string) ([]string, string) {
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		return args[1:], args[0]
	}
	return args, ""
}

func prDisplay(ref prwatch.PRRef) string {
	if ref.URL != "" {
		return ref.URL
	}
	return ref.Key()
}

func shortID(id string) string {
	if len(id) > 10 {
		return id[:10]
	}
	return id
}

func shortSHA(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	if sha == "" {
		return "-"
	}
	return sha
}
