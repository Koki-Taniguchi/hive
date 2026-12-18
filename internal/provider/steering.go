package provider

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// The provider's original event loop is the only reader. This mailbox
// correlates one concurrent control request without stealing stream events,
// approval requests or the response to an earlier operation.
type steering struct {
	mu      sync.Mutex
	wire    Wire
	message func(id, text string) object
	closed  bool
	seq     uint64
	id      string
	pending chan agent.Delivery
}

func (s *steering) publish(h agent.Hooks) {
	if h.Steering != nil {
		h.Steering(s.submit)
	}
}

func (s *steering) submit(ctx context.Context, _, text string) (agent.Delivery, error) {
	if err := ctx.Err(); err != nil {
		return agent.Rejected, err
	}
	s.mu.Lock()
	if s.closed || s.pending != nil {
		s.mu.Unlock()
		return agent.Rejected, errors.New("turn is finished or another steering request is pending")
	}
	s.seq++
	id := "hive-steer-" + strconv.FormatUint(s.seq, 10)
	result := make(chan agent.Delivery, 1)
	s.id, s.pending = id, result
	s.mu.Unlock()
	if err := s.wire.Send(s.message(id, text)); err != nil {
		s.close()
		return agent.Unknown, err
	}
	select {
	case delivery := <-result:
		return delivery, nil
	case <-ctx.Done():
		// Never retry an ambiguous write. A late reply must not acknowledge
		// another request even if the user supplies the same key.
		s.close()
		return agent.Unknown, ctx.Err()
	}
}

func (s *steering) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	if s.pending != nil {
		s.pending <- agent.Unknown
		s.pending = nil
	}
}

func (s *steering) resolve(id string, delivery agent.Delivery) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pending != nil && id == s.id {
		s.pending <- delivery
		s.pending = nil
	}
}

func (s *steering) codexReply(p packet, turn string) {
	var id string
	if p.Method != "" || json.Unmarshal(p.ID, &id) != nil {
		return
	}
	var ack struct{ TurnID string }
	delivery := agent.Unknown
	if p.Error != nil {
		delivery = agent.Rejected
	} else if json.Unmarshal(p.Result, &ack) == nil && ack.TurnID == turn {
		delivery = agent.Accepted
	}
	s.resolve(id, delivery)
}

func (s *steering) piReply(p piPacket) {
	delivery := agent.Unknown
	if p.Command == "steer" {
		switch {
		case !p.Success || p.Data.Disposition == "handled":
			delivery = agent.Rejected
		case p.Data.Disposition == "queued":
			delivery = agent.Queued
		}
	}
	s.resolve(p.ID, delivery)
}
