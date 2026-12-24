// Package activity tracks tool calls and provider reasoning. Wire identifiers
// correlate notifications inside one turn and are never part of a saved record.
package activity

import (
	"maps"
	"slices"
	"strings"
	"unicode/utf8"
)

type Kind string

const (
	Command  Kind = "command"
	Read     Kind = "read"
	Edit     Kind = "edit"
	Search   Kind = "search"
	MCP      Kind = "mcp"
	Delegate Kind = "delegate"
	Other    Kind = "tool"
)

type State string

const (
	Running     State = "running"
	Completed   State = "completed"
	Failed      State = "failed"
	Declined    State = "declined"
	Interrupted State = "interrupted"
	Unknown     State = "unknown"
)

type Item struct {
	Number   int   `json:"number"`
	Kind     Kind  `json:"kind"`
	State    State `json:"state"`
	ExitCode *int  `json:"exit_code,omitempty"`
}

func (v Item) Clone() Item {
	if v.ExitCode != nil {
		v.ExitCode = new(*v.ExitCode)
	}
	return v
}

type Log struct {
	Items    []Item          `json:"items,omitempty"`
	Limited  bool            `json:"limited,omitempty"`
	Headings map[int]Heading `json:"headings,omitempty"`
	// Scripts holds each command in full, keyed by call number.
	Scripts map[int]string `json:"scripts,omitempty"`
	// Thoughts holds the reasoning text the provider reported, in order.
	Thoughts []Thought `json:"thoughts,omitempty"`
	// Clipped reports that Scripts or Thoughts reached MaxHistory.
	Clipped bool `json:"clipped,omitempty"`
}

// After is the number of the last call started before this text. Zero means the text precedes every call.
type Thought struct {
	After int    `json:"after,omitempty"`
	Text  string `json:"text"`
	// Narration marks a progress note to the user instead of reasoning.
	Narration bool `json:"narration,omitempty"`
}

func (l Log) Clone() Log {
	l.Headings = maps.Clone(l.Headings)
	l.Scripts = maps.Clone(l.Scripts)
	l.Thoughts = slices.Clone(l.Thoughts)
	l.Items = slices.Clone(l.Items)
	for i := range l.Items {
		l.Items[i] = l.Items[i].Clone()
	}
	return l
}

// Append adds the record of a restarted run. Its calls continue the numbering,
// and the limits of a single run apply to the combined record.
func (l Log) Append(next Log) Log {
	if len(l.Items) == 0 && len(l.Thoughts) == 0 {
		return next
	}
	const thoughtFields = 32 // the JSON around each text
	l = l.Clone()
	base := len(l.Items)
	l.Limited, l.Clipped = l.Limited || next.Limited, l.Clipped || next.Clipped
	scripts, thoughts := 0, 0
	fit := func(text string, used *int) string {
		kept, n, clipped := fitJSON(text, MaxHistory-*used)
		*used += n
		if clipped {
			l.Clipped, *used = true, MaxHistory
		}
		return kept
	}
	for _, text := range l.Scripts {
		fit(text, &scripts)
	}
	for _, v := range l.Thoughts {
		fit(v.Text, &thoughts)
		thoughts += thoughtFields
	}
	for _, v := range next.Items {
		old := v.Number
		if base+old > MaxCalls {
			l.Limited = true
			break
		}
		v = v.Clone()
		v.Number = base + old
		l.Items = append(l.Items, v)
		if h, ok := next.Headings[old]; ok {
			if l.Headings == nil {
				l.Headings = make(map[int]Heading)
			}
			l.Headings[v.Number] = h
		}
		if script, ok := next.Scripts[old]; ok {
			if l.Scripts == nil {
				l.Scripts = make(map[int]string)
			}
			if text := fit(script, &scripts); text != "" {
				l.Scripts[v.Number] = text
			}
		}
	}
	for _, v := range next.Thoughts {
		if text := fit(v.Text, &thoughts); text != "" {
			l.Thoughts = append(l.Thoughts, Thought{After: min(base+v.After, len(l.Items)), Text: text, Narration: v.Narration})
			thoughts += thoughtFields
		}
	}
	return l
}

// WithoutVerbatim keeps the derived record and drops full commands and
// reasoning, which can hold secrets, for readers outside this machine.
func (l Log) WithoutVerbatim() Log {
	l.Scripts, l.Thoughts, l.Clipped = nil, nil, false
	return l
}

// Event details such as tool output and non-command inputs are transient.
// In the journaled Log, Headings remain derived labels while Scripts and
// Thoughts are the only verbatim fields; tool output, search queries, MCP
// arguments and child prompts are never stored.
type Event struct {
	// StepWarnings contains only fixed diagnostics computed by the owner of
	// a running turn, using its admitted goal rather than a client's cache.
	StepWarnings string `json:"step_warnings,omitempty"`
	Item         Item   `json:"item"`
	Tool         string `json:"tool,omitempty"`
	Subject      string `json:"subject,omitempty"`
	Parent       int    `json:"parent,omitempty"`
	Agent        string `json:"agent,omitempty"`
	Input        string `json:"input,omitempty"`
	Output       string `json:"output,omitempty"`
	Delta        bool   `json:"delta,omitempty"`
	Truncated    bool   `json:"truncated,omitempty"`
	// Narration marks a child's progress note among its thinking events.
	Narration bool `json:"narration,omitempty"`
	// Heading is the label in the saved record. It is present without details
	// and stays inside the host.
	Heading Heading `json:"-"`
}

const reconnectTool = "reconnect"

// Reconnecting is a live notice about a lost provider connection. An empty
// message means that the run starts again.
func Reconnecting(message string) Event {
	return Event{Item: Item{Kind: Other, State: Running}, Tool: reconnectTool, Delta: true, Output: message}
}

func (e Event) Reconnecting() bool {
	return e.Delta && e.Tool == reconnectTool && e.Item.Kind == Other
}

const (
	MaxCalls   = 256
	MaxDetail  = 4096
	MaxTraffic = 65536
	MaxHistory = 1 << 20
	maxDeltas  = 1024
)

// Trace belongs to a single wire reader. Ignore duplicates, unknown IDs
// for output, and events after completion. Headings are derived and never raw;
// Scripts and Thoughts are the only verbatim fields stored in Log (bounded by
// MaxHistory each), while tool output, search queries, MCP arguments and child
// prompts are never stored.
type Trace struct {
	Observe         func(Event)
	Details         bool
	slots           map[string]int
	names           []string
	services        map[int]string // live labels of service calls, never stored
	log             Log
	used, deltas    int
	scriptsUsed     int
	scriptsFull     bool
	thoughtsUsed    int
	thoughtsFull    bool
	thought         strings.Builder
	thoughtJSON     int
	thoughtHasText  bool
	thoughtOverflow bool
	closed          bool
}

// HasItems reports whether any tool call has been observed in this trace.
func (t *Trace) HasItems() bool {
	return len(t.log.Items) > 0 || t.log.Limited
}

func clipToolName(name string) string {
	const maxTool = 64
	if len(name) <= maxTool {
		return name
	}
	n := maxTool
	for n > 0 && !utf8.RuneStart(name[n]) {
		n--
	}
	return name[:n]
}

// jsonRuneSize returns the byte count encoding/json writes for one decoded
// rune (or one invalid UTF-8 byte coerced to U+FFFD) inside a JSON string.
// Measuring JSON-encoded size keeps saved turns well under the journal's
// 16 MiB transaction limit even for HTML/control-heavy scripts or reasoning.
func jsonRuneSize(r rune, width int) int {
	switch r {
	case '\\', '"', '\n', '\r', '\t':
		return 2
	case '<', '>', '&', '\u2028', '\u2029':
		return 6
	}
	if r < 0x20 {
		return 6
	}
	if r == utf8.RuneError && width == 1 {
		return 3
	}
	return width
}

// fitJSON keeps the longest UTF-8 rune-boundary prefix of s whose JSON-encoded
// string size (including quotes) fits within budget bytes.
func fitJSON(s string, budget int) (string, int, bool) {
	if budget < 2 {
		return "", 0, s != ""
	}
	used := 2
	for i := 0; i < len(s); {
		r, w := utf8.DecodeRuneInString(s[i:])
		n := jsonRuneSize(r, w)
		if used+n > budget {
			return s[:i], used, true
		}
		used += n
		i += w
	}
	return s, used, false
}

func (t *Trace) locate(id string, k Kind) (int, bool) {
	if t.closed || id == "" || len(id) > 256 {
		return -1, false
	}
	if i, ok := t.slots[id]; ok {
		return i, false
	}
	if !k.valid() {
		return -1, false
	}
	// End the thought even for a call past the limit, so that reasoning before
	// and after it is not joined.
	t.flushThought()
	n := len(t.log.Items)
	if n >= MaxCalls {
		t.log.Limited = true
		return -1, false
	}
	if t.slots == nil {
		t.slots = make(map[string]int)
	}
	t.slots[id] = n
	t.log.Items = append(t.log.Items, Item{Number: n + 1, Kind: k, State: Running})
	t.names = append(t.names, "")
	return n, true
}

// Think appends a reasoning delta to the pending thought, merging consecutive
// deltas until the next call starts or Close is called.
func (t *Trace) Think(text string) {
	if t.closed || text == "" || t.thoughtsFull {
		return
	}
	if !t.thoughtHasText && strings.TrimSpace(text) != "" {
		t.thoughtHasText = true
	}
	if t.thoughtOverflow {
		return
	}
	contentBudget := MaxHistory - t.thoughtsUsed - 2
	if contentBudget < 0 {
		t.thoughtOverflow = true
		return
	}
	for i := 0; i < len(text); {
		r, w := utf8.DecodeRuneInString(text[i:])
		n := jsonRuneSize(r, w)
		if t.thoughtJSON+n > contentBudget {
			if i > 0 {
				t.thought.WriteString(text[:i])
			}
			t.thoughtOverflow = true
			return
		}
		t.thoughtJSON += n
		i += w
	}
	t.thought.WriteString(text)
}

// Narrate records a complete progress note apart from the reasoning around it.
func (t *Trace) Narrate(text string) {
	t.flushThought()
	n := len(t.log.Thoughts)
	t.Think(text)
	t.flushThought()
	if len(t.log.Thoughts) > n {
		t.log.Thoughts[n].Narration = true
	}
}

func (t *Trace) flushThought() {
	if t.thought.Len() == 0 && !t.thoughtOverflow {
		t.thoughtHasText = false
		return
	}
	text := t.thought.String()
	used := t.thoughtJSON + 2
	overflow := t.thoughtOverflow
	hasText := t.thoughtHasText
	t.thought.Reset()
	t.thoughtJSON = 0
	t.thoughtOverflow = false
	t.thoughtHasText = false
	if !hasText {
		return
	}
	if overflow {
		t.log.Clipped = true
		t.thoughtsFull = true
		t.thoughtsUsed = MaxHistory
	} else {
		t.thoughtsUsed += used
	}
	if strings.TrimSpace(text) != "" {
		t.log.Thoughts = append(t.log.Thoughts, Thought{After: len(t.log.Items), Text: text})
	}
}

func (t *Trace) Start(id string, k Kind, input string) {
	t.StartNamed(id, k, "", input)
}

func (t *Trace) StartNamed(id string, k Kind, tool, input string) {
	if i, created := t.locate(id, k); created {
		t.names[i] = clipToolName(tool)
		if ServiceTool(tool) {
			if t.services == nil {
				t.services = make(map[int]string)
			}
			t.services[i] = input
		}
		t.remember(i, input)
		if k == Command {
			t.recordScript(t.log.Items[i].Number, input)
		}
		t.emit(i, input, "", false)
	}
}

func (t *Trace) remember(i int, input string) {
	item := t.log.Items[i]
	if h := historyHeading(item.Kind, t.names[i], input); h != (Heading{}) {
		if t.log.Headings == nil {
			t.log.Headings = make(map[int]Heading)
		}
		t.log.Headings[item.Number] = h
	}
}

func (t *Trace) recordScript(num int, input string) {
	if strings.TrimSpace(input) == "" {
		return
	}
	if t.scriptsFull {
		t.log.Clipped = true
		return
	}
	prefix, used, clipped := fitJSON(input, MaxHistory-t.scriptsUsed)
	if clipped {
		t.log.Clipped = true
		t.scriptsFull = true
		t.scriptsUsed = MaxHistory
	} else {
		t.scriptsUsed += used
	}
	if strings.TrimSpace(prefix) == "" {
		return
	}
	if t.log.Scripts == nil {
		t.log.Scripts = make(map[int]string)
	}
	t.log.Scripts[num] = strings.Clone(prefix)
}

// A completion can be the first observed event. A mismatched kind cannot
// close a different call. An empty kind can only refer to an existing call.
func (t *Trace) End(id string, k Kind, state State, code *int, input, output string) {
	t.EndNamed(id, k, "", state, code, input, output)
}

func (t *Trace) EndNamed(id string, k Kind, tool string, state State, code *int, input, output string) {
	switch state {
	case Completed, Failed, Declined, Interrupted, Unknown:
	default:
		return
	}
	i, created := t.locate(id, k)
	if i < 0 {
		return
	}
	v := &t.log.Items[i]
	if v.State != Running || k != "" && k != v.Kind {
		return
	}
	if created || t.names[i] == "" && tool != "" {
		t.names[i] = clipToolName(tool)
	}
	if _, ok := t.log.Headings[v.Number]; !ok || (v.Kind == Command && t.log.Headings[v.Number].Subject == "" && t.log.Scripts[v.Number] == "" && !t.scriptsFull) {
		t.remember(i, input)
	}
	if v.Kind == Command {
		if _, ok := t.log.Scripts[v.Number]; !ok {
			t.recordScript(v.Number, input)
		}
	}
	v.State = state
	if v.Kind == Command && code != nil {
		v.ExitCode = new(*code)
		if *code != 0 && v.State == Completed {
			v.State = Failed
		}
	}
	if !created {
		input = t.services[i]
	}
	t.emit(i, input, output, false)
}

func (t *Trace) CommandRunning(id string) bool {
	i, ok := t.slots[id]
	return ok && t.log.Items[i].Kind == Command && t.log.Items[i].State == Running
}

func (t *Trace) Delta(id, text string) bool {
	if !t.Details || t.Observe == nil || text == "" || t.deltas >= maxDeltas || t.used >= MaxTraffic {
		return false
	}
	if t.CommandRunning(id) {
		i := t.slots[id]
		t.deltas++
		t.emit(i, "", text, true)
		return true
	}
	return false
}

func clipDetail(text string) (string, bool) {
	if len(text) <= MaxDetail {
		return text, false
	}
	n := MaxDetail
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n], true
}

// clip bounds live tool output against both MaxDetail and the per-turn
// MaxTraffic output budget.
func (t *Trace) clip(text string) (string, bool) {
	n := min(len(text), MaxDetail, MaxTraffic-t.used)
	for n > 0 && n < len(text) && !utf8.RuneStart(text[n]) {
		n--
	}
	t.used += n
	return text[:n], n < len(text)
}

func (t *Trace) emit(i int, input, output string, delta bool) {
	if t.Observe == nil {
		return
	}
	e := Event{Item: t.log.Items[i].Clone(), Tool: t.names[i], Delta: delta, Heading: t.log.Headings[t.log.Items[i].Number]}
	if t.Details {
		var a, b bool
		if e.Item.Kind == Command {
			if strings.TrimSpace(input) != "" {
				if script, ok := t.log.Scripts[e.Item.Number]; ok {
					e.Input = script
					a = len(script) < len(input)
				} else {
					a = true
				}
			}
		} else {
			e.Input, a = clipDetail(input)
		}
		if a && len(e.Input) < len(t.log.Headings[e.Item.Number].Subject) {
			// When the script budget is spent, keep the same bounded label that
			// replay will display.
			e.Subject = t.log.Headings[e.Item.Number].Subject
		}
		e.Output, b = t.clip(output)
		e.Truncated = a || b
	}
	t.Observe(e)
}

// Close never infers success from the outer turn result. A tool without a
// terminal event may have produced side effects before the stream ended.
func (t *Trace) Close() Log {
	t.flushThought()
	t.closed = true
	t.slots = nil
	for i := range t.log.Items {
		if t.log.Items[i].State == Running {
			t.log.Items[i].State = Interrupted
			t.emit(i, "", "", false)
		}
	}
	return t.log.Clone()
}
