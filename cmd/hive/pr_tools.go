package main

import (
	"context"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/automation"
	"github.com/Koki-Taniguchi/hive/internal/infra/scm"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

// prToolAdapter bridges MCP agent PR tools (SCM-10) to the SCM client and
// durable PR watch/link store (SCM-09), recording last-read HEAD SHAs and
// auto-linking created PRs to the calling thread.
type prToolAdapter struct {
	home   string
	client scm.Client
}

func (a prToolAdapter) store() automation.PRWatchStore {
	return automation.NewPRWatchStore(a.home)
}

func (a prToolAdapter) scm() scm.Client {
	if a.client != nil {
		return a.client
	}
	return scm.GitHub{}
}

func (a prToolAdapter) ReadPR(ctx context.Context, project, threadID, rawURL string) (any, error) {
	ref, err := resolvePRRef(ctx, a.scm(), project, rawURL)
	if err != nil {
		return nil, err
	}
	snap, err := a.scm().FetchSnapshot(ctx, project, ref)
	if err != nil {
		return nil, err
	}
	st := a.store()
	if threadID != "" {
		_, _ = st.Link(ctx, threadID, project, snap.Ref, time.Now().UTC())
	}
	if snap.HeadSHA != "" {
		_ = st.RecordReadSHA(ctx, snap.Ref, snap.HeadSHA)
	}
	return snap, nil
}

func (a prToolAdapter) CreatePR(ctx context.Context, project, threadID string, in agent.ToolInput) (any, error) {
	ref, err := a.scm().CreatePR(ctx, project, scm.CreateRequest{
		Title: in.Title,
		Body:  in.Body,
		Base:  in.Base,
		Head:  in.Head,
		Draft: in.Draft,
	})
	if err != nil {
		return nil, err
	}
	if threadID != "" {
		_, _ = a.store().Link(ctx, threadID, project, ref, time.Now().UTC())
	}
	return map[string]any{
		"url":    ref.URL,
		"number": ref.Number,
		"key":    ref.Key(),
	}, nil
}

func (a prToolAdapter) UpdatePR(ctx context.Context, project, _ string, in agent.ToolInput) (any, error) {
	ref, err := prwatch.ParsePRURL(in.PRURL)
	if err != nil {
		return nil, err
	}
	var req scm.UpdateRequest
	if strings.TrimSpace(in.Title) != "" {
		t := in.Title
		req.Title = &t
	}
	if strings.TrimSpace(in.Body) != "" {
		b := in.Body
		req.Body = &b
	}
	if strings.TrimSpace(in.Base) != "" {
		base := in.Base
		req.Base = &base
	}
	if err := a.scm().UpdatePR(ctx, project, ref, req); err != nil {
		return nil, err
	}
	return map[string]any{"updated": true, "url": ref.URL}, nil
}

func (a prToolAdapter) CommentPR(ctx context.Context, project, _ string, in agent.ToolInput) (any, error) {
	ref, err := prwatch.ParsePRURL(in.PRURL)
	if err != nil {
		return nil, err
	}
	if err := a.scm().CommentPR(ctx, project, ref, in.Body); err != nil {
		return nil, err
	}
	return map[string]any{"commented": true, "url": ref.URL}, nil
}

func (a prToolAdapter) MergePR(ctx context.Context, project, _ string, in agent.ToolInput) (any, error) {
	ref, err := prwatch.ParsePRURL(in.PRURL)
	if err != nil {
		return nil, err
	}
	if err := a.scm().MergePR(ctx, project, ref, scm.MergeRequest{
		ExpectedHeadSHA: in.ExpectedHeadSHA,
		Method:          in.Method,
		DeleteBranch:    in.DeleteBranch,
	}); err != nil {
		return nil, err
	}
	return map[string]any{"merged": true, "url": ref.URL}, nil
}
