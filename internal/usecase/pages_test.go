package usecase

import (
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

// Walk forward one rune at a time as an independent oracle. Production
// locates a byte limit first and walks backward.
func TestTextPrefixIsTheLongestWholeUTF8PrefixProperty(t *testing.T) {
	prop := func(s string, b uint8) bool {
		n := int(b)
		size := 0
		for _, r := range s {
			if size+utf8.RuneLen(r) > n {
				break
			}
			size += utf8.RuneLen(r)
		}
		return textPrefix(s, n) == s[:size]
	}
	testprop.Config{Cases: 300, Seed: 73}.Check(t, prop)
	for _, s := range []string{"", "a", "ñ", "日", "😀", "a😀日b", "A\u0301"} {
		for n := 0; n <= len(s)+1; n++ {
			if !prop(s, uint8(n)) {
				t.Fatal(s, n)
			}
		}
	}
}

func TestTextPrefixStopsAtStartOnStrayContinuationBytes(t *testing.T) {
	// A truncated byte stream must not make the backward scan move before byte 0.
	if got := textPrefix("\x80\x80", 1); got != "" {
		t.Fatalf("unexpected bytes %x", got)
	}
}

func TestThreadPagesIncludeAtMostEightVisibleTurns(t *testing.T) {
	thread := domain.Thread{ID: "view"}
	items := make([]domain.Turn, 11)
	for i := range items {
		key := fmt.Sprint(i)
		items[i] = domain.Turn{Key: key, Status: domain.Completed, Prompt: "request " + key, Reply: agent.Result{Text: "reply " + key}}
	}
	for _, offset := range []int{0, 1, 3, 4, 10, 11, 12, math.MaxInt} {
		var rows = []map[string]any{}
		for i := offset; i < len(items) && len(rows) < 8; i++ {
			key := fmt.Sprint(i)
			rows = append(rows, map[string]any{"request": key, "status": domain.Completed,
				"user": "request " + key, "user_bytes": len("request " + key),
				"assistant": "reply " + key, "assistant_bytes": len("reply " + key)})
		}
		want := map[string]any{"thread": "view", "offset": offset, "total": 11, "turns": rows}
		got := readPage(thread, items, offset)
		if !reflect.DeepEqual(got, want) {
			t.Fatal(offset, got)
		}
	}
}

func TestThreadPageOffsetsCanReadTheRemainder(t *testing.T) {
	thread := domain.Thread{ID: "view"}
	log := activity.Log{Items: []activity.Item{{Kind: activity.Read, State: activity.Completed}}}
	for _, n := range []int{8191, 8192, 8193, 16384, 16385} {
		text := strings.Repeat("z", n)
		items := []domain.Turn{{Key: "previous"}, {Key: "visible", Status: domain.Interrupted, Prompt: "ask", Reply: agent.Result{Text: text, Activity: log}}}
		page := readPage(thread, items, 1)
		row := page["turns"].([]map[string]any)[0]
		if !reflect.DeepEqual(row["activity"], log.Summary()) || row["assistant_bytes"] != n {
			t.Fatal(n, row["activity"])
		}
		if n <= 8192 {
			if row["assistant"] != text || row["assistant_next_byte_offset"] != nil {
				t.Fatal(n)
			}
		} else if row["assistant"] != text[:8192]+"…" || row["assistant_next_byte_offset"] != 8192 {
			t.Fatal(n)
		}
		var restored strings.Builder
		for restored.Len() < n {
			off := restored.Len()
			got, err := readMessage(thread, items, agent.ToolInput{Request: "visible", Role: "assistant", ByteOffset: off})
			end := min(n, off+8192)
			want := map[string]any{"thread": "view", "request": "visible", "role": "assistant", "status": domain.Interrupted,
				"text": text[off:end], "total_bytes": n, "byte_offset": off}
			if end < n {
				want["next_byte_offset"] = end
			}
			if err != nil || !reflect.DeepEqual(got, want) {
				t.Fatal(n, off, err)
			}
			restored.WriteString(got["text"].(string))
		}
		if restored.String() != text {
			t.Fatal(n)
		}
	}
}

func TestChildResultLimitsOnlyTheSharedCopy(t *testing.T) {
	for _, tc := range []struct {
		n    int
		rest string
		end  int
		cut  bool
	}{
		{32767, "", 32767, false}, {32768, "", 32768, false}, {32769, "", 32768, true},
		{32764, "😀", 32768, false}, {32765, "😀", 32765, true}, {32768, "語", 32768, true},
	} {
		body := strings.Repeat("x", tc.n) + tc.rest
		v := domain.Turn{Key: "run", At: policy.Anchor{Thread: "child"}, Status: domain.Completed, Reply: agent.Result{Text: body, Session: "local"}}
		got := childResult(v)
		want := agent.Child{Thread: "child", Status: "completed", Text: body[:tc.end], Truncated: tc.cut}
		if !reflect.DeepEqual(got, want) || !utf8.ValidString(got.Text) {
			t.Fatal(tc, len(got.Text), got.Truncated)
		}
	}
}
