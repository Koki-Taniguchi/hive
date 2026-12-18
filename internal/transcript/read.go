// Package transcript decodes untrusted, local CLI transcripts as inert text.
// It cannot open files, contact a provider or interpret slash commands.
package transcript

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxFile     int64 = 4 << 30
	MaxEntries        = 100_000
	MaxText           = 32 << 20
	MaxMessages       = 200
	maxLine           = 32 << 20
	maxID             = 256
)

var (
	ErrOtherProject = errors.New("session belongs to a different project")
	ErrFormat       = errors.New("invalid session format or incomplete history")
	ErrSize         = errors.New("session exceeds import limits")
	ErrEmpty        = errors.New("no user messages in this session")
	ErrProvider     = errors.New("import supports codex, claude and pi")
	ErrChanged      = errors.New("imported messages have changed, use a separate snapshot")
)

type Message struct {
	User bool
	Text string
	At   time.Time
}

type Session struct {
	provider string
	native   string
	dir      string
	messages []Message
}

func (s Session) Provider() string  { return s.provider }
func (s Session) Directory() string { return s.dir }
func (s Session) Count() int        { return len(s.messages) }
func (s Session) Opening() string {
	if len(s.messages) == 0 {
		return ""
	}
	return s.messages[0].Text
}
func (s Session) Updated() time.Time {
	for _, m := range slices.Backward(s.messages) {
		if !m.At.IsZero() {
			return m.At
		}
	}
	return time.Time{}
}

// The native ID is neither a path nor a resume token in hive. Include the
// verified destination, never an arbitrary cwd selected by the transcript.
func (s Session) Key(project string) string {
	sum := sha256.Sum256([]byte(s.provider + "\x00" + project + "\x00" + s.native))
	return fmt.Sprintf("import-%x", sum[:16])
}

func Supported(provider string) bool {
	switch provider {
	case "codex", "claude", "pi":
		return true
	}
	return false
}

type node struct {
	parent  int
	message Message
}

type decoder struct {
	session   Session
	bytes     int
	index     map[string]int
	chain     []node
	leaf      int
	piVersion int
}

func Read(ctx context.Context, provider string, r io.Reader) (Session, error) {
	return ReadProject(ctx, provider, r, "")
}

// ReadProject stops at the first recorded directory without reading the
// remaining conversation when it belongs to a different project.
func ReadProject(ctx context.Context, provider string, r io.Reader, project string) (Session, error) {
	return importBounds().read(ctx, provider, r, project)
}

// Count physical file bytes and logical records separately. ScanLines
// strips LF and CRLF before the record size is checked.
type scanBounds struct {
	file          int64
	line, records int
}

func importBounds() scanBounds {
	return scanBounds{file: MaxFile, line: maxLine, records: MaxEntries}
}

func (b scanBounds) exceeded(read int64, lines, size int) bool {
	return read > b.file || lines > b.records || size > b.line
}

func (b scanBounds) read(ctx context.Context, provider string, r io.Reader, project string) (Session, error) {
	if !Supported(provider) {
		return Session{}, ErrProvider
	}
	d := decoder{session: Session{provider: provider}, index: map[string]int{}, leaf: -1}
	budget := b.file + 1
	limited := &io.LimitedReader{R: r, N: budget}
	scan := bufio.NewScanner(limited)
	// Leave room for CRLF or for one final read to discover EOF.
	frame := b.line + len("\r\n")
	scan.Buffer(make([]byte, min(32<<10, frame)), frame)
	for n := 1; scan.Scan(); n++ {
		if err := ctx.Err(); err != nil {
			return Session{}, err
		}
		if b.exceeded(budget-limited.N, n, len(scan.Bytes())) {
			return Session{}, ErrSize
		}
		line := bytes.TrimSpace(scan.Bytes())
		if len(line) == 0 {
			continue
		}
		if !utf8.Valid(line) || bytes.Equal(line, []byte("null")) {
			return Session{}, fmt.Errorf("line %d: %w", n, ErrFormat)
		}
		var err error
		switch provider {
		case "codex":
			err = d.codex(line)
		case "pi":
			err = d.pi(line)
		case "claude":
			err = d.claude(line)
		}
		if err != nil {
			return Session{}, fmt.Errorf("line %d: %w", n, err)
		}
		if project != "" && d.session.dir != "" && project != d.session.dir {
			return Session{}, ErrOtherProject
		}
	}
	if err := scan.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return Session{}, ErrSize
		}
		return Session{}, fmt.Errorf("session read failed: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	return d.finish()
}

func (d *decoder) finish() (Session, error) {
	if d.session.dir == "" {
		return Session{}, ErrFormat
	}
	s := d.session
	_, err := d.walk(func(m Message) bool {
		if m.Text != "" {
			s.messages = append(s.messages, m)
		}
		return true
	})
	if err != nil {
		return Session{}, err
	}
	slices.Reverse(s.messages)
	first := slices.IndexFunc(s.messages, func(m Message) bool { return m.User })
	if first < 0 {
		return Session{}, ErrEmpty
	}
	s.messages = s.messages[first:]
	return s, nil
}

// walk reads one branch without advancing the decoder. At most one visit
// per input entry is possible. Stopping returns the unconsumed ancestor.
func (d *decoder) walk(visit func(Message) bool) (int, error) {
	leaf := d.leaf
	for range d.chain {
		if leaf == -1 {
			break
		}
		if leaf < 0 || leaf >= len(d.chain) {
			return 0, ErrFormat
		}
		n := d.chain[leaf]
		if n.parent < -1 || n.parent >= leaf {
			return 0, ErrFormat
		}
		leaf = n.parent
		if !visit(n.message) {
			return leaf, nil
		}
	}
	if leaf != -1 {
		return 0, ErrFormat
	}
	return leaf, nil
}

// A rollback consumes whole user turns, including intervening assistant
// messages. A malformed chain or an excessive count leaves the leaf intact.
func (d *decoder) rollback(count int) error {
	if count < 1 {
		return ErrFormat
	}
	leaf, err := d.walk(func(m Message) bool {
		if m.User {
			count--
		}
		return count > 0
	})
	if err != nil || count != 0 {
		return ErrFormat
	}
	d.leaf = leaf
	return nil
}

func validID(s string) bool {
	return len(s) > 0 && len(s) <= maxID && !strings.ContainsAny(s, "\x00\r\n")
}
func (d *decoder) identify(id, dir string) error {
	if !validID(id) || d.session.native != "" && d.session.native != id {
		return ErrFormat
	}
	d.session.native = id
	if d.session.dir == "" && dir != "" {
		if !filepath.IsAbs(dir) || len(dir) > 4096 || strings.ContainsAny(dir, "\x00\r\n") {
			return ErrFormat
		}
		d.session.dir = filepath.Clean(dir)
	}
	return nil
}

// Every link must point backwards. This bounds traversal and prevents
// mixing abandoned branches into the currently selected branch.
func (d *decoder) push(id string, parent *string, linear bool, m Message) error {
	prev := d.leaf
	if !linear {
		prev = -1
		if parent != nil {
			i, ok := d.index[*parent]
			if !ok {
				return ErrFormat
			}
			prev = i
		}
	}
	if id != "" {
		if !validID(id) {
			return ErrFormat
		}
		if i, ok := d.index[id]; ok {
			if d.chain[i].message != m || !linear && d.chain[i].parent != prev {
				return ErrFormat
			}
			return nil
		}
		d.index[id] = len(d.chain)
	}
	d.bytes += len(m.Text) + len(id)
	if d.bytes > MaxText {
		return ErrSize
	}
	d.leaf = len(d.chain)
	d.chain = append(d.chain, node{parent: prev, message: m})
	return nil
}

func when(v string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, v)
	if t.UTC().Year() < 1 || t.UTC().Year() > 9999 {
		return time.Time{}
	}
	return t.UTC()
}

func (d *decoder) codex(line []byte) error {
	var rec struct {
		Type, Timestamp string
		Payload         json.RawMessage
	}
	if json.Unmarshal(line, &rec) != nil || d.session.native == "" && rec.Type != "session_meta" {
		return ErrFormat
	}
	switch rec.Type {
	case "session_meta":
		var meta struct{ ID, Cwd string }
		if json.Unmarshal(rec.Payload, &meta) != nil {
			return ErrFormat
		}
		return d.identify(meta.ID, meta.Cwd)
	case "event_msg":
		// response_item also contains injected developer context, tool results
		// and duplicates. Only the public conversation events are imported.
		var event struct {
			Type    string
			Message json.RawMessage
			Count   int `json:"num_turns"`
		}
		if json.Unmarshal(rec.Payload, &event) != nil {
			return ErrFormat
		}
		switch event.Type {
		case "user_message", "agent_message":
			var text string
			if json.Unmarshal(event.Message, &text) != nil {
				return ErrFormat
			}
			if strings.TrimSpace(text) == "" {
				return nil
			}
			return d.push("", nil, true, Message{User: event.Type == "user_message", Text: text, At: when(rec.Timestamp)})
		case "thread_rolled_back":
			return d.rollback(event.Count)
		}
	}
	return nil
}

func (d *decoder) pi(line []byte) error {
	var e struct {
		Type, ID, Cwd, Timestamp string
		ParentID                 *string
		Version                  int
		Message                  json.RawMessage
	}
	if json.Unmarshal(line, &e) != nil {
		return ErrFormat
	}
	if e.Type == "session" {
		if d.session.native != "" || e.Version < 0 || e.Version > 3 {
			return ErrFormat
		}
		d.piVersion = e.Version
		return d.identify(e.ID, e.Cwd)
	}
	if d.session.native == "" || d.piVersion >= 2 && e.ID == "" {
		return ErrFormat
	}
	var m Message
	if e.Type == "message" {
		m = visible(e.Message, e.Timestamp, "")
	}
	return d.push(e.ID, e.ParentID, d.piVersion < 2, m)
}

func (d *decoder) claude(line []byte) error {
	var e struct {
		Type, SessionID, Cwd, Timestamp, UUID                    string
		ParentUUID                                               json.RawMessage
		IsSidechain, IsMeta, IsCompactSummary, IsAPIErrorMessage bool
		Message                                                  json.RawMessage
	}
	if json.Unmarshal(line, &e) != nil {
		return ErrFormat
	}
	if e.IsSidechain {
		return nil
	}
	var m Message
	if e.Type == "user" || e.Type == "assistant" {
		if err := d.identify(e.SessionID, e.Cwd); err != nil {
			return err
		}
		if !e.IsMeta && !e.IsCompactSummary && !e.IsAPIErrorMessage {
			m = visible(e.Message, e.Timestamp, e.Type)
		}
	} else if e.UUID == "" {
		return nil
	}
	// Legacy records with no UUID are linear. A compacted transcript may
	// explicitly start a new chain with a null parent.
	var parent *string
	if e.ParentUUID != nil && json.Unmarshal(e.ParentUUID, &parent) != nil {
		return ErrFormat
	}
	return d.push(e.UUID, parent, e.UUID == "" || e.ParentUUID == nil, m)
}

func visible(raw json.RawMessage, ts, expected string) Message {
	var msg struct {
		Role    string
		Content json.RawMessage
	}
	if json.Unmarshal(raw, &msg) != nil || msg.Role != "assistant" && msg.Role != "user" || expected != "" && msg.Role != expected {
		return Message{}
	}
	var text string
	if json.Unmarshal(msg.Content, &text) != nil {
		var parts []struct{ Type, Text string }
		if json.Unmarshal(msg.Content, &parts) != nil {
			return Message{}
		}
		var body strings.Builder
		for _, p := range parts {
			if p.Type == "text" {
				body.WriteString(p.Text)
			}
		}
		text = body.String()
	}
	if strings.TrimSpace(text) == "" {
		return Message{}
	}
	if expected == "user" {
		for _, prefix := range []string{"<local-command-", "<command-name>", "<command-message>", "<system-reminder>", "<task-notification>"} {
			if strings.HasPrefix(strings.TrimSpace(text), prefix) {
				return Message{}
			}
		}
	}
	return Message{User: msg.Role == "user", Text: text, At: when(ts)}
}
