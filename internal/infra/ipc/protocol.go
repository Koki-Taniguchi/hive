// Package ipc transfers a single authenticated command per connection.
// Losing the connection never resubmits or interrupts an admitted turn.
package ipc

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

const (
	version = 6
	// Earlier v6 servers support send_with_goal but discard unknown fields.
	// Clearing a goal and skipping the planner require newer operations.
	sendWithGoal            host.Op = "send_with_goal"
	sendWithGoalControls    host.Op = "send_with_goal_controls"
	enqueueWithGoalControls host.Op = "enqueue_with_goal_controls"
	ioTimeout                       = 5 * time.Second
	maxRequest                      = 1 << 20
)

var errTooLarge = errors.New("request too large, the limit is 1 MiB")

type command struct {
	Goals    bool         `json:"goals,omitempty"`
	Progress bool         `json:"progress,omitempty"`
	Details  bool         `json:"details,omitempty"`
	Version  int          `json:"version"`
	Token    string       `json:"token"`
	Request  host.Request `json:"request"`
}
type frame struct {
	Activity     *activity.Event `json:"activity,omitempty"`
	Started      *domain.Effect  `json:"started,omitempty"`
	GoalNotice   string          `json:"goal_notice,omitempty"`
	GoalReason   string          `json:"goal_reason,omitempty"`
	GoalRevision uint64          `json:"goal_revision,omitempty"`
	Text         string          `json:"text,omitempty"`
	Thinking     string          `json:"thinking,omitempty"`
	Narration    bool            `json:"narration,omitempty"` // marks Thinking; older clients show it as such
	Question     *agent.Question `json:"question,omitempty"`
	Ask          *agent.Approval `json:"ask,omitempty"`
	Nonce        string          `json:"nonce,omitempty"`
	Result       *host.Response  `json:"result,omitempty"`
	Error        string          `json:"error,omitempty"`
}
type received struct {
	frame frame
	err   error
}
type answer struct {
	Nonce   string   `json:"nonce"`
	Values  []string `json:"values,omitempty"`
	Allow   bool     `json:"allow"`
	Message string   `json:"message,omitempty"`
}

func secret() string {
	var token [32]byte
	rand.Read(token[:])
	return hex.EncodeToString(token[:])
}

func (s *Server) handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	scanner := bufio.NewScanner(c)
	scanner.Buffer(make([]byte, 4096), maxRequest)
	enc := json.NewEncoder(c)
	connected := true
	send := func(m frame) bool {
		if connected {
			c.SetWriteDeadline(time.Now().Add(ioTimeout))
			if enc.Encode(m) != nil {
				connected = false
				c.Close()
			}
		}
		return connected
	}
	c.SetReadDeadline(time.Now().Add(ioTimeout))
	var cmd command
	read := scanner.Scan()
	if errors.Is(scanner.Err(), bufio.ErrTooLong) {
		// The client reads the answer only after it has sent the whole line.
		rest := bufio.NewReader(c)
		for err := bufio.ErrBufferFull; errors.Is(err, bufio.ErrBufferFull); {
			_, err = rest.ReadSlice('\n')
		}
		send(frame{Error: errTooLarge.Error()})
		return
	}
	if !read || json.Unmarshal(scanner.Bytes(), &cmd) != nil ||
		cmd.Version != version || len(s.token) == 0 || subtle.ConstantTimeCompare([]byte(cmd.Token), []byte(s.token)) != 1 {
		send(frame{Error: "authentication or protocol version rejected"})
		return
	}
	c.SetReadDeadline(time.Time{})
	switch cmd.Request.Op {
	case sendWithGoal, sendWithGoalControls:
		cmd.Request.Op = host.Send
	case enqueueWithGoalControls:
		cmd.Request.Op = host.Enqueue
	}
	if s.control != nil {
		switch cmd.Request.Op {
		case host.ServerStatus, host.Shutdown:
			shutdown := cmd.Request.Op == host.Shutdown
			info, err := s.control.inspect(shutdown)
			if err != nil {
				send(frame{Error: err.Error()})
				return
			}
			send(frame{Result: &host.Response{Server: &info}})
			if shutdown {
				s.control.cancel()
			}
			return
		}
		if !s.control.enter(cmd.Request.Op) {
			send(frame{Error: "hive server is stopping"})
			return
		}
		if cmd.Request.Op != host.CheckModels {
			defer s.control.leave()
		}
	}
	detach := cmd.Request.Detach
	cmd.Request.Detach = false
	stopped := false
	// Each prompt gets a one-time challenge, including each question in a
	// batch. A missing or late reply is never reused by a subsequent prompt.
	exchange := func(run context.Context, prompt frame) answer {
		if !connected || detach || stopped || run.Err() != nil {
			return answer{}
		}
		prompt.Nonce = secret()
		if !send(prompt) {
			return answer{}
		}
		// Clear any stale deadline before registering the cancel hook so a
		// concurrent cancellation cannot be overwritten.
		c.SetReadDeadline(time.Time{})
		wake := context.AfterFunc(run, func() { c.SetReadDeadline(time.Now()) })
		defer wake()
		var reply answer
		if !scanner.Scan() || json.Unmarshal(scanner.Bytes(), &reply) != nil || reply.Nonce != prompt.Nonce {
			if run.Err() != nil && errors.Is(scanner.Err(), os.ErrDeadlineExceeded) {
				// The client still needs the result. The scanner cannot read on
				// after an error, so this connection gets no further prompt.
				stopped = true
				c.SetReadDeadline(time.Time{})
				return answer{}
			}
			connected = false
			c.Close()
			return answer{}
		}
		if run.Err() != nil {
			return answer{}
		}
		return reply
	}
	events := host.Events{
		Input: func(run context.Context, q agent.Question) []string {
			reply := exchange(run, frame{Question: &q})
			if reply.Allow || reply.Message != "" {
				return nil
			}
			return q.Check(reply.Values)
		},
		Started: func(id, key string) {
			send(frame{Started: &domain.Effect{Thread: id, Key: key}})
			if detach {
				connected = false
				c.Close()
			}
		},
		Text: func(text string) {
			if text != "" {
				send(frame{Text: text})
			}
		},
		Confirm: func(run context.Context, a agent.Approval) agent.Decision {
			reply := exchange(run, frame{Ask: &a})
			if reply.Values != nil {
				return agent.Decision{}
			}
			return a.Check(agent.Decision{Allow: reply.Allow, Message: reply.Message})
		},
	}
	if cmd.Goals && !detach && cmd.Request.Op == host.Send {
		events.Goal = func(notice, reason string, revision uint64) {
			send(frame{GoalNotice: notice, GoalReason: reason, GoalRevision: revision})
		}
	}
	if cmd.Request.Op == host.Ask && !cmd.Progress {
		events.Text = nil // older clients accept only the result
	}
	if cmd.Progress && !detach && (cmd.Request.Op == host.Send || cmd.Request.Op == host.Follow || cmd.Request.Op == host.Ask) {
		sink := host.Events{Details: cmd.Details && cmd.Request.Op != host.Follow, Activity: func(e activity.Event) { send(frame{Activity: &e}) }}
		events.Details, events.Activity = sink.Details, sink.Report
		if cmd.Request.Op == host.Send {
			events.Thinking = func(text string) {
				if text != "" {
					send(frame{Thinking: text})
				}
			}
			events.Narration = func(text string) { send(frame{Thinking: text, Narration: true}) }
		}
	}
	// Followers, side questions, translations, temporary runs and catalog
	// checks have no responses to send. Disconnecting releases their work
	// without interrupting any other admitted turn.
	if cmd.Request.Op == host.Send && cmd.Request.Submit.Temporary && !detach || cmd.Request.Op == host.Follow || cmd.Request.Op == host.Ask || cmd.Request.Op == host.Translate || cmd.Request.Op == host.CheckModels || cmd.Request.Op == host.Usage && cmd.Request.Refresh {
		client, cancel := context.WithCancel(ctx)
		defer cancel()
		go func() { scanner.Scan(); cancel() }()
		ctx = client
		events.Confirm = nil
		events.Input = nil
	}
	// Cancellation of an admitted turn belongs to the server or an explicit stop.
	result, err := s.api.Call(ctx, cmd.Request, events)
	if err != nil {
		send(frame{Error: err.Error()})
		return
	}
	send(frame{Result: &result})
}

// One connection per Call allows any number of independent simultaneous turns.
type Remote struct {
	token string
	dial  func(context.Context) (net.Conn, error)
}

func (r Remote) Call(ctx context.Context, q host.Request, h host.Events) (host.Response, error) {
	c, err := r.dial(ctx)
	if err != nil {
		return host.Response{}, err
	}
	defer c.Close()
	stop := context.AfterFunc(ctx, func() { c.Close() })
	defer stop()
	enc, input := json.NewEncoder(c), bufio.NewReader(c)
	// Consume the entire line before sending a reply. Stopping at the
	// closing brace can leave an unbuffered writer blocked on the LF.
	read := func() (m frame, err error) {
		line, err := input.ReadBytes('\n')
		if err == nil {
			err = json.Unmarshal(line, &m)
		}
		return m, err
	}
	next := read
	c.SetWriteDeadline(time.Now().Add(ioTimeout))
	progress := h.Activity != nil && !q.Detach && (q.Op == host.Send || q.Op == host.Follow || q.Op == host.Ask)
	h.Details = h.Details && progress && q.Op != host.Follow
	// These operations report on work without starting a turn of their own.
	watching := q.Op == host.Follow || q.Op == host.Ask && progress
	wire := q
	if q.Submit.InitialGoalCleared || q.Submit.SkipAutoGoal {
		switch q.Op {
		case host.Send:
			wire.Op = sendWithGoalControls
		case host.Enqueue:
			wire.Op = enqueueWithGoalControls
		}
	} else if q.Op == host.Send && q.Submit.InitialGoal != "" {
		wire.Op = sendWithGoal
	}
	goals := h.Goal != nil && !q.Detach && q.Op == host.Send
	var request bytes.Buffer
	if err := json.NewEncoder(&request).Encode(command{Version: version, Token: r.token, Request: wire, Progress: progress, Details: h.Details, Goals: goals}); err != nil {
		return host.Response{}, err
	}
	if request.Len() > maxRequest {
		return host.Response{}, errTooLarge
	}
	if _, err := c.Write(request.Bytes()); err != nil {
		return host.Response{}, err
	}
	var started *domain.Effect
	var goalRevision uint64
	var goalCount int
	for {
		m, err := next()
		next = read
		if err != nil {
			if ctx.Err() != nil {
				return host.Response{}, ctx.Err()
			}
			if errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF
			}
			return host.Response{}, fmt.Errorf("server connection lost, inspect thread before retrying: %w", err)
		}
		switch {
		case m.Error != "":
			if m.Error == "unknown operation" {
				switch wire.Op {
				case sendWithGoal:
					return host.Response{}, errors.New("server cannot save goals; retry after the server updates")
				case sendWithGoalControls, enqueueWithGoalControls:
					return host.Response{}, errors.New("server cannot apply goal settings. Retry after the server updates")
				}
			}
			// Only the text crosses the socket. Callers act on these two.
			for _, known := range []error{domain.ErrStale, domain.ErrMissing} {
				if m.Error == known.Error() {
					return host.Response{}, known
				}
			}
			return host.Response{}, errors.New(m.Error)
		case m.Started != nil:
			if started != nil || !q.MatchesStart(*m.Started) {
				return host.Response{}, errors.New("invalid server frame")
			}
			started = m.Started
			if h.Started != nil {
				h.Started(started.Thread, started.Key)
			}
			if q.Detach {
				return host.Response{Accepted: started}, nil
			}
		case m.GoalNotice != "":
			// Admission and a later live instruction may each produce one notice.
			if started == nil || !goals || goalCount >= 2 || m.GoalRevision <= goalRevision {
				return host.Response{}, errors.New("invalid server frame")
			}
			h.Goal(m.GoalNotice, m.GoalReason, m.GoalRevision)
			goalCount++
			goalRevision = m.GoalRevision
		case m.Activity != nil:
			if progress && (watching || started != nil) {
				h.Report(*m.Activity)
			}
		case m.Thinking != "":
			if started == nil {
				break
			}
			hooks := agent.Hooks{Thinking: h.Thinking, Narration: h.Narration}
			if m.Narration {
				hooks.Narrate(m.Thinking)
			} else {
				hooks.Think(m.Thinking)
			}
		case m.Text != "":
			if started == nil && !watching {
				return host.Response{}, errors.New("invalid server frame")
			}
			if h.Text != nil {
				h.Text(m.Text)
			}
		case m.Ask != nil || m.Question != nil:
			reply := answer{Nonce: m.Nonce}
			// The server sends nothing while it waits for an answer. The next
			// frame, or the end of the connection, means that it stopped waiting.
			prompt, cancel := context.WithCancel(ctx)
			ahead := make(chan received, 1)
			go func() {
				m, err := read()
				ahead <- received{m, err}
				cancel()
			}()
			// The loop continues with this frame, so there is only one reader.
			next = func() (frame, error) { r := <-ahead; return r.frame, r.err }
			if started != nil && m.Nonce != "" && ctx.Err() == nil {
				switch {
				case m.Ask != nil && m.Question == nil && m.Ask.Run == started.Key && h.Confirm != nil:
					d := m.Ask.Check(h.Confirm(prompt, *m.Ask))
					reply.Allow, reply.Message = d.Allow, d.Message
				case m.Ask == nil && m.Question != nil && m.Question.Run == started.Key && m.Question.Valid() && h.Input != nil:
					reply.Values = m.Question.Check(h.Input(prompt, *m.Question))
				}
			}
			if prompt.Err() != nil {
				continue
			}
			c.SetWriteDeadline(time.Now().Add(ioTimeout))
			if enc.Encode(reply) != nil {
				// The server may have sent its result before it closed. The loop
				// reports a lost connection if it did not.
				c.SetReadDeadline(time.Now().Add(ioTimeout))
			}
		case m.Result != nil:
			return *m.Result, nil
		default:
			return host.Response{}, errors.New("invalid server frame")
		}
	}
}
