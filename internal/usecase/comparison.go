package usecase

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// A comparison is a preflight and a pinned Git base. Each member goes
// through the same admission, authorization and recovery path as Send.
type Comparison struct {
	Key     string   `json:"key"`
	Base    string   `json:"base"`
	Members []Member `json:"members"`
}

type Member struct {
	Key      string `json:"key"`
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func (v Comparison) memberKey(index int) string {
	return fmt.Sprintf("%s-%d", v.Key, index+1)
}

// Matches checks the complete preflight before any member receives a prompt.
// A provider may choose its configured model only when one was not specified.
func (v Comparison) Matches(key string, choices []string) bool {
	if v.Key != key || v.Base == "" || len(choices) < 2 || len(choices) > 8 || len(v.Members) != len(choices) {
		return false
	}
	for i, m := range v.Members {
		provider, model, explicit := strings.Cut(choices[i], "/")
		provider = policy.CanonicalProvider(provider)
		if m.Key != v.memberKey(i) || m.Provider != provider || m.Model == "" || explicit && m.Model != model {
			return false
		}
	}
	return true
}

type revisionReader interface {
	Commit(context.Context, string, string) (string, error)
}

// Single-turn permission grants must be explicit. An absent comparison
// choice never inherits broad project defaults across multiple providers.
func (v Comparison) Request(original Submit, m Member) Submit {
	original.Key, original.Provider, original.Model = m.Key, m.Provider, m.Model
	original.Worktree, original.Base = true, v.Base
	original.ExpectedPermission = ""
	if original.Permission == "" && !original.Plan {
		original.Permission = policy.Default
	}
	return original
}

var errComparisonOptions = errors.New("comparison requires a new conversation with 2-8 --provider CLI[/model] targets; cannot be combined with resume, fork, delegate, --model, --branch, or --scratch")

func (s *Service) members(c Submit, choices []string) (Comparison, error) {
	if len(choices) < 2 || len(choices) > 8 || c.Thread != "" || c.Parent != "" || c.Scratch || c.Branch != "" || c.Model != "" || c.Provider != "" || c.Delegate {
		return Comparison{}, errComparisonOptions
	}
	c.Worktree = true
	if err := domain.Submission(c).Validate(); err != nil {
		return Comparison{}, err
	}
	cfg, _ := s.settings()
	v := Comparison{Key: c.Key}
	seen := make(map[policy.Target]bool)
	for i, choice := range choices {
		name, model, explicit := strings.Cut(choice, "/")
		if name == "" || name != strings.TrimSpace(name) || explicit && strings.TrimSpace(model) == "" {
			return Comparison{}, errors.New("specify --provider CLI[/model]")
		}
		selected := cfg.Choose(c.Project, name)
		if model == "" {
			model = selected.Model
		}
		if err := domain.ValidateModel(model); err != nil {
			return Comparison{}, err
		}
		conn, err := s.Agents.Resolve(name, model)
		if err != nil {
			return Comparison{}, err
		}
		target := conn.Target
		if selected.Disabled || cfg.Choose(c.Project, target.Provider).Disabled {
			return Comparison{}, s.disabled(target.Provider)
		}
		if seen[target] {
			return Comparison{}, errors.New("duplicate CLI and model specified")
		}
		seen[target] = true
		if s.Installed != nil && !s.Installed(target.Provider) {
			return Comparison{}, fmt.Errorf("%s: %w", target.Provider, agent.ErrNotInstalled)
		}
		if _, err := c.planning(domain.Thread{}, conn.Capabilities, false); err != nil {
			return Comparison{}, err
		}
		if err := c.Permission.Validate(target.Provider); err != nil {
			return Comparison{}, err
		}
		if err := s.mayRun(target, c.Permission); err != nil {
			return Comparison{}, err
		}
		m := Member{Key: v.memberKey(i), Provider: target.Provider, Model: target.Model}
		if m.Model == "" {
			m.Model = "Default"
		}
		if !domain.ValidKey(m.Key) {
			return Comparison{}, errors.New("comparison request ID must be at most 126 characters")
		}
		v.Members = append(v.Members, m)
	}
	return v, nil
}

// A group key binds every member and the requested base. Retrying after a
// partial failure must not compare later members against a different HEAD.
// Git and installation checks never run under a database transaction.
func (s *Service) PrepareComparison(ctx context.Context, c Submit, choices []string) (Comparison, error) {
	reader, ok := s.Workspaces.(revisionReader)
	if !ok || !domain.ValidProject(s.Home) {
		return Comparison{}, errors.New("comparison requires Git worktrees")
	}
	v, err := s.members(c, choices)
	if err != nil {
		return Comparison{}, err
	}
	data, _ := json.Marshal(struct {
		Input   Submit
		Members []Member
	}{c, v.Members})
	want := domain.Receipt{Key: c.Key, Fingerprint: fmt.Sprintf("%x", sha256.Sum256(data))}
	previous := func(r tx.ReadOnlyTx) (bool, error) {
		rec, exists, e := s.Receipts.Receipt(ctx, r, c.Key)
		if e != nil || !exists {
			return false, e
		}
		if rec.ComparisonBase == "" || rec.Fingerprint != want.Fingerprint {
			return false, domain.ErrConflict
		}
		v.Base = rec.ComparisonBase
		return true, nil
	}
	if err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error { _, e := previous(r); return e }); err != nil {
		return Comparison{}, err
	}
	if v.Base == "" {
		ref := c.Base
		if ref == "" {
			ref = "HEAD"
		}
		if v.Base, err = reader.Commit(ctx, c.Project, ref); err != nil {
			return Comparison{}, err
		}
		if v.Base == "" {
			return Comparison{}, errors.New("empty Git base")
		}
	}
	err = s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
		known, e := previous(w)
		if e != nil {
			return e
		}
		for _, m := range v.Members {
			rec, found, e := s.Receipts.Receipt(ctx, w, m.Key)
			if e != nil {
				return e
			}
			if found {
				if !known || rec != v.Request(c, m).receipt() {
					return domain.ErrConflict
				}
				continue
			}
			if _, ok, e := s.Queues.Queued(ctx, w, m.Key); e != nil {
				return e
			} else if ok {
				return domain.ErrConflict
			}
			if _, ok, e := s.Threads.Thread(ctx, w, m.Key); e != nil {
				return e
			} else if ok {
				return domain.ErrConflict
			}
		}
		if known {
			return nil
		}
		want.ComparisonBase = v.Base
		return s.Receipts.InsertReceipt(ctx, w, want)
	})
	if err != nil {
		return Comparison{}, err
	}
	return v, nil
}
