package memimport

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/memimport"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

const maxFactChecks = 4 // at once

// Options controls a per-project memory import and fact-checking run.
type Options struct {
	Project   string
	Providers []string
	DryRun    bool
	NoLLM     bool
	JSON      bool
	Provider  string // optional LLM verifier provider override
	Model     string // optional LLM verifier model override
	Getenv    func(string) string
}

// Summary reports the complete result of a memory import run.
type Summary struct {
	Project      string                   `json:"project"`
	DryRun       bool                     `json:"dry_run"`
	UsedLLM      bool                     `json:"used_llm"`
	Stats        CollectStats             `json:"stats"`
	LocalResults []memimport.Result       `json:"local_results,omitempty"`
	Verified     []memimport.VerifiedNote `json:"verified,omitempty"`
	Dropped      []memimport.VerifiedNote `json:"dropped,omitempty"`
	Saved        []string                 `json:"saved,omitempty"`
	Skipped      []string                 `json:"skipped,omitempty"`
}

// Run collects folder-scoped memories from Claude Code, Codex, Antigravity,
// and Pi, runs deterministic Layer-1 workspace verification, optionally runs
// Layer-2 LLM code fact-checking (ON by default unless DryRun or NoLLM), and
// saves verified notes to hive's project memory store.
func Run(ctx context.Context, opts Options, api host.Executor, out io.Writer) (Summary, error) {
	project := opts.Project
	if project == "" {
		wd, err := os.Getwd()
		if err != nil {
			return Summary{}, err
		}
		project = wd
	}
	absProject, err := filepath.Abs(project)
	if err != nil {
		return Summary{}, err
	}
	absProject = filepath.Clean(absProject)

	summary := Summary{
		Project: absProject,
		DryRun:  opts.DryRun,
	}

	// Read existing hive project notes for deduplication and revision guard.
	var existing domain.Memory
	if api != nil {
		res, err := api.Call(ctx, host.Request{Op: host.Notes, Project: absProject}, host.Events{})
		if err != nil {
			return summary, fmt.Errorf("read existing project memory: %w", err)
		}
		if res.Memory != nil {
			existing = *res.Memory
		}
	}

	candidates, stats, err := Collect(ctx, absProject, opts.Providers, opts.Getenv)
	if err != nil {
		return summary, err
	}
	summary.Stats = stats

	probe := NewWorkspaceFS(absProject)
	localResults := memimport.VerifyLocal(candidates, probe, existing.Notes)
	summary.LocalResults = localResults

	verifiable := memimport.VerifiableCount(localResults)
	if verifiable == 0 {
		return summary, renderSummary(out, summary, opts.JSON)
	}

	// Determine final verified/dropped lists.
	if !opts.DryRun && !opts.NoLLM {
		if api == nil {
			return summary, errors.New("LLM verification requires an active host executor (pass --no-llm for local-only verification)")
		}
		prompts := memimport.BuildVerifyPrompts(absProject, localResults)
		progress := io.Discard
		if !opts.JSON && out != nil {
			progress = out
		}
		fmt.Fprintf(progress, "Fact-checking %d candidate(s) against %s with LLM...\n", verifiable, printable(absProject))
		verified, dropped, err := factCheckAll(ctx, api, opts, absProject, prompts, progress)
		if err != nil {
			return summary, fmt.Errorf("%w; nothing was saved, so run it again or pass --verifier or --no-llm", err)
		}
		summary.UsedLLM = true
		summary.Verified = verified
		summary.Dropped = dropped
	} else {
		for _, r := range localResults {
			switch r.Verdict {
			case memimport.VerdictVerified:
				summary.Verified = append(summary.Verified, memimport.VerifiedNote{
					Name:   memimport.SanitizeNoteName(r.Candidate.SuggestedName),
					Text:   r.Candidate.Text,
					Status: string(r.Verdict),
					Reason: r.Reason,
				})
			case memimport.VerdictUnverified, memimport.VerdictStale, memimport.VerdictSensitive:
				summary.Dropped = append(summary.Dropped, memimport.VerifiedNote{
					Name:   memimport.SanitizeNoteName(r.Candidate.SuggestedName),
					Text:   r.Candidate.Text,
					Status: string(r.Verdict),
					Reason: r.Reason,
				})
			}
		}
	}

	// Persist verified notes unless DryRun.
	if !opts.DryRun && api != nil {
		existingNames := make(map[string]bool, len(existing.Notes))
		for k := range existing.Notes {
			existingNames[k] = true
		}
		rev := existing.Revision
		for _, note := range summary.Verified {
			key := uniqueProjectKey(note.Name, existingNames)
			body := note.Text
			expected := rev
			_, err := api.Call(ctx, host.Request{
				Op:       host.EditNote,
				Project:  absProject,
				Name:     key,
				Value:    &body,
				Expected: &expected,
			}, host.Events{})
			if err != nil {
				summary.Skipped = append(summary.Skipped, fmt.Sprintf("%s (%v)", key, err))
				continue
			}
			existingNames[key] = true
			rev++
			summary.Saved = append(summary.Saved, key)
		}
	}

	return summary, renderSummary(out, summary, opts.JSON)
}

// factCheckAll runs a few checks at once. Notes are only saved together, so the
// first failure stops the rest.
func factCheckAll(ctx context.Context, api host.Executor, opts Options, project string, prompts []string, progress io.Writer) (verified, dropped []memimport.VerifiedNote, err error) {
	type reply struct{ verified, dropped []memimport.VerifiedNote }
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var mu sync.Mutex // guards the results and progress
	replies, done := make([]reply, len(prompts)), 0
	slots := make(chan struct{}, maxFactChecks)
	var checks sync.WaitGroup
	for i, prompt := range prompts {
		checks.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() != nil {
				return
			}
			v, d, again, failure := factCheck(ctx, api, opts, project, prompt)
			if failure != nil && again && ctx.Err() == nil {
				// The check changes nothing, so a second run is safe.
				mu.Lock()
				fmt.Fprintf(progress, "%s\nTrying once more...\n", printable(failure.Error()))
				mu.Unlock()
				v, d, _, failure = factCheck(ctx, api, opts, project, prompt)
			}
			mu.Lock()
			defer mu.Unlock()
			if failure != nil {
				if err == nil {
					err = failure
				}
				cancel()
				return
			}
			replies[i] = reply{v, d}
			if done++; len(prompts) > 1 {
				fmt.Fprintf(progress, "Checked %d of %d parts\n", done, len(prompts))
			}
		})
	}
	checks.Wait()
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		return nil, nil, err
	}
	for _, r := range replies {
		verified, dropped = append(verified, r.verified...), append(dropped, r.dropped...)
	}
	return memimport.Distinct(verified), dropped, nil
}

// factCheck asks once. again reports a failure that another try can get past.
func factCheck(ctx context.Context, api host.Executor, opts Options, project, prompt string) (verified, dropped []memimport.VerifiedNote, again bool, err error) {
	res, err := api.Call(ctx, host.Request{
		Op: host.Send,
		Submit: usecase.Submit{
			Project:    project,
			Key:        newRequestID(),
			Provider:   opts.Provider,
			Model:      opts.Model,
			Text:       prompt,
			SkipMemory: true,
		},
	}, host.Events{})
	if err != nil {
		return nil, nil, false, fmt.Errorf("LLM fact-check failed: %w", err)
	}
	if res.Outcome == nil {
		return nil, nil, false, errors.New("LLM fact-check returned no result")
	}
	// A failed or stopped turn is not a Go error.
	turn := res.Outcome.Turn
	if turn.Status != domain.Completed {
		reason := string(turn.Status)
		if turn.Failure != "" {
			reason += ": " + turn.Failure
		}
		return nil, nil, turn.Status == domain.Failed && turn.Reply.Usage.Limit == nil, fmt.Errorf("LLM fact-check did not finish (%s)", reason)
	}
	verified, dropped, err = memimport.ParseLLMVerification(turn.Reply.FinalText())
	if err != nil {
		return nil, nil, true, fmt.Errorf("parse LLM fact-check reply: %w", err)
	}
	return verified, dropped, false, nil
}

func uniqueProjectKey(base string, used map[string]bool) string {
	key := memimport.SanitizeNoteName(base)
	if !used[key] {
		return key
	}
	for i := 2; ; i++ {
		cand := memimport.SanitizeNoteName(fmt.Sprintf("%s-%d", key, i))
		if !used[cand] {
			return cand
		}
	}
}

func newRequestID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return "memimport-" + hex.EncodeToString(b[:8])
}

func renderSummary(w io.Writer, s Summary, asJSON bool) error {
	if w == nil {
		return nil
	}
	if asJSON {
		var doc strings.Builder
		enc := json.NewEncoder(&doc)
		enc.SetIndent("", "  ")
		if err := enc.Encode(s); err != nil {
			return err
		}
		// JSON escapes ESC, but neither C1 nor bidirectional controls.
		_, err := io.WriteString(w, shell.CleanText(doc.String()))
		return err
	}
	mode := "local+llm"
	if s.DryRun {
		mode = "dry-run (local)"
	} else if !s.UsedLLM {
		mode = "local-only"
	}
	fmt.Fprintf(w, "Memory import for %s [%s]\n", printable(s.Project), mode)

	sources := make([]string, 0, len(s.Stats.PerSource))
	for src, count := range s.Stats.PerSource {
		sources = append(sources, fmt.Sprintf("%s=%d", src, count))
	}
	slices.Sort(sources)
	srcText := "none"
	if len(sources) > 0 {
		srcText = strings.Join(sources, ", ")
	}
	fmt.Fprintf(w, "Scanned %d file(s), %d session(s) · candidates: %d (%s)\n",
		s.Stats.FilesRead, s.Stats.SessionsScanned, len(s.LocalResults), srcText)

	var verifiedN, unverifiedN, staleN, dupN, sensN int
	for _, r := range s.LocalResults {
		switch r.Verdict {
		case memimport.VerdictVerified:
			verifiedN++
		case memimport.VerdictUnverified:
			unverifiedN++
		case memimport.VerdictStale:
			staleN++
		case memimport.VerdictDuplicate:
			dupN++
		case memimport.VerdictSensitive:
			sensN++
		}
	}
	fmt.Fprintf(w, "Local check: %d verified, %d unverified, %d stale, %d duplicate, %d sensitive\n",
		verifiedN, unverifiedN, staleN, dupN, sensN)

	if len(s.LocalResults) == 0 {
		fmt.Fprintln(w, "No project memories found in external CLIs.")
		return nil
	}
	if s.DryRun {
		for _, r := range s.LocalResults {
			if r.Verdict == memimport.VerdictDuplicate {
				continue
			}
			fmt.Fprintf(w, "  [%-10s] (%s) %s: %s\n", strings.ToUpper(string(r.Verdict)), r.Candidate.Source, r.Candidate.SuggestedName, singleLine(r.Candidate.Text, 100))
			if r.Verdict == memimport.VerdictStale && r.Reason != "" {
				fmt.Fprintf(w, "               reason: %s\n", printable(r.Reason))
			}
		}
		fmt.Fprintln(w, "Dry run complete (no notes saved). Re-run without --dry-run to fact-check & save.")
		return nil
	}
	for _, note := range s.Verified {
		fmt.Fprintf(w, "  [VERIFIED  ] %s: %s\n", note.Name, singleLine(note.Text, 100))
	}
	for _, note := range s.Dropped {
		label := "DROPPED"
		if note.Status == string(memimport.VerdictUnverified) {
			label = "UNVERIFIED"
		}
		fmt.Fprintf(w, "  [%-10s] %s (%s)\n", label, note.Name, printable(note.Reason))
	}
	for _, skipped := range s.Skipped {
		fmt.Fprintf(w, "  [SKIPPED   ] %s\n", printable(skipped))
	}
	fmt.Fprintf(w, "Saved %d note(s) to project memory", len(s.Saved))
	if len(s.Skipped) > 0 {
		fmt.Fprintf(w, " (%d skipped)", len(s.Skipped))
	}
	fmt.Fprintln(w, ". Use /memory list or /memory undo to review.")
	return nil
}

// printable keeps text from files, models and errors on one line without
// anything that controls the terminal.
func printable(s string) string {
	return strings.Join(strings.Fields(shell.CleanText(s)), " ")
}

func singleLine(s string, max int) string {
	s = printable(s)
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	return string(runes[:max-1]) + "…"
}
