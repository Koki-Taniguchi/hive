package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func singleTarget(value, model string) (string, string, error) {
	name, chosen, hasModel := strings.Cut(value, "/")
	if name == "" || hasModel && (model != "" || strings.TrimSpace(chosen) == "") {
		return "", "", errLaunch
	}
	if hasModel {
		model = chosen
	}
	return name, model, nil
}

type comparisonResult struct {
	Key     string             `json:"key"`
	Base    string             `json:"base"`
	Members []comparisonMember `json:"members"`
}

type comparisonMember struct {
	usecase.Member
	Accepted *domain.Effect   `json:"accepted,omitempty"`
	Outcome  *usecase.Outcome `json:"outcome,omitempty"`
	Failure  string           `json:"error,omitempty"`
}

// Match the result before displaying it under the requested CLI and model.
// A detached retry may already have completed, so it can return either form.
func memberResult(m usecase.Member, detach bool, r host.Response, err error) comparisonMember {
	entry := comparisonMember{Member: m}
	q := host.Request{Op: host.Send, Detach: detach, Submit: usecase.Submit{Key: m.Key}}
	switch {
	case err != nil:
		entry.Failure = err.Error()
		if entry.Failure == "" {
			entry.Failure = "execution failed"
		}
	case responseMatches(q, r):
		entry.Accepted, entry.Outcome = r.Accepted, r.Outcome
	default:
		entry.Failure = "could not verify execution result"
	}
	return entry
}

func (v comparisonResult) exitCode() int {
	code := 0
	for _, m := range v.Members {
		if m.Failure != "" || m.Outcome != nil && m.Outcome.Turn.Status == domain.Failed {
			return 1
		}
		if m.Outcome != nil && m.Outcome.Turn.Status == domain.Interrupted {
			code = 130
		}
	}
	return code
}

// One send per worktree allows independent cancellation and failure.
// Calls can finish in any order. Only the caller writes the answer stream.
func (c Client) compare(ctx context.Context, q host.Request, machine bool) (int, error) {
	detach := q.Detach
	q.Detach = false
	v, err := c.API.Call(ctx, q, host.Events{})
	if err != nil {
		return 1, err
	}
	batch := v.Comparison
	if batch == nil || !batch.Matches(q.Submit.Key, q.Choices) {
		return 1, errors.New("could not verify comparison plan")
	}
	result := comparisonResult{Key: batch.Key, Base: batch.Base, Members: make([]comparisonMember, len(batch.Members))}
	if !machine {
		fmt.Fprintf(c.Err, "Compare %s  base %s  (%d targets)\n", field(batch.Key), field(batch.Base), len(batch.Members))
	}
	var workers sync.WaitGroup
	var log sync.Mutex
	for i, m := range batch.Members {
		workers.Go(func() {
			var h host.Events
			if !machine {
				h.Started = func(id, key string) {
					log.Lock()
					defer log.Unlock()
					fmt.Fprintf(c.Err, "[%s] started  %s/%s\n", field(id), field(m.Provider), field(m.Model))
				}
				if !detach && c.activityMode() != "final" && c.activityMode() != "none" {
					h.Details = c.Verbose
					h.Activity = func(e activity.Event) {
						log.Lock()
						defer log.Unlock()
						var b strings.Builder
						c.progress(&b, e)
						if b.Len() != 0 {
							fmt.Fprintf(c.Err, "[%s] %s", field(m.Key), b.String())
						}
					}
				}
			}
			r, e := c.API.Call(ctx, host.Request{Op: host.Send, Submit: batch.Request(q.Submit, m), Detach: detach}, h)
			result.Members[i] = memberResult(m, detach, r, e)
		})
	}
	workers.Wait()
	if machine {
		return result.exitCode(), json.NewEncoder(c.Out).Encode(result)
	}
	for _, m := range result.Members {
		if m.Failure != "" {
			fmt.Fprintf(c.Err, "[%s] %s\n", field(m.Key), Safe(m.Failure))
			continue
		}
		if m.Outcome != nil {
			fmt.Fprintf(c.Out, "[%s] %s/%s\n", field(m.Key), field(m.Provider), field(m.Model))
		}
		c.render(host.Send, host.Response{Accepted: m.Accepted, Outcome: m.Outcome}, "")
	}
	return result.exitCode(), nil
}
