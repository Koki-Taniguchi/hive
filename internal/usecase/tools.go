package usecase

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/catalog"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/memory"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

var ErrToolDenied = errors.New("tool unavailable for this execution or scope")

// refuse is an ErrToolDenied with a reason that the agent gets to see.
func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %w", ErrToolDenied, agent.Refusal(fmt.Sprintf(format, args...)))
}

func grantHash(g agent.Grant) string {
	h := sha256.Sum256([]byte(g.Run + "\x00" + g.Secret))
	return hex.EncodeToString(h[:])
}

// A matching digest alone does not authorize a completed or unrelated turn.
func matchesGrant(g agent.Grant, t domain.Turn) bool {
	if t.Key != g.Run || g.Secret == "" || t.Status != domain.Running || !t.At.Tools.Enabled {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(t.GrantHash), []byte(grantHash(g))) == 1
}

func (s *Service) authorizeTool(ctx context.Context, r tx.ReadOnlyTx, g agent.Grant) (domain.Turn, error) {
	t, ok, err := s.Conversation.Turn(ctx, r, g.Run)
	if err != nil {
		return domain.Turn{}, err
	}
	if !ok || !matchesGrant(g, t) {
		return domain.Turn{}, ErrToolDenied
	}
	e, live, err := s.Outbox.FindEffect(ctx, r, t.At.Thread)
	if err != nil {
		return domain.Turn{}, err
	}
	if !live || e != (domain.Effect{Thread: t.At.Thread, Key: g.Run}) {
		return domain.Turn{}, ErrToolDenied
	}
	if t.At.Tools.AutoSince != 0 {
		m, err := s.Memories.Memory(ctx, r, t.At.Project)
		if err != nil {
			return domain.Turn{}, err
		}
		if m.AutoSince != t.At.Tools.AutoSince {
			return domain.Turn{}, ErrToolDenied
		}
	}
	return t, nil
}

// ToolAccess is discovery only. CallTool checks again inside each operation.
func (s *Service) ToolAccess(ctx context.Context, g agent.Grant) (policy.Tools, error) {
	turn, err := s.toolTurn(ctx, g)
	if err != nil {
		return policy.Tools{}, err
	}
	return turn.At.Tools, nil
}

func (s *Service) toolTurn(ctx context.Context, g agent.Grant) (domain.Turn, error) {
	var turn domain.Turn
	err := s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		var err error
		turn, err = s.authorizeTool(ctx, r, g)
		return err
	})
	if err != nil {
		return domain.Turn{}, err
	}
	// A persisted running turn alone cannot keep a capability alive after a crash.
	release, acquired, err := s.Locks.TryThreadLock(ctx, turn.At.Thread)
	if err != nil {
		return domain.Turn{}, err
	}
	if acquired {
		release()
		return domain.Turn{}, ErrToolDenied
	}
	return turn, nil
}

// The code host is called outside any transaction. The checkout and the
// caller come from the authorized turn, never from the tool arguments.
func (s *Service) callPR(ctx context.Context, at policy.Anchor, tool string, a agent.ToolInput) (any, error) {
	if s.PRTools == nil || !at.Tools.PR || tool != "pr_read" && !at.Tools.Write {
		return nil, ErrToolDenied
	}
	project := at.Project
	if at.Directory != "" {
		project = at.Directory
	}
	switch tool {
	case "pr_read":
		return s.PRTools.ReadPR(ctx, project, at.Thread, a.PRURL)
	case "pr_create":
		return s.PRTools.CreatePR(ctx, project, at.Thread, a)
	case "pr_update":
		return s.PRTools.UpdatePR(ctx, project, at.Thread, a)
	case "pr_comment":
		return s.PRTools.CommentPR(ctx, project, at.Thread, a)
	default:
		return s.PRTools.MergePR(ctx, project, at.Thread, a)
	}
}

func (s *Service) checkDelegation(a agent.ToolInput, targets string) error {
	if s.Relay == nil {
		return ErrToolDenied
	}
	if _, ok := agent.NormalizeOwnedPaths(a.Paths); !ok {
		return refuse("paths must be relative and inside the project, at most %d", agent.MaxOwnedPaths)
	}
	if !a.CanDelegate(targets) {
		return ErrToolDenied
	}
	return nil
}

func (s *Service) CallTool(ctx context.Context, g agent.Grant, tool string, a agent.ToolInput) (any, error) {
	turn, err := s.toolTurn(ctx, g)
	if err != nil {
		return nil, err
	}
	access := turn.At.Tools
	switch tool {
	case "report_quota":
		if !access.AutoDelegate || access.Targets == "" || !a.ValidQuotaReport() || s.Quotas == nil {
			return nil, ErrToolDenied
		}
		return s.reportQuota(ctx, g, a)
	case "pr_read", "pr_create", "pr_update", "pr_comment", "pr_merge":
		return s.callPR(ctx, turn.At, tool, a)
	case "service_tools", "service_call":
		if s.Relay == nil || !a.ValidService(access.Services) || tool == "service_call" && !a.ValidServiceCall(access.Services) {
			return nil, ErrToolDenied
		}
		a.Op = tool
		child, err := s.Relay(ctx, a)
		if err != nil {
			return nil, err
		}
		return agent.PlainText(strings.TrimSpace(child.Text + "\n" + child.Notice)), nil
	case "delegate_task":
		if err := s.checkDelegation(a, access.Targets); err != nil {
			return nil, err
		}
		a.Op = ""
		return s.Relay(ctx, a)
	case "spawn_agent":
		if err := s.checkDelegation(a, access.Targets); err != nil {
			return nil, err
		}
		a.Op = "spawn"
		return s.Relay(ctx, a)
	case "wait_agents":
		if s.Relay == nil || access.Targets == "" || !a.CanWait() {
			return nil, ErrToolDenied
		}
		a.Op = "wait"
		return s.Relay(ctx, a)
	case "merge_agent":
		if s.Relay == nil || access.Targets == "" || !a.CanMerge() {
			return nil, ErrToolDenied
		}
		a.Op = "merge"
		return s.Relay(ctx, a)
	case "update_steps":
		steps, ok := activity.ValidateSteps(a.Steps)
		if !ok {
			return nil, ErrToolDenied
		}
		var alignment map[string]any
		if turn.Shadow {
			if alignment, err = s.alignSteps(ctx, g, steps); err != nil {
				return nil, err
			}
		}
		done, total, active := activity.StepSummary(steps)
		result := map[string]any{"ok": true, "done": done, "total": total, "active": active}
		if s.Relay != nil && hasStepRelay(turn) {
			notice, err := s.Relay(ctx, agent.ToolInput{Op: "steps", Steps: steps})
			if err == nil && turn.Shadow && notice.Text != "" {
				result["plan_warning"] = notice.Text
			}
		}
		maps.Copy(result, alignment)
		return result, nil
	}
	if tool == "memory_write" {
		if memory.SecretNote(a.Name, a.Text) {
			return nil, fmt.Errorf("%w: %w", ErrToolDenied, domain.ErrSensitiveNote)
		}
		if len(a.Replaces) > 0 {
			if !a.ValidReplaces() {
				return nil, ErrToolDenied
			}
			if slices.ContainsFunc(a.Replaces, memory.Secret) {
				return nil, fmt.Errorf("%w: %w", ErrToolDenied, domain.ErrSensitiveNote)
			}
		}
		var saved domain.Memory
		err := s.Tx.RunWritable(ctx, func(w tx.WritableTx) error {
			t, err := s.authorizeTool(ctx, w, g)
			if err != nil {
				return err
			}
			if !t.At.Tools.Write || !t.At.Tools.Project || a.Revision == nil || a.Scope != "" && a.Scope != "project" {
				return ErrToolDenied
			}
			by := domain.Author{Provider: t.At.Target.Provider, Thread: t.At.Thread, Run: g.Run}
			saved, err = s.recordMemoryWrite(ctx, w, t.At.Project, a.Name, a.Text, a.Replaces, a.Revision, by)
			return err
		})
		if err != nil {
			return nil, err
		}
		return memoryWriteReceipt(saved), nil
	}
	var result any
	err = s.Tx.RunReadOnly(ctx, func(r tx.ReadOnlyTx) error {
		t, err := s.authorizeTool(ctx, r, g)
		if err != nil {
			return err
		}
		switch tool {
		case "memory_read", "memory_search":
			scope := t.At.Project
			switch a.Scope {
			case "", "project":
				if !t.At.Tools.Project {
					return ErrToolDenied
				}
			case "global":
				if !t.At.Tools.Global {
					return ErrToolDenied
				}
				scope = domain.GlobalMemory
			default:
				return ErrToolDenied
			}
			m, err := s.Memories.Memory(ctx, r, scope)
			if err != nil {
				return err
			}
			selected, err := m.Select(a.Name, a.Query)
			if err != nil {
				return err
			}
			if tool == "memory_search" && (a.Query == "" || selected.UsedBytes() > maxSearchBytes) {
				result = memoryIndexView(m, selected)
				return nil
			}
			result = memoryNotesView(m, selected)
			return nil
		case "thread_list":
			if !t.At.Tools.Threads {
				return ErrToolDenied
			}
			all, err := s.Threads.Threads(ctx, r)
			if err != nil {
				return err
			}
			rows := make([]map[string]any, 0)
			for _, thread := range all {
				if thread.Project == t.At.Project && thread.Layout.Section != catalog.Archived {
					row := map[string]any{"id": thread.ID, "running": thread.Active != ""}
					// The title may be generated from a cleared opening prompt.
					if thread.Epoch == 1 {
						row["title"] = thread.Title
					}
					rows = append(rows, row)
				}
			}
			result = rows
		case "thread_read":
			id := a.Thread
			if id == "" {
				id = t.At.Thread
			}
			if id != t.At.Thread && !t.At.Tools.Threads {
				return ErrToolDenied
			}
			thread, ok, err := s.Threads.Thread(ctx, r, id)
			if err != nil {
				return err
			}
			if !ok || thread.Project != t.At.Project || thread.Layout.Section == catalog.Archived || !a.ValidRead() {
				return ErrToolDenied
			}
			items, err := s.contextTurns(ctx, r, thread)
			if err != nil {
				return err
			}
			if a.Request != "" {
				result, err = readMessage(thread, items, a)
				return err
			}
			result = readPage(thread, items, a.Offset)
		default:
			return ErrToolDenied
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Return a bounded page of user-visible text, never session IDs, raw tool
// state, credentials, private errors, or text from an earlier clear.
func readPage(thread domain.Thread, items []domain.Turn, offset int) map[string]any {
	page := make([]map[string]any, 0)
	start := min(offset, len(items))
	for _, v := range items[start:min(start+8, len(items))] {
		row := map[string]any{"request": v.Key, "status": v.Status}
		if summary := v.Reply.Activity.Summary(); summary != nil {
			row["activity"] = summary
		}
		for role, text := range map[string]string{"user": v.UserText(), "assistant": v.Reply.Text} {
			chunk := textPrefix(text, messageBytes)
			row[role] = chunk
			row[role+"_bytes"] = len(text)
			if len(chunk) < len(text) {
				row[role] = chunk + "…"
				row[role+"_next_byte_offset"] = len(chunk)
			}
		}
		page = append(page, row)
	}
	return map[string]any{"thread": thread.ID, "turns": page, "offset": offset, "total": len(items)}
}

// Resolve a request inside the visible lineage. A global request lookup
// could expose a turn from a different thread, a rewind or a previous epoch.
func readMessage(thread domain.Thread, items []domain.Turn, a agent.ToolInput) (map[string]any, error) {
	for _, v := range items {
		if v.Key != a.Request {
			continue
		}
		text := v.UserText()
		if a.Role == "assistant" {
			text = v.Reply.Text
		}
		pos := a.ByteOffset
		if pos > len(text) || pos < len(text) && !utf8.RuneStart(text[pos]) {
			return nil, ErrToolDenied
		}
		chunk := textPrefix(text[pos:], messageBytes)
		out := map[string]any{"thread": thread.ID, "request": v.Key, "role": a.Role, "status": v.Status, "byte_offset": pos, "total_bytes": len(text), "text": chunk}
		if next := pos + len(chunk); next < len(text) {
			out["next_byte_offset"] = next
		}
		return out, nil
	}
	return nil, ErrToolDenied
}

const messageBytes = 8192

// The offset supplied to the next page must still address the original
// UTF-8 string. Both readers and child replies count bytes, not runes.
func textPrefix(text string, capBytes int) string {
	if len(text) <= capBytes {
		return text
	}
	end := capBytes
	for end > 0 && !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}
