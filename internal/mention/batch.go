package mention

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Batch holds canonical JSON as an immutable value. Queued requests, retries
// and snapshots compare by content without sharing a mutable slice.
type Batch struct {
	dir, body string
	count     int
}

func (b Batch) Empty() bool             { return b.body == "" }
func (b Batch) Matches(dir string) bool { return b.Empty() || b.dir == dir }
func (b Batch) Content() string         { return b.body }
func (b Batch) Len() int                { return b.count }

func (b Batch) Items() []Item {
	if b.Empty() {
		return nil
	}
	// Only pack can construct a nonempty batch.
	var v []Item
	_ = json.Unmarshal([]byte(b.body), &v)
	return v
}

// References excludes the file contents from durable conversation history.
func (b Batch) References() []Reference {
	var refs []Reference
	for _, v := range b.Items() {
		refs = append(refs, v.Reference)
	}
	return refs
}

func validDirectory(dir string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && printable(dir)
}

func pack(dir string, items []Item) (Batch, error) {
	if len(items) == 0 || len(items) > MaxFiles {
		return Batch{}, ErrLimit
	}
	if !validDirectory(dir) {
		return Batch{}, ErrDirectory
	}
	for _, v := range items {
		if err := v.Location.Validate(); err != nil {
			return Batch{}, err
		}
		if len(v.Comment) > 4096 || !printable(v.Comment) {
			return Batch{}, ErrNote
		}
		if v.Folder && (v.Text != "" || v.First != 0) {
			return Batch{}, ErrLines
		}
		if len(v.Text) > MaxBytes {
			return Batch{}, ErrSize
		}
		if !utf8.ValidString(v.Text) || strings.ContainsRune(v.Text, 0) {
			return Batch{}, ErrText
		}
	}
	raw, _ := json.Marshal(items)
	if len(raw) > MaxBytes {
		return Batch{}, ErrSize
	}
	return Batch{dir: dir, body: string(raw), count: len(items)}, nil
}

// Attach acquires the complete selection before changing the draft. A
// failed read or cancellation preserves the previous snapshot.
func (b Batch) Attach(ctx context.Context, files Reader, dir, arg string) (Batch, error) {
	l, comment, err := Parse(arg)
	if err != nil {
		return b, err
	}
	if !b.Matches(dir) || !validDirectory(dir) {
		return b, ErrDirectory
	}
	items := b.Items()
	if len(items) >= MaxFiles {
		return b, ErrLimit
	}
	if files == nil {
		return b, errors.New("ファイル読み取りを利用できません")
	}
	if err := ctx.Err(); err != nil {
		return b, err
	}
	body, folder, err := files.Read(ctx, dir, l)
	if err != nil {
		return b, err
	}
	if err := ctx.Err(); err != nil {
		return b, err
	}
	next, err := pack(dir, append(items, Item{Reference: Reference{Location: l, Comment: comment, Folder: folder}, Text: body}))
	if err != nil {
		return b, err
	}
	return next, nil
}

// At and Remove use the one-based numbers shown to the user.
func (b Batch) At(n int) (Item, error) {
	items := b.Items()
	if n < 1 || n > len(items) {
		return Item{}, ErrIndex
	}
	return items[n-1], nil
}

func (b Batch) Remove(n int) (Batch, error) {
	items := b.Items()
	if n < 1 || n > len(items) {
		return b, ErrIndex
	}
	if len(items) == 1 {
		return Batch{}, nil
	}
	return pack(b.dir, append(items[:n-1], items[n:]...))
}

type wire struct {
	Directory string          `json:"directory"`
	Items     json.RawMessage `json:"items"`
}

func (b Batch) MarshalJSON() ([]byte, error) {
	if b.Empty() {
		return []byte("null"), nil
	}
	return json.Marshal(wire{Directory: b.dir, Items: json.RawMessage(b.body)})
}

func (b *Batch) UnmarshalJSON(data []byte) error {
	if bytes.Equal(data, []byte("null")) {
		*b = Batch{}
		return nil
	}
	if !utf8.Valid(data) {
		return ErrText
	}
	var v wire
	var items []Item
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	if len(v.Items) > MaxBytes {
		return ErrSize
	}
	if err := json.Unmarshal(v.Items, &items); err != nil {
		return err
	}
	next, err := pack(v.Directory, items)
	if err == nil {
		*b = next
	}
	return err
}
