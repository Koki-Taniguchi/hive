package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

const ccMeta = `{"type":"session_meta","payload":{"id":"native-thread","cwd":"/p"}}` + "\n"
const ccUser = `{"type":"event_msg","timestamp":"2026-01-01T01:00:00+01:00","payload":{"type":"user_message","message":"/clear"}}` + "\n"
const piMeta = `{"type":"session","version":3,"id":"native-thread","cwd":"/p"}` + "\n"
const piUser = `{"type":"message","id":"a","parentId":null,"message":{"role":"user","content":"first"}}` + "\n"
const clUser = `{"type":"user","uuid":"a","sessionId":"native-thread","parentUuid":null,"cwd":"/p","message":{"role":"user","content":"first"}}` + "\n"

func parse(t *testing.T, name, raw string, want ...string) Session {
	t.Helper()
	s, err := Read(t.Context(), name, strings.NewReader(raw))
	if err != nil || s.Provider() != name || s.Directory() != "/p" || s.Count() != len(want) || !strings.HasPrefix(s.Key("/p"), "import-") || strings.Contains(s.Key("/p"), "native-thread") || s.Key("/q") == s.Key("/p") {
		t.Fatal(name, err, s)
	}
	for i, x := range want {
		if s.messages[i].Text != x {
			t.Fatal(s.messages, want)
		}
	}
	return s
}
func TestCodexTextEventsAndRevert(t *testing.T) {
	raw := ccMeta + `
 {"type":"response_item","payload":{"role":"user","content":[{"type":"input_text","text":"environment"}]}}
 {"type":"event_msg","payload":{"type":"agent_message","message":"old"}}
 {"type":"event_msg","payload":{"type":"unknown","message":{}}}
 ` + ccUser + `
 {"type":"event_msg","payload":{"type":"agent_reasoning","message":"private"}}
 {"type":"event_msg","payload":{"type":"agent_message","message":" "}}
 {"type":"event_msg","payload":{"type":"agent_message","message":"hello"}}
 {"type":"event_msg","payload":{"type":"user_message","message":"gone"}}
 {"type":"event_msg","payload":{"type":"agent_message","message":"also gone"}}
 {"type":"event_msg","payload":{"type":"user_message","message":"third"}}
 {"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":2}}
 {"type":"event_msg","payload":{"type":"user_message","message":"new"}}
 `
	s := parse(t, "codex", raw, "/clear", "hello", "new")
	if !s.messages[0].User || s.messages[1].User || !s.messages[2].User || s.Updated() != time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) {
		t.Fatal(s)
	}
}
func TestPiActiveLeafOnly(t *testing.T) {
	raw := piMeta + piUser + `
 {"type":"message","id":"x","parentId":"a","message":{"role":"assistant","content":"abandoned"}}
 {"type":"message","id":"b","parentId":"a","message":{"role":"toolResult","content":"private"}}
 {"type":"message","id":"c","parentId":"b","message":{"role":"assistant","content":[{"type":"thinking","text":"private"},{"type":"text","text":"hello, "},{"type":"text","text":"pi"}]}}
 {"type":"model_change","id":"d","parentId":"c"}
 `
	s := parse(t, "pi", raw, "first", "hello, pi")
	if !s.Updated().IsZero() || s.messages[1].User || !s.messages[0].User {
		t.Fatal(s)
	}
	parse(t, "pi", strings.Replace(piMeta, `"version":3`, `"version":1`, 1)+piUser+`{"type":"message","message":{"role":"assistant","content":"legacy"}}`, "first", "legacy")
	parse(t, "pi", piMeta+piUser+`{"type":"message","id":"new","parentId":null,"message":{"role":"user","content":"new root"}}`, "new root")
}
func TestClaudeTreeAndHiddenBlocks(t *testing.T) {
	raw := clUser + clUser + `
 {"type":"user","isSidechain":true,"message":{"role":"user","content":"side"}}
 {"type":"file-history-snapshot"}
 {"type":"assistant","uuid":"x","parentUuid":"a","sessionId":"native-thread","message":{"role":"assistant","content":"abandoned"}}
 {"type":"progress","uuid":"b","parentUuid":"a"}
 {"type":"user","uuid":"c","parentUuid":"b","sessionId":"native-thread","message":{"role":"user","content":[{"type":"tool_result","content":"private"}]}}
 {"type":"assistant","uuid":"d","parentUuid":"c","sessionId":"native-thread","message":{"role":"assistant","content":[{"type":"text","text":"actual"},{"type":"tool_use","text":"ignored"}]}}
 {"type":"user","sessionId":"native-thread","message":{"role":"user","content":"@claude /new"}}
 `
	parse(t, "claude", raw, "first", "actual", "@claude /new")
	for _, f := range []string{"isMeta", "isCompactSummary", "isApiErrorMessage"} {
		parse(t, "claude", clUser+`{"type":"user","sessionId":"native-thread","`+f+`":true,"message":{"role":"user","content":"ignored"}}`, "first")
	}
	for _, txt := range []string{"<command-name>/a", "<command-message>", "<local-command-stdout>hi", "<system-reminder>", "<task-notification>", "  "} {
		parse(t, "claude", clUser+`{"type":"user","sessionId":"native-thread","message":{"role":"user","content":"`+txt+`"}}`, "first")
	}
	for _, body := range []string{`{"role":"user","content":"spoof"}`, `{"role":"assistant","content":42}`, `null`} {
		parse(t, "claude", clUser+`{"type":"assistant","sessionId":"native-thread","message":`+body+`}`, "first")
	}
}

func TestRejectedTranscripts(t *testing.T) {
	for name, lines := range map[string][]string{
		"pi":     {`{"type":"message"}`, "{", piMeta + piMeta, piMeta + `{"type":"message"}`, piMeta + `{"type":"message","id":"z","parentId":"z"}`, piMeta + piUser + strings.Replace(piUser, "first", "other", 1), strings.Replace(piMeta, ":3", ":4", 1), strings.Replace(piMeta, ":3", ":-1", 1)},
		"claude": {"{", clUser + `{"type":"user","sessionId":"q"}`, clUser + `{"type":"progress","uuid":"p","parentUuid":5}`, clUser + `{"type":"progress","uuid":"a\nb"}`},
		"codex":  {"", ccMeta + "{", ccMeta + "[]", ccMeta + "\xff", ccMeta + `{"type":"event_msg","payload":42}`, ccMeta + `{"type":"event_msg","payload":{"type":"user_message","message":42}}`, ccMeta + `{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`, ccMeta + `{"type":"event_msg","payload":{"type":"thread_rolled_back"}}`, `{"type":"session_meta","payload":"x"}`, strings.Replace(ccMeta, "/p", "relative", 1), strings.Replace(ccMeta, "/p", "/x\\n", 1), strings.Replace(ccMeta, "native-thread", "", 1)},
	} {
		for _, raw := range lines {
			if _, err := Read(t.Context(), name, strings.NewReader(raw)); !errors.Is(err, ErrFormat) {
				t.Fatal(name, raw, err)
			}
		}
	}
	for _, v := range []struct {
		provider, raw string
		err           error
	}{
		{"agy", "", ErrProvider}, {"pi", piMeta, ErrEmpty}, {"codex", strings.Repeat("\n", MaxEntries+1), ErrSize},
	} {
		if _, err := Read(t.Context(), v.provider, strings.NewReader(v.raw)); !errors.Is(err, v.err) {
			t.Fatal(v, err)
		}
	}
	if _, err := Read(t.Context(), "pi", iotest.ErrReader(io.ErrClosedPipe)); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for _, raw := range []string{"", ccMeta} {
		if _, err := Read(ctx, "codex", strings.NewReader(raw)); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	d := decoder{bytes: MaxText}
	if err := d.push("", nil, true, Message{Text: "a"}); !errors.Is(err, ErrSize) {
		t.Fatal(err)
	}
}

func TestIncrementalSelection(t *testing.T) {
	a := parse(t, "codex", ccMeta+ccUser, "/clear")
	b := parse(t, "codex", ccMeta+ccUser+`{"type":"event_msg","payload":{"type":"agent_message","message":"answer"}}`, "/clear", "answer")
	prev, err := a.Select(Cursor{})
	if err != nil || len(prev.Messages) != 1 || prev.Cursor.Read != 1 || len(prev.Cursor.Digest) != 64 {
		t.Fatal(prev, err)
	}
	v, err := b.Select(prev.Cursor)
	if err != nil || v.Cursor.Read != 2 || len(v.Messages) != 1 || v.Messages[0].Text != "answer" || v.Omitted != 0 {
		t.Fatal(v, err)
	}
	again, err := b.Select(v.Cursor)
	if err != nil || len(again.Messages) != 0 || again.Cursor != v.Cursor {
		t.Fatal(again, err)
	}
	for _, c := range []Cursor{{Read: -1}, {Read: 1, Digest: "bad"}, {Digest: "bad"}, v.Cursor} {
		if _, err := a.Select(c); !errors.Is(err, ErrChanged) {
			t.Fatal(c, err)
		}
	}
	first, _ := json.Marshal(a.messages[0])
	if _, err := a.selectWithin(Cursor{}, 2, len(first)-1); !errors.Is(err, ErrSize) {
		t.Fatal(err)
	}
	if _, err := a.selectWithin(Cursor{}, 2, len(first)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.selectWithin(Cursor{}, 2, len(first)); !errors.Is(err, ErrSize) {
		t.Fatal(err)
	}
	if _, err := (Session{}).Select(Cursor{}); !errors.Is(err, ErrEmpty) {
		t.Fatal(err)
	}
}
func TestSelectionKeepsOpeningAndLatestProperty(t *testing.T) {
	f := func(n uint16) bool {
		k := int(n%600) + 1
		s := Session{}
		for i := range k {
			s.messages = append(s.messages, Message{User: i%2 == 0, Text: strings.Repeat("a", i%17+1), At: time.Unix(int64(i), 0)})
		}
		got, err := s.Select(Cursor{})
		latest := max(1, k-199)
		return err == nil && got.Cursor.Read == k && len(got.Messages) == min(k, 200) && got.Omitted == max(0, k-200) && got.Messages[0] == s.messages[0] && slices.Equal(got.Messages[1:], s.messages[latest:])
	}
	testprop.Config{Cases: 100}.Check(t, f)
}
