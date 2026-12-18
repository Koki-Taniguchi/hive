package usecase_test

import (
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestReadEntireLongMessageWithinActiveLineage(t *testing.T) {
	fixture := newStore(t)
	api := open(t, fixture, nil)
	user := strings.Repeat("u", 8192) + "①"
	response := "先頭" + strings.Repeat("😀中\n", 4800) + "末尾"
	count := 0
	s := open(t, fixture, func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
		if r.Key != "read" {
			return agent.Result{Text: response, Session: "secret-session"}, nil
		}
		count++
		read := func(a agent.ToolInput) map[string]any {
			out, err := api.CallTool(ctx, r.Grant, "thread_read", a)
			if err != nil {
				t.Fatal(err)
			}
			return out.(map[string]any)
		}
		preview := read(agent.ToolInput{})
		rows := preview["turns"].([]map[string]any)
		if len(rows) != 1 || rows[0]["request"] != "visible" || rows[0]["user_next_byte_offset"] != 8192 || rows[0]["assistant_next_byte_offset"] != 8190 || rows[0]["assistant_bytes"] != len(response) {
			t.Fatal("preview boundary")
		}
		for _, offset := range []int{1, math.MaxInt} {
			end := read(agent.ToolInput{Offset: offset})
			if len(end["turns"].([]map[string]any)) != 0 || end["total"] != 1 {
				t.Fatal(end)
			}
		}
		for role, want := range map[string]string{"assistant": response, "user": user} {
			var data strings.Builder
			for {
				out := read(agent.ToolInput{Request: "visible", Role: role, ByteOffset: data.Len()})
				part := out["text"].(string)
				if len(part) > 8192 || len(part) == 0 || !utf8.ValidString(part) || out["total_bytes"] != len(want) || out["byte_offset"] != data.Len() || out["role"] != role || out["thread"] != "origin" || out["request"] != "visible" {
					t.Fatal("invalid page")
				}
				data.WriteString(part)
				next, more := out["next_byte_offset"]
				if !more {
					break
				}
				if next != data.Len() {
					t.Fatal("invalid continuation", next)
				}
			}
			if data.String() != want {
				t.Fatal("message not reproduced", role)
			}
		}
		if got := read(agent.ToolInput{Request: "visible", Role: "user", ByteOffset: len(user)}); got["text"] != "" || got["next_byte_offset"] != nil {
			t.Fatal(got)
		}
		for _, input := range []agent.ToolInput{
			{Request: "visible", Role: "assistant", ByteOffset: 1}, {Request: "visible", Role: "user", ByteOffset: len(user) + 1},
			{Request: "visible", Role: "user", ByteOffset: math.MaxInt}, {Request: "visible", Role: "user", ByteOffset: -1},
			{Request: "visible", Role: "system"}, {Request: "visible", Role: "user", Offset: 1},
			{Request: "other", Role: "assistant"}, {Request: "origin", Role: "assistant"}, {Request: "read", Role: "user"},
			{Request: "other", Thread: "other", Role: "user"},
		} {
			if _, err := api.CallTool(ctx, r.Grant, "thread_read", input); !errors.Is(err, usecase.ErrToolDenied) {
				t.Fatal(input, err)
			}
		}
		return agent.Result{}, nil
	})
	send(t, s, first("other"))
	send(t, s, first("origin"))
	if err := s.Clear(t.Context(), "origin"); err != nil {
		t.Fatal(err)
	}
	send(t, s, usecase.Submit{Thread: "origin", Key: "visible", Text: user})
	send(t, s, usecase.Submit{Thread: "origin", Key: "read", Text: "carry on", MCP: true})
	if count != 1 {
		t.Fatal(count)
	}
}
