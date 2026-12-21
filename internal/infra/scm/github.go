// Package scm connects hive to source-control hosts (GitHub via gh CLI or REST API)
// for PR reading, monitoring (SCM-11), linking (SCM-09), and agent PR tools (SCM-10).
package scm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

// CreateRequest describes a new pull request to open (SCM-04, SCM-10).
type CreateRequest struct {
	Title string
	Body  string
	Base  string
	Head  string
	Draft bool
}

// UpdateRequest updates fields on an existing pull request (SCM-10).
type UpdateRequest struct {
	Title *string
	Body  *string
	Base  *string
}

// MergeRequest merges a pull request after verifying its HEAD has not moved (SCM-10).
type MergeRequest struct {
	ExpectedHeadSHA string
	Method          string // merge | squash | rebase (default squash)
	DeleteBranch    bool
}

// Client abstracts PR host operations for both CLI commands and daemon polling.
type Client interface {
	FetchSnapshot(ctx context.Context, projectDir string, ref prwatch.PRRef) (prwatch.Snapshot, error)
	CurrentUser(ctx context.Context, projectDir string) string
	DetectBranchPR(ctx context.Context, projectDir string) (prwatch.PRRef, error)
	CreatePR(ctx context.Context, projectDir string, req CreateRequest) (prwatch.PRRef, error)
	UpdatePR(ctx context.Context, projectDir string, ref prwatch.PRRef, req UpdateRequest) error
	CommentPR(ctx context.Context, projectDir string, ref prwatch.PRRef, body string) error
	MergePR(ctx context.Context, projectDir string, ref prwatch.PRRef, req MergeRequest) error
}

// Runner executes an external CLI command and returns stdout.
type Runner func(ctx context.Context, dir string, name string, args ...string) ([]byte, error)

// GitHub implements Client using the installed `gh` CLI when available, with a
// GitHub REST API fallback via net/http for read operations when a token is set.
type GitHub struct {
	Run        Runner
	HTTPClient *http.Client
	APIBaseURL string // default https://api.github.com
	Token      string // optional; falls back to GH_TOKEN / GITHUB_TOKEN
	Now        func() time.Time
}

func (g GitHub) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now().UTC()
}

func (g GitHub) run(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
	if g.Run != nil {
		return g.Run(ctx, dir, name, args...)
	}
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = err.Error()
		}
		return nil, fmt.Errorf("%s %s: %s", name, strings.Join(args, " "), msg)
	}
	return stdout.Bytes(), nil
}

func (g GitHub) token() string {
	if strings.TrimSpace(g.Token) != "" {
		return strings.TrimSpace(g.Token)
	}
	if t := strings.TrimSpace(os.Getenv("GH_TOKEN")); t != "" {
		return t
	}
	return strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
}

func prTargetArg(ref prwatch.PRRef) string {
	if ref.URL != "" {
		return ref.URL
	}
	return strconv.Itoa(ref.Number)
}

func repoFlag(ref prwatch.PRRef) string {
	if ref.Owner != "" && ref.Repo != "" {
		if ref.Host != "" && ref.Host != "github.com" {
			return ref.Host + "/" + ref.Owner + "/" + ref.Repo
		}
		return ref.Owner + "/" + ref.Repo
	}
	return ""
}

// FetchSnapshot reads the pull request state, checks, comments, reviews, and merge queue.
func (g GitHub) FetchSnapshot(ctx context.Context, projectDir string, ref prwatch.PRRef) (prwatch.Snapshot, error) {
	fields := "url,state,title,isDraft,headRefOid,baseRefName,headRefName,mergeable,mergeStateStatus,statusCheckRollup,comments,reviews,reviewDecision"
	args := []string{"pr", "view", prTargetArg(ref), "--json", fields}
	if repo := repoFlag(ref); repo != "" && ref.URL == "" {
		args = append(args, "--repo", repo)
	}
	out, err := g.run(ctx, projectDir, "gh", args...)
	if err == nil {
		snap, err := parseGHView(out, ref, g.now())
		if err != nil || snap.State != prwatch.StateOpen {
			return snap, err
		}
		if snap.Ref.Key() != ref.Key() {
			return prwatch.Snapshot{}, errors.New("pull request identity changed")
		}
		if err := g.reviewThreads(ctx, projectDir, &snap); err != nil {
			if errors.Is(err, prwatch.ErrHeadMoved) {
				return prwatch.Snapshot{}, err
			}
			// Basic status still works with limited API permissions. Repair
			// requires a complete view and will wait for the next poll.
			snap.Incomplete = true
		}
		return snap, nil
	}
	// If gh failed and we have a token or custom API base, try GitHub REST API.
	if g.token() != "" || g.APIBaseURL != "" {
		snap, apiErr := g.fetchREST(ctx, ref)
		if apiErr == nil {
			return snap, nil
		}
		return prwatch.Snapshot{}, fmt.Errorf("gh failed (%v) and REST fallback failed (%w)", err, apiErr)
	}
	return prwatch.Snapshot{}, err
}

func (g GitHub) CurrentUser(ctx context.Context, projectDir string) string {
	out, err := g.run(ctx, projectDir, "gh", "api", "user", "--jq", ".login")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

func (g GitHub) DetectBranchPR(ctx context.Context, projectDir string) (prwatch.PRRef, error) {
	out, err := g.run(ctx, projectDir, "gh", "pr", "view", "--json", "url")
	if err != nil {
		return prwatch.PRRef{}, err
	}
	var res struct {
		URL string `json:"url"`
	}
	if err := json.Unmarshal(out, &res); err != nil {
		return prwatch.PRRef{}, err
	}
	return prwatch.ParsePRURL(res.URL)
}

func (g GitHub) CreatePR(ctx context.Context, projectDir string, req CreateRequest) (prwatch.PRRef, error) {
	if strings.TrimSpace(req.Title) == "" {
		return prwatch.PRRef{}, errors.New("pull request title is required")
	}
	args := []string{"pr", "create", "--title", req.Title, "--body", req.Body}
	if strings.TrimSpace(req.Base) != "" {
		args = append(args, "--base", strings.TrimSpace(req.Base))
	}
	if strings.TrimSpace(req.Head) != "" {
		args = append(args, "--head", strings.TrimSpace(req.Head))
	}
	if req.Draft {
		args = append(args, "--draft")
	}
	out, err := g.run(ctx, projectDir, "gh", args...)
	if err != nil {
		return prwatch.PRRef{}, err
	}
	for line := range strings.Lines(string(out)) {
		if ref, parseErr := prwatch.ParsePRURL(strings.TrimSpace(line)); parseErr == nil {
			return ref, nil
		}
	}
	return prwatch.PRRef{}, fmt.Errorf("could not parse PR URL from gh output: %s", strings.TrimSpace(string(out)))
}

func (g GitHub) UpdatePR(ctx context.Context, projectDir string, ref prwatch.PRRef, req UpdateRequest) error {
	args := []string{"pr", "edit", prTargetArg(ref)}
	if repo := repoFlag(ref); repo != "" && ref.URL == "" {
		args = append(args, "--repo", repo)
	}
	changed := false
	if req.Title != nil {
		args = append(args, "--title", *req.Title)
		changed = true
	}
	if req.Body != nil {
		args = append(args, "--body", *req.Body)
		changed = true
	}
	if req.Base != nil {
		args = append(args, "--base", *req.Base)
		changed = true
	}
	if !changed {
		return errors.New("no pull request fields specified to update")
	}
	_, err := g.run(ctx, projectDir, "gh", args...)
	return err
}

func (g GitHub) CommentPR(ctx context.Context, projectDir string, ref prwatch.PRRef, body string) error {
	if strings.TrimSpace(body) == "" {
		return errors.New("comment body is required")
	}
	args := []string{"pr", "comment", prTargetArg(ref), "--body", body}
	if repo := repoFlag(ref); repo != "" && ref.URL == "" {
		args = append(args, "--repo", repo)
	}
	_, err := g.run(ctx, projectDir, "gh", args...)
	return err
}

// MergePR enforces SCM-10: refuses to merge if the pull request HEAD commit
// moved since the last read.
func (g GitHub) MergePR(ctx context.Context, projectDir string, ref prwatch.PRRef, req MergeRequest) error {
	if strings.TrimSpace(req.ExpectedHeadSHA) == "" {
		return prwatch.ErrHeadMoved
	}
	snap, err := g.FetchSnapshot(ctx, projectDir, ref)
	if err != nil {
		return err
	}
	if err := prwatch.CheckMergeHead(req.ExpectedHeadSHA, snap.HeadSHA); err != nil {
		return err
	}
	args := []string{"pr", "merge", prTargetArg(ref)}
	if repo := repoFlag(ref); repo != "" && ref.URL == "" {
		args = append(args, "--repo", repo)
	}
	switch strings.ToLower(strings.TrimSpace(req.Method)) {
	case "merge":
		args = append(args, "--merge")
	case "rebase":
		args = append(args, "--rebase")
	default:
		args = append(args, "--squash")
	}
	if req.DeleteBranch {
		args = append(args, "--delete-branch")
	}
	args = append(args, "--match-head-commit", snap.HeadSHA)
	_, err = g.run(ctx, projectDir, "gh", args...)
	return err
}

type ghPRView struct {
	URL               string `json:"url"`
	State             string `json:"state"`
	Title             string `json:"title"`
	IsDraft           bool   `json:"isDraft"`
	HeadRefOid        string `json:"headRefOid"`
	BaseRefName       string `json:"baseRefName"`
	HeadRefName       string `json:"headRefName"`
	Mergeable         string `json:"mergeable"`
	MergeStateStatus  string `json:"mergeStateStatus"`
	ReviewDecision    string `json:"reviewDecision"`
	StatusCheckRollup []struct {
		TypeName   string `json:"__typename"`
		Name       string `json:"name"`
		Context    string `json:"context"`
		Status     string `json:"status"`
		State      string `json:"state"`
		Conclusion string `json:"conclusion"`
		DetailsURL string `json:"detailsUrl"`
		TargetURL  string `json:"targetUrl"`
	} `json:"statusCheckRollup"`
	Comments []struct {
		ID     string `json:"id"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Body      string    `json:"body"`
		CreatedAt time.Time `json:"createdAt"`
	} `json:"comments"`
	Reviews []struct {
		ID     string `json:"id"`
		Author struct {
			Login string `json:"login"`
		} `json:"author"`
		Body        string    `json:"body"`
		State       string    `json:"state"`
		SubmittedAt time.Time `json:"submittedAt"`
	} `json:"reviews"`
	MergeQueueEntry *struct {
		State string `json:"state"`
	} `json:"mergeQueueEntry"`
}

func parseGHView(raw []byte, ref prwatch.PRRef, now time.Time) (prwatch.Snapshot, error) {
	var v ghPRView
	if err := json.Unmarshal(raw, &v); err != nil {
		return prwatch.Snapshot{}, fmt.Errorf("decode gh pr view: %w", err)
	}
	if v.URL != "" {
		if parsed, err := prwatch.ParsePRURL(v.URL); err == nil {
			ref = parsed
		}
	}
	snap := prwatch.Snapshot{
		Ref:            ref,
		State:          normalizePRState(v.State),
		HeadSHA:        v.HeadRefOid,
		BaseBranch:     v.BaseRefName,
		HeadBranch:     v.HeadRefName,
		ReviewDecision: v.ReviewDecision,
		Title:          v.Title,
		Draft:          v.IsDraft,
		Mergeable:      strings.EqualFold(v.Mergeable, "MERGEABLE"),
		HasConflicts:   strings.EqualFold(v.Mergeable, "CONFLICTING") || strings.EqualFold(v.MergeStateStatus, "DIRTY"),
		MergeQueue:     prwatch.MergeQueueNone,
		FetchedAt:      now,
	}
	if v.MergeQueueEntry != nil {
		switch strings.ToUpper(v.MergeQueueEntry.State) {
		case "QUEUED", "AWAITING_CHECKS", "LOCKED", "MERGEABLE":
			snap.MergeQueue = prwatch.MergeQueueQueued
		case "MERGED":
			snap.MergeQueue = prwatch.MergeQueueMerged
		case "UNMERGEABLE":
			snap.MergeQueue = prwatch.MergeQueueEjected
		}
	}
	for _, c := range v.StatusCheckRollup {
		name := c.Name
		if name == "" {
			name = c.Context
		}
		url := c.DetailsURL
		if url == "" {
			url = c.TargetURL
		}
		snap.Checks = append(snap.Checks, prwatch.Check{
			Name:     name,
			State:    normalizeCheckState(c.Status, c.State, c.Conclusion),
			Required: true,
			URL:      url,
		})
	}
	for _, cm := range v.Comments {
		snap.Comments = append(snap.Comments, prwatch.Comment{
			ID:        cm.ID,
			Author:    cm.Author.Login,
			Body:      cm.Body,
			CreatedAt: cm.CreatedAt,
		})
	}
	for _, rv := range v.Reviews {
		if rv.ID == "" {
			continue
		}
		snap.Comments = append(snap.Comments, prwatch.Comment{
			ID:          "review:" + rv.ID,
			Author:      rv.Author.Login,
			Body:        rv.Body,
			CreatedAt:   rv.SubmittedAt,
			IsReview:    true,
			ReviewState: rv.State,
		})
	}
	return snap, nil
}

func normalizePRState(raw string) prwatch.PRState {
	switch strings.ToUpper(strings.TrimSpace(raw)) {
	case "MERGED":
		return prwatch.StateMerged
	case "CLOSED":
		return prwatch.StateClosed
	default:
		return prwatch.StateOpen
	}
}

func normalizeCheckState(status, state, conclusion string) prwatch.CheckState {
	val := strings.ToUpper(strings.TrimSpace(conclusion))
	if val == "" {
		val = strings.ToUpper(strings.TrimSpace(state))
	}
	if val == "" {
		val = strings.ToUpper(strings.TrimSpace(status))
	}
	switch val {
	case "SUCCESS", "NEUTRAL", "SKIPPED":
		return prwatch.CheckSuccess
	case "FAILURE", "TIMED_OUT", "ACTION_REQUIRED", "STARTUP_FAILURE":
		return prwatch.CheckFailure
	case "ERROR":
		return prwatch.CheckError
	case "CANCELLED", "STALE":
		return prwatch.CheckCancelled
	default:
		return prwatch.CheckPending
	}
}

func (g GitHub) fetchREST(ctx context.Context, ref prwatch.PRRef) (prwatch.Snapshot, error) {
	base := strings.TrimRight(g.APIBaseURL, "/")
	if base == "" {
		base = "https://api.github.com"
	}
	endpoint := fmt.Sprintf("%s/repos/%s/%s/pulls/%d", base, ref.Owner, ref.Repo, ref.Number)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return prwatch.Snapshot{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if tok := g.token(); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	client := g.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: 15 * time.Second}
	}
	resp, err := client.Do(req)
	if err != nil {
		return prwatch.Snapshot{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return prwatch.Snapshot{}, fmt.Errorf("github api HTTP %d", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return prwatch.Snapshot{}, err
	}
	var pr struct {
		HTMLURL        string `json:"html_url"`
		State          string `json:"state"`
		Merged         bool   `json:"merged"`
		Title          string `json:"title"`
		Draft          bool   `json:"draft"`
		Mergeable      *bool  `json:"mergeable"`
		MergeableState string `json:"mergeable_state"`
		Head           struct {
			SHA string `json:"sha"`
			Ref string `json:"ref"`
		} `json:"head"`
		Base struct {
			Ref string `json:"ref"`
		} `json:"base"`
	}
	if err := json.Unmarshal(raw, &pr); err != nil {
		return prwatch.Snapshot{}, err
	}
	state := normalizePRState(pr.State)
	if pr.Merged {
		state = prwatch.StateMerged
	}
	if pr.HTMLURL != "" {
		if parsed, err := prwatch.ParsePRURL(pr.HTMLURL); err == nil {
			ref = parsed
		}
	}
	mergeable := pr.Mergeable != nil && *pr.Mergeable
	conflicts := (pr.Mergeable != nil && !*pr.Mergeable) || strings.EqualFold(pr.MergeableState, "dirty")
	return prwatch.Snapshot{
		Ref:          ref,
		State:        state,
		Incomplete:   state == prwatch.StateOpen,
		HeadSHA:      pr.Head.SHA,
		BaseBranch:   pr.Base.Ref,
		HeadBranch:   pr.Head.Ref,
		Title:        pr.Title,
		Draft:        pr.Draft,
		Mergeable:    mergeable,
		HasConflicts: conflicts,
		MergeQueue:   prwatch.MergeQueueNone,
		FetchedAt:    g.now(),
	}, nil
}
