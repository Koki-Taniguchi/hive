package mention

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

type readFunc func(context.Context, string, Location) (string, bool, error)

func (f readFunc) Read(ctx context.Context, d string, l Location) (string, bool, error) {
	return f(ctx, d, l)
}

func contents(text string, folder bool) Reader {
	return readFunc(func(context.Context, string, Location) (string, bool, error) { return text, folder, nil })
}

func TestBatchPreservesOrderAndSnapshots(t *testing.T) {
	calls := 0
	reader := readFunc(func(ctx context.Context, dir string, l Location) (string, bool, error) {
		calls++
		if dir != "/p" || l != (Location{"x", 2, 2}) {
			t.Fatal(dir, l)
		}
		return "file body\n", false, nil
	})
	var empty Batch
	one, err := empty.Attach(t.Context(), reader, "/p", "x#L2 -- first")
	if err != nil || calls != 1 || !empty.Empty() || one.Empty() || one.Matches("/other") || !one.Matches("/p") || !empty.Matches("other") {
		t.Fatal(err, calls)
	}
	b, err := one.Attach(t.Context(), contents("", true), "/p", "dir")
	refs := []Reference{{Location: Location{"x", 2, 2}, Comment: "first"}, {Location: Location{Path: "dir"}, Folder: true}}
	if err != nil || !slices.Equal(b.References(), refs) || !slices.Equal(one.References(), refs[:1]) || strings.Contains(b.Content(), "/p") {
		t.Fatal(err, b)
	}
	items := b.Items()
	items[0].Path = "changed"
	if !slices.Equal(b.References(), refs) || b.Content() != `[{"path":"x","first_line":2,"last_line":2,"comment":"first","text":"file body\n"},{"path":"dir","folder":true}]` {
		t.Fatal(b.Content())
	}
	raw, err := json.Marshal(b)
	if err != nil || string(raw) != `{"directory":"/p","items":`+b.Content()+`}` {
		t.Fatal(string(raw), err)
	}
	var decoded Batch
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded != b {
		t.Fatal(decoded, err)
	}
	raw, err = json.Marshal(empty)
	if err != nil || string(raw) != "null" || json.Unmarshal(raw, &decoded) != nil || !decoded.Empty() {
		t.Fatal(string(raw), decoded)
	}
}

func TestDraftRejectsPartialChanges(t *testing.T) {
	ctx := t.Context()
	saved, err := (Batch{}).Attach(ctx, contents("one", false), "/p", "one")
	if err != nil {
		t.Fatal(err)
	}
	rejected := errors.New("cannot read")
	never := readFunc(func(context.Context, string, Location) (string, bool, error) {
		t.Fatal("unexpected read")
		return "", false, nil
	})
	for _, tc := range []struct {
		dir, arg string
		files    Reader
		want     error
	}{
		{"/other", "file", never, ErrDirectory}, {"/p", "../file", never, ErrPath},
		{"/p", "x", nil, nil},
		{"/p", "x", contents("x", true), ErrLines}, {"/p", "dir#L1", contents("", true), ErrLines},
		{"/p", "x", contents("a\x00b", false), ErrText}, {"/p", "x", contents("\xff", false), ErrText},
		{"/p", "x", contents(strings.Repeat("x", 64001), false), ErrSize},
		{"/p", "x", contents(strings.Repeat("<", 11000), false), ErrSize},
		{"/p", "x", readFunc(func(context.Context, string, Location) (string, bool, error) { return "partial", false, rejected }), rejected},
	} {
		got, e := saved.Attach(ctx, tc.files, tc.dir, tc.arg)
		if e == nil || tc.want != nil && !errors.Is(e, tc.want) || got != saved {
			t.Fatal(tc.dir, tc.arg, e, got)
		}
	}
	for _, dir := range []string{"rel", "/a/../x", "/a\u202e"} {
		if _, e := (Batch{}).Attach(ctx, never, dir, "x"); e != ErrDirectory {
			t.Fatal(dir, e)
		}
	}
	c, cancel := context.WithCancel(ctx)
	defer cancel()
	late := readFunc(func(context.Context, string, Location) (string, bool, error) { cancel(); return "late", false, nil })
	for _, f := range []Reader{late, never} {
		if got, e := saved.Attach(c, f, "/p", "two"); !errors.Is(e, context.Canceled) || got != saved {
			t.Fatal(got, e)
		}
	}
}

func TestEncodedBytesAndFileLimits(t *testing.T) {
	const header = `[{"path":"x","text":""}]`
	for _, limit := range []int{63999, 64000, 64001} {
		v, e := (Batch{}).Attach(t.Context(), contents(strings.Repeat("x", limit-len(header)), false), "/p", "x")
		if limit <= 64000 && (e != nil || len(v.Content()) != limit) || limit > 64000 && (e != ErrSize || !v.Empty()) {
			t.Fatal(limit, e)
		}
		if e == nil {
			raw, _ := json.Marshal(v)
			var next Batch
			if json.Unmarshal(raw, &next) != nil || next != v {
				t.Fatal(limit)
			}
		}
	}
	var b Batch
	for i := range 100 {
		got, err := b.Attach(t.Context(), contents("", false), "/p", fmt.Sprintf("f%d", i))
		if err != nil || got.Len() != i+1 || len(got.Items()) != i+1 {
			t.Fatal(i, err)
		}
		b = got
	}
	if got, err := b.Attach(t.Context(), nil, "/p", "next"); err != ErrLimit || got != b {
		t.Fatal(err)
	}
	if _, err := pack("/p", make([]Item, 101)); err != ErrLimit {
		t.Fatal(err)
	}
}

func TestBatchWireChecksCannotReplacePreviousSelection(t *testing.T) {
	b, _ := (Batch{}).Attach(t.Context(), contents("one", false), "/p", "one")
	for _, payload := range []string{
		"bad", "\xff", `{}`, `{"directory":"/p","items":{}}`, `{"directory":"/p","items":[]}`,
		`{"directory":"relative","items":[{"path":"valid"}]}`, `{"directory":"/p","items":[{"path":"../file"}]}`,
		`{"directory":"/p","items":[{"path":"x","comment":"a\nb"}]}`,
		`{"directory":"/p","items":[{"path":"x","text":"` + strings.Repeat("a", 64000) + `"}]}`,
	} {
		next := b
		if err := next.UnmarshalJSON([]byte(payload)); err == nil || next != b {
			t.Fatal(payload[:min(len(payload), 30)], err)
		}
	}
}

func TestNumberedAttachments(t *testing.T) {
	var draft Batch
	if _, err := draft.At(1); err != ErrIndex || draft.Items() != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"a", "b", "c"} {
		var err error
		draft, err = draft.Attach(t.Context(), contents("text "+path, false), "/p", path)
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, n := range []int{-1, 0, 4} {
		if got, err := draft.At(n); err != ErrIndex || got != (Item{}) {
			t.Fatal(n, got, err)
		}
		if got, err := draft.Remove(n); err != ErrIndex || got != draft {
			t.Fatal(n, got, err)
		}
	}
	before := draft.Items()
	for i, item := range before {
		if got, err := draft.At(i + 1); err != nil || got != item {
			t.Fatal(i, got, err)
		}
		rest, err := draft.Remove(i + 1)
		if err != nil || !slices.Equal(rest.Items(), slices.Delete(slices.Clone(before), i, i+1)) || !slices.Equal(draft.Items(), before) {
			t.Fatal(i, rest, err)
		}
	}
	for n := 3; n > 0; n-- {
		var err error
		draft, err = draft.Remove(n)
		if err != nil || !slices.Equal(draft.Items(), before[:n-1]) {
			t.Fatal(n, err, draft)
		}
	}
	if draft != (Batch{}) {
		t.Fatal(draft)
	}
}

func TestValidateTextAndNoteOnBothSides(t *testing.T) {
	v := Item{Reference: Reference{Location: Location{Path: "x"}, Comment: strings.Repeat("n", 4096)}}
	if _, err := pack("/p", []Item{v}); err != nil {
		t.Fatal(err)
	}
	v.Comment += "n"
	if _, err := pack("/p", []Item{v}); err != ErrNote {
		t.Fatal(err)
	}
	v.Comment = ""
	for _, tc := range []struct {
		bytes int
		want  error
	}{{1, ErrText}, {64000, ErrText}, {64001, ErrSize}} {
		v.Text = "\x00" + strings.Repeat("a", tc.bytes-1)
		if _, err := pack("/p", []Item{v}); err != tc.want {
			t.Fatal(tc.bytes, err)
		}
	}
}

func TestRejectMalformedEnvelopeEvenWhenDecodedValuesLookPlausible(t *testing.T) {
	var b Batch
	const prefix = `{"directory":"/p","items":`
	for _, bad := range []string{
		prefix + `[{"path":"a","text":"` + "\xff" + `"}]}`,
		`{"directory":3,"directory":"/p","items":[{"path":"a"}]}`,
		prefix + `[{"path":"a","folder":"bad"}]}`,
		prefix + `[{"path":"x"}` + strings.Repeat(" ", 64001-len(`[{"path":"x"}]`)) + `]}`,
	} {
		if err := b.UnmarshalJSON([]byte(bad)); err == nil || !b.Empty() {
			t.Fatal(len(bad), err)
		}
	}
}
