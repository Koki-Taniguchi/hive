// Package activity tracks only tool calls. Wire identifiers correlate
// notifications inside one turn and are never part of a saved record.
package activity

import (
	"maps"
	"slices"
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
}

func (l Log) Clone() Log {
	l.Headings = maps.Clone(l.Headings)
	l.Items = slices.Clone(l.Items)
	for i := range l.Items {
		l.Items[i] = l.Items[i].Clone()
	}
	return l
}

// Event details are transient. The journal only accepts the smaller Log.
type Event struct {
	Item      Item   `json:"item"`
	Tool      string `json:"tool,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Parent    int    `json:"parent,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Input     string `json:"input,omitempty"`
	Output    string `json:"output,omitempty"`
	Delta     bool   `json:"delta,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

const (
	MaxCalls   = 256
	MaxDetail  = 4096
	MaxTraffic = 65536
	maxDeltas  = 1024
)

// Trace belongs to a single wire reader. Ignore duplicates, unknown IDs
// for output, and events after completion. It holds no raw input or output.
type Trace struct {
	Observe      func(Event)
	Details      bool
	slots        map[string]int
	names        []string
	log          Log
	used, deltas int
	closed       bool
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

func (t *Trace) Start(id string, k Kind, input string) {
	t.StartNamed(id, k, "", input)
}

func (t *Trace) StartNamed(id string, k Kind, tool, input string) {
	if i, created := t.locate(id, k); created {
		t.names[i] = clipToolName(tool)
		t.remember(i, input)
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
	if _, ok := t.log.Headings[v.Number]; !ok {
		t.remember(i, input)
	}
	v.State = state
	if v.Kind == Command && code != nil {
		v.ExitCode = new(*code)
		if *code != 0 && v.State == Completed {
			v.State = Failed
		}
	}
	if !created {
		input = ""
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
	e := Event{Item: t.log.Items[i].Clone(), Tool: t.names[i], Delta: delta}
	if t.Details {
		var a, b bool
		e.Input, a = t.clip(input)
		if a && len(e.Input) < len(t.log.Headings[e.Item.Number].Subject) {
			// A noisy early command can exhaust the raw detail allowance.
			// Keep the same bounded label that replay will display.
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
