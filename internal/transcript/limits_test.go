package transcript

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestSessionLimits(t *testing.T) {
	s := parse(t, "codex", ccMeta+ccUser, "/clear")
	if s.Opening() != "/clear" || (Session{}).Opening() != "" {
		t.Fatal("opening")
	}
	var blank decoder
	if blank.identify("bad\n", "/p") == nil || blank.identify("ok", "") != nil || blank.identify("ok", "/p") != nil {
		t.Fatal(blank)
	}
	parse(t, "pi", strings.Replace(piMeta, ":3", ":1", 1)+piUser+piUser, "first")
	parse(t, "claude", clUser+`{"type":"file-history-snapshot","parentUuid":17}`, "first")
	if s.Key("/p") != "import-51ca0ffd7333d678834800f4c322888c" {
		t.Fatal(s.Key("/p"))
	}
	for _, v := range []struct {
		id string
		ok bool
	}{
		{"", false}, {"a", true}, {strings.Repeat("x", 256), true}, {strings.Repeat("x", 257), false}, {"x\x00", false},
	} {
		if validID(v.id) != v.ok {
			t.Fatal(v)
		}
	}
	for _, dir := range []string{"/" + strings.Repeat("d", 4095), "/" + strings.Repeat("d", 4096)} {
		var d decoder
		if (d.identify("a", dir) == nil) != (len(dir) == 4096) {
			t.Fatal(len(dir))
		}
	}
	var d decoder
	if err := d.identify("a", "/first"); err != nil {
		t.Fatal(err)
	}
	if err := d.identify("a", "/later"); err != nil || d.session.dir != "/first" {
		t.Fatal(err, d)
	}
	d.bytes = MaxText - 3
	d.index = make(map[string]int)
	if err := d.push("a", nil, true, Message{Text: "ab"}); err != nil || d.bytes != MaxText {
		t.Fatal(err, d)
	}
	if err := d.push("b", nil, true, Message{}); !errors.Is(err, ErrSize) {
		t.Fatal(err)
	}
	for _, stamp := range []string{"0000-01-01T01:00:00Z", "9999-12-31T23:59:59-01:00", "invalid"} {
		if !when(stamp).IsZero() {
			t.Fatal(stamp, when(stamp))
		}
	}
	for _, stamp := range []string{"0001-01-01T01:00:00Z", "9999-12-31T23:59:59Z"} {
		if when(stamp).IsZero() {
			t.Fatal(stamp)
		}
	}
}

func TestImportBoundsWithoutAllocatingLargeSessions(t *testing.T) {
	b := importBounds()
	const file int64 = 4_294_967_296
	const line = 33_554_432
	const records = 100_000
	if b.exceeded(file, records, line) || !b.exceeded(file+1, 1, 1) || !b.exceeded(1, records+1, 1) || !b.exceeded(1, 1, line+1) {
		t.Fatal(b)
	}
}

type recordingReader struct {
	io.Reader
	first, read int
}

func (r *recordingReader) Read(p []byte) (int, error) {
	if r.first == 0 {
		r.first = len(p)
	}
	n, err := r.Reader.Read(p)
	r.read += n
	return n, err
}

func TestScannerLimitsInitialBufferAndLookahead(t *testing.T) {
	raw := ccMeta + ccUser
	for _, tc := range []struct {
		name   string
		b      scanBounds
		want   int
		excess bool
	}{
		{"regular", importBounds(), 32 << 10, false},
		{"short", scanBounds{file: 1 << 20, line: len(ccUser) - 1, records: 2}, len(ccUser) + 1, false},
		{"overflow", scanBounds{file: int64(len(raw)), line: 1 << 20, records: 2}, len(raw) + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := raw
			if tc.excess {
				input += strings.Repeat("x", 4096)
			}
			r := &recordingReader{Reader: strings.NewReader(input)}
			s, err := tc.b.read(t.Context(), "codex", r, "")
			if r.first != tc.want {
				t.Fatal("first read", r.first, tc.want)
			}
			if tc.excess {
				if r.read != len(raw)+1 || !errors.Is(err, ErrSize) || s.Count() != 0 {
					t.Fatal(r.read, err, s)
				}
			} else if err != nil || s.Count() != 1 {
				t.Fatal(err, s)
			}
		})
	}
}

func TestRecordLimitExcludesLineEndings(t *testing.T) {
	row := strings.TrimSuffix(ccUser, "\n")
	for _, end := range []string{"", "\n", "\r\n"} {
		for _, more := range []string{"", " ", "  ", "   "} {
			raw := ccMeta + row + more + end
			b := scanBounds{file: int64(len(raw)), line: len(row), records: 2}
			s, err := b.read(t.Context(), "codex", strings.NewReader(raw), "/p")
			if more == "" {
				if err != nil || s.Count() != 1 {
					t.Errorf("terminator %q exact size: %v", end, err)
				}
			} else if !errors.Is(err, ErrSize) || s.Count() != 0 {
				t.Errorf("terminator %q excess %d: %v", end, len(more), err)
			}
		}
	}
}

func TestScannerBoundaries(t *testing.T) {
	ctx := t.Context()
	if _, err := ReadProject(ctx, "codex", strings.NewReader(ccMeta+"bad"), "/else"); !errors.Is(err, ErrOtherProject) {
		t.Fatal(err)
	}
	if _, err := ReadProject(ctx, "codex", strings.NewReader(ccMeta+ccUser), "/p"); err != nil {
		t.Fatal(err)
	}
	raw := ccMeta + ccUser
	if _, err := Read(ctx, "codex", strings.NewReader(raw+strings.Repeat("\n", 99_998))); err != nil {
		t.Fatal(err)
	}
	n := int64(len(raw))
	for _, v := range []struct {
		bytes int64
		line  int
		ok    bool
	}{{n, len(ccUser) - 1, true}, {n - 1, len(ccUser) - 1, false}, {n, len(ccUser) - 2, false}} {
		b := scanBounds{file: v.bytes, line: v.line, records: 2}
		_, err := b.read(ctx, "codex", strings.NewReader(raw), "")
		if (err == nil) != v.ok {
			t.Fatal(v, err)
		}
	}
	large := strings.Replace(raw, "/clear", strings.Repeat("a", 80<<10), 1)
	if _, err := Read(ctx, "codex", strings.NewReader(large)); err != nil {
		t.Fatal(err)
	}
	done, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Read(done, "codex", strings.NewReader("bad")); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	for _, raw := range []string{ccMeta + "null", ccMeta + "{\"data\":\"\xff\"}", strings.Replace(ccMeta, "/p", "", 1) + ccUser, ccUser + ccMeta, ccMeta + `{"type":"session_meta","payload":"bad"}`, ccMeta + `{"type":"session_meta","payload":{"id":"","cwd":"/p"}}`} {
		if _, err := Read(ctx, "codex", strings.NewReader(raw)); !errors.Is(err, ErrFormat) {
			t.Fatal(err, raw)
		}
	}
}
func TestBranchesAndMalformedRecords(t *testing.T) {
	for name, bad := range map[string][]string{
		"claude": {clUser + "{", clUser + `{"type":"progress","uuid":"m","parentUuid":"a"}` + "\n" + strings.Replace(clUser, "null", `"m"`, 1)},
		"pi":     {piMeta + "{", `{"type":"foo","id":"first"}` + "\n" + piMeta + piUser, strings.Replace(piMeta, ":3", ":2", 1) + `{"type":"message"}`},
		"codex":  {ccMeta + "{", ccMeta + `{"type":"session_meta","payload":5}`},
	} {
		for _, raw := range bad {
			if _, err := Read(t.Context(), name, strings.NewReader(raw)); !errors.Is(err, ErrFormat) {
				t.Fatal(name, err, raw)
			}
		}
	}
	parse(t, "codex", ccMeta+ccUser+`{"type":"event_msg","payload":{"type":"thread_rolled_back","num_turns":1}}`+"\n"+strings.Replace(ccUser, "/clear", "replacement", 1), "replacement")
	parse(t, "pi", strings.Replace(piMeta, ":3", ":0", 1)+piUser, "first")
	parse(t, "pi", strings.Replace(piMeta, ":3", ":2", 1)+piUser+`
 {"type":"message","id":"b","parentId":"a","message":{"role":"assistant","content":"replaced"}}
 {"type":"message","id":"c","parentId":"a","message":{"role":"assistant","content":"kept"}}
 {"type":"custom","id":"d","parentId":"c","message":{"role":"user","content":"ignored"}}`, "first", "kept")
	parse(t, "claude", clUser+`
 {"type":"assistant","sessionId":"native-thread","uuid":"x","message":{"role":"assistant","content":"<task-notification>kept"}}
 {"type":"user","sessionId":"native-thread","parentUuid":null,"message":{"role":"user","content":"trailing"}}
 {"type":"user","sessionId":"native-thread","message":{"role":"user","content":"  <command-name> /slack"}}
 `, "first", "<task-notification>kept", "trailing")
}

func TestSelectionChecksOmittedMessagesAndByteCaps(t *testing.T) {
	s := Session{messages: []Message{{User: true, Text: "a"}, {Text: "b"}, {User: true, Text: strings.Repeat("x", 500)}, {Text: "z"}, {Text: "y"}}}
	bytes := func(i int) int { b, _ := json.Marshal(s.messages[i]); return len(b) }
	n := bytes(0) + bytes(3) + bytes(4)
	for _, v := range []struct{ budget, want int }{{n, 3}, {n - 1, 2}, {n + bytes(1), 3}} {
		got, err := s.selectWithin(Cursor{}, 200, v.budget)
		if err != nil || len(got.Messages) != v.want || got.Omitted != 5-v.want || got.Messages[0].Text != "a" || got.Messages[v.want-1].Text != "y" {
			t.Fatal(got, err)
		}
		s.messages[2].Text = strings.Repeat("w", 500)
		if _, err = s.Select(got.Cursor); !errors.Is(err, ErrChanged) {
			t.Fatal(got.Cursor, err)
		}
		s.messages[2].Text = strings.Repeat("x", 500)
	}
}

func TestWalkRequiresOlderParentBeforeEachVisit(t *testing.T) {
	for _, tc := range []struct{ leaf, parent int }{{-2, -1}, {1, -1}, {0, -2}, {0, 0}, {0, 1}} {
		d := decoder{leaf: tc.leaf, chain: []node{{parent: tc.parent}}}
		_, err := d.walk(func(Message) bool { t.Fatal("visited invalid node"); return false })
		if !errors.Is(err, ErrFormat) || d.leaf != tc.leaf {
			t.Fatal(tc, d.leaf, err)
		}
	}
	d := decoder{leaf: 0}
	if _, err := d.walk(nil); !errors.Is(err, ErrFormat) {
		t.Fatal("no nodes", err)
	}
	d = decoder{leaf: 2, chain: []node{
		{parent: -1, message: Message{User: true, Text: "root"}},
		{parent: 0, message: Message{Text: "old"}},
		{parent: 0, message: Message{Text: "new"}},
	}}
	for _, stop := range []bool{false, true} {
		var got string
		leaf, err := d.walk(func(m Message) bool { got += m.Text; return !stop })
		if err != nil || d.leaf != 2 || stop && (leaf != 0 || got != "new") || !stop && (leaf != -1 || got != "newroot") {
			t.Fatal(stop, leaf, d.leaf, got, err)
		}
	}
}

func TestRollbackAdvancesOnlyAfterAllUserTurnsWereFound(t *testing.T) {
	d := decoder{session: Session{dir: "/p"}, leaf: 3, chain: []node{
		{parent: -1, message: Message{User: true, Text: "a"}},
		{parent: 0, message: Message{Text: "b"}},
		{parent: 1, message: Message{User: true, Text: "c"}},
		{parent: 2, message: Message{Text: "d"}},
	}}
	for _, n := range []int{-1, 0, 3, 100_000} {
		if err := d.rollback(n); !errors.Is(err, ErrFormat) || d.leaf != 3 {
			t.Fatal(n, d.leaf, err)
		}
	}
	if err := d.rollback(1); err != nil || d.leaf != 1 {
		t.Fatal(d.leaf, err)
	}
	for range 2 {
		s, err := d.finish()
		if err != nil || s.Count() != 2 || s.Opening() != "a" || s.messages[1].Text != "b" || d.leaf != 1 {
			t.Fatal(s, d.leaf, err)
		}
	}
	if err := d.rollback(1); err != nil || d.leaf != -1 {
		t.Fatal(d.leaf, err)
	}
	if err := d.rollback(1); !errors.Is(err, ErrFormat) || d.leaf != -1 {
		t.Fatal(d.leaf, err)
	}
}

func TestBrokenAncestryNeverReturnsPartialText(t *testing.T) {
	d := decoder{
		session: Session{dir: "/p"},
		leaf:    1,
		chain:   []node{{parent: 0}, {parent: 0, message: Message{User: true, Text: "fork"}}},
	}
	if s, err := d.finish(); !errors.Is(err, ErrFormat) || s.Count() != 0 {
		t.Fatal(s, err)
	}
}

func TestMissingParentIsNotTheFirstNode(t *testing.T) {
	raw := piMeta + piUser + `{"type":"message","id":"orphan","parentId":"missing","message":{"role":"assistant","content":"not a reply"}}`
	if _, err := Read(t.Context(), "pi", strings.NewReader(raw)); !errors.Is(err, ErrFormat) {
		t.Fatal(err)
	}
}

func TestSelectionSerializedSizeBoundary(t *testing.T) {
	opening := Message{User: true}
	data, err := json.Marshal(opening)
	if err != nil {
		t.Fatal(err)
	}
	opening.Text = strings.Repeat("a", (6<<20)-len(data))
	s := Session{messages: []Message{opening}}
	if got, err := s.Select(Cursor{}); err != nil || len(got.Messages) != 1 || got.Messages[0] != opening {
		t.Fatal(got.Cursor, err)
	}
	s.messages[0].Text += "b"
	if _, err := s.Select(Cursor{}); !errors.Is(err, ErrSize) {
		t.Fatal(err)
	}
}

func TestProjectCanBeRecordedAfterAnInitialMetadataEvent(t *testing.T) {
	early := `{"type":"session_meta","payload":{"id":"native-thread"}}` + "\n"
	if s, err := ReadProject(t.Context(), "codex", strings.NewReader(early+ccMeta+ccUser), "/p"); err != nil || s.Directory() != "/p" {
		t.Fatal(s, err)
	}
}
