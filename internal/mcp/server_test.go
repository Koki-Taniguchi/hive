package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type backend struct {
	access policy.Tools
	got    []agent.ToolInput
}

func (b *backend) ToolAccess(ctx context.Context, g agent.Grant) (policy.Tools, error) {
	if g.Secret != "test" {
		return policy.Tools{}, errors.New("private upstream detail")
	}
	return b.access, nil
}
func (b *backend) CallTool(_ context.Context, g agent.Grant, tool string, input agent.ToolInput) (any, error) {
	b.got = append(b.got, input)
	switch input.Name {
	case "conflict":
		return nil, domain.ErrMemoryChanged
	case "missing":
		return nil, domain.ErrNoteMissing
	case "protected":
		return nil, domain.ErrProtectedNote
	case "full":
		return nil, domain.MemoryFullError{Bytes: 132000, ByteLimit: 131072, Notes: 42, NoteLimit: 128}
	case "full-sentinel":
		return nil, domain.ErrMemoryFull
	case "secret":
		return nil, fmt.Errorf("denied: %w", domain.ErrSensitiveNote)
	case "bad-name":
		return nil, domain.ErrInvalidNoteName
	case "empty-body":
		return nil, domain.ErrInvalidNoteBody
	case "error":
		return nil, errors.New("private upstream detail")
	}
	return object{"called": tool, "run": g.Run}, nil
}

const hello = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18"}}`
const ready = `{"jsonrpc":"2.0","method":"notifications/initialized"}`
const list = `{"jsonrpc":"2.0","id":"list","method":"tools/list"}`

func transcript(t *testing.T, b *backend, lines ...string) []string {
	t.Helper()
	var buf strings.Builder
	err := (Server{b, agent.Grant{Run: "r", Secret: "test"}}).Serve(t.Context(), strings.NewReader(strings.Join(lines, "\n")), &buf)
	if err != nil || strings.Contains(buf.String(), "private upstream detail") {
		t.Fatal(err, buf.String())
	}
	v := strings.Split(strings.TrimSpace(buf.String()), "\n")
	for _, s := range v {
		if !json.Valid([]byte(s)) {
			t.Fatal(s)
		}
	}
	return v
}
func TestLifecycle(t *testing.T) {
	b := &backend{access: policy.Tools{Enabled: true}}
	lines := transcript(t, b, "{", "[]", `{"jsonrpc":"2.0","id":null,"method":"ping"}`, list, `{"jsonrpc":"2.0","id":0,"method":"initialize","params":{}}`, hello, list, ready, `{"jsonrpc":"2.0","id":2,"method":"ping"}`, list, hello, `{"jsonrpc":"2.0","method":"notifications/cancelled"}`)
	if len(lines) != 10 {
		t.Fatal(lines)
	}
	for i, want := range []string{"-32700", "-32600", "-32600", "-32002", "-32602", "2025-06-18", "-32002", `"result":{}`, "thread_read", "-32601"} {
		if !strings.Contains(lines[i], want) {
			t.Fatal(i, lines[i])
		}
	}
	if strings.Contains(lines[8], "memory") || strings.Contains(lines[8], "thread_list") {
		t.Fatal(lines[8])
	}
	v := transcript(t, &backend{}, strings.Replace(hello, "2025-06-18", "future", 1), ready, list)
	if !strings.Contains(v[0], "2025-11-25") || !strings.Contains(v[1], "-32001") {
		t.Fatal(v)
	}
}
func TestToolRPC(t *testing.T) {
	b := &backend{access: policy.Tools{Enabled: true, Project: true, Global: true, Write: true, Threads: true}}
	input := []string{hello, ready, list}
	for i, p := range []string{
		`{"name":"memory_search"}`, `{"name":"memory_write","arguments":{"name":"n","text":"b","revision":0}}`,
		`{"name":"memory_read","arguments":{"name":"missing"}}`,
		`{"name":"memory_read","arguments":{"name":"conflict"}}`,
		`{"name":"memory_write","arguments":{"name":"protected","text":"b","revision":0,"replaces":["manual"]}}`,
		`{"name":"memory_write","arguments":{"name":"full","text":"SUPER_SECRET_BODY","revision":0}}`,
		`{"name":"memory_write","arguments":{"name":"full-sentinel","text":"b","revision":0}}`,
		`{"name":"memory_write","arguments":{"name":"secret","text":"sk-top-secret-value","revision":0}}`,
		`{"name":"memory_write","arguments":{"name":"bad-name","text":"b","revision":0}}`,
		`{"name":"memory_write","arguments":{"name":"empty-body","text":" ","revision":0}}`,
		`{"name":"memory_read","arguments":{"name":"error"}}`,
		`{"name":"thread_read","arguments":{"thread":"other","offset":2}}`,
		`{"name":"thread_list"}`, `{"name":"not_real"}`,
	} {
		input = append(input, fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"method":"tools/call","params":%s}`, i+1, p))
	}
	v := transcript(t, b, input...)
	if len(v) != 16 || len(b.got) != 13 || b.got[0].Scope != "project" || *b.got[1].Revision != 0 || b.got[11].Thread != "other" || b.got[11].Offset != 2 {
		t.Fatal(v, b.got)
	}
	for i, want := range []string{
		"hive", "memory_write", "memory_search", "memory_write",
		"Note not found", "Revision changed",
		"Cannot overwrite or remove user-authored or imported notes",
		`132000/131072 bytes, 42/128 notes`,
		"Memory scope full.",
		"secret or credential",
		"Invalid note name",
		"Empty or invalid note text",
		"Operation unavailable",
		"thread_read", "thread_list", "-32602",
	} {
		if !strings.Contains(v[i], want) {
			t.Fatal(i, v[i], want)
		}
	}
	if !strings.Contains(v[7], `\"replaces\"`) || strings.Contains(v[7], "SUPER_SECRET_BODY") || strings.Contains(v[9], "sk-top-secret-value") {
		t.Fatalf("unexpected error text: full=%s secret=%s", v[7], v[9])
	}
}
func TestRejectInvalidToolArguments(t *testing.T) {
	tools := available(policy.Tools{Global: true, Write: true})
	for _, p := range []string{"[", `{"name":"memory_write","arguments":{}}`, `{"name":"memory_read"}`, `{"name":"memory_read","arguments":{"name":""}}`, `{"name":"memory_search","arguments":{"scope":"project"}}`, `{"name":"memory_search","arguments":{"scope":null}}`, `{"name":"memory_search","arguments":{"provider":"forged"}}`, `{"name":"memory_read","arguments":null}`, `{"name":"thread_read","arguments":{"thread":"other"}}`, `{"name":"thread_read","arguments":{"offset":-1}}`, `{"name":"thread_read","arguments":{"offset":"one"}}`} {
		if _, _, ok := parseCall([]byte(p), tools); ok {
			t.Fatal(p)
		}
	}
	if _, a, ok := parseCall([]byte(`{"name":"memory_search"}`), tools); !ok || a.Scope != "global" {
		t.Fatal(a)
	}
}

func TestPRToolRPC(t *testing.T) {
	b := &backend{access: policy.Tools{Enabled: true, PR: true}}
	v := transcript(t, b, hello, ready, list, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pr_read"}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc"}}}`)
	if len(v) != 4 || !strings.Contains(v[1], "pr_read") || strings.Contains(v[1], "pr_merge") || !strings.Contains(v[2], `\"called\":\"pr_read\"`) || !strings.Contains(v[3], "-32602") {
		t.Fatal(v)
	}
	b.access.Write = true
	v = transcript(t, b, hello, ready, list, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"pr_merge","arguments":{"url":"u","expected_head_sha":"abc","method":"squash"}}}`)
	if len(v) != 3 || !strings.Contains(v[1], "pr_merge") || !strings.Contains(v[2], `\"called\":\"pr_merge\"`) {
		t.Fatal(v)
	}
	got := b.got[len(b.got)-1]
	if len(b.got) != 2 || got.PRURL != "u" || got.ExpectedHeadSHA != "abc" || got.Method != "squash" {
		t.Fatal(b.got)
	}
}

type brokenWriter struct{}

func (brokenWriter) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestWireErrors(t *testing.T) {
	s := Server{API: &backend{}}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := s.Serve(ctx, strings.NewReader(hello), io.Discard); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := s.Serve(t.Context(), strings.NewReader(hello), brokenWriter{}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	if err := s.Serve(t.Context(), strings.NewReader(strings.Repeat("x", 1<<20)), io.Discard); err == nil {
		t.Fatal("oversize")
	}
}
