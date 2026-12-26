// Package webhook turns external HTTP deliveries into agent prompts (CFG-10).
// Payloads are untrusted (NFR-08): their values reach a prompt only through
// SanitizeValue and never act as commands, skills or mentions. Everything here
// is a value or in-memory state. The server owns HTTP, persistence, locking
// and dispatch.
package webhook

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	MinCoalesceSeconds     = 10
	MaxCoalesceSeconds     = 3600
	DefaultRateLimitPerMin = 60
	DedupWindow            = 7 * 24 * time.Hour
	MaxDedupEntries        = 2000 // keeps the state file small
)

// TargetKind matches the three destinations of a scheduled task (CFG-09).
type TargetKind string

const (
	TargetNewThread    TargetKind = "new_thread"
	TargetReuseThread  TargetKind = "reuse_thread"
	TargetFreshSession TargetKind = "fresh_session"
)

type FilterOp string

const (
	OpExists    FilterOp = "exists"
	OpEquals    FilterOp = "equals"
	OpNotEquals FilterOp = "not_equals"
	OpContains  FilterOp = "contains"
	OpPrefix    FilterOp = "prefix"
)

// Filter tests one payload path. The path "event" tests the event type.
type Filter struct {
	Path  string
	Op    FilterOp
	Value string
}

// Hook is a webhook trigger. CoalesceSeconds of zero dispatches every
// delivery alone. RateLimitPerMin of zero means DefaultRateLimitPerMin.
type Hook struct {
	ID              string
	Name            string
	Project         string
	Secret          string
	PromptTemplate  string
	Provider        string
	Model           string
	Effort          string
	Mode            string
	ThreadID        string
	TargetKind      TargetKind
	Enabled         bool
	Filters         []Filter
	CoalesceSeconds int
	RateLimitPerMin int
	Created         time.Time
	Updated         time.Time
}

func (h Hook) Validate() error {
	for _, field := range []struct{ name, value string }{
		{"ID", h.ID}, {"name", h.Name}, {"project", h.Project}, {"prompt template", h.PromptTemplate},
	} {
		if strings.TrimSpace(field.value) == "" {
			return fmt.Errorf("webhook %s is required", field.name)
		}
	}
	switch h.TargetKind {
	case TargetNewThread, TargetReuseThread, TargetFreshSession:
	default:
		return fmt.Errorf("unknown webhook target %q (valid: new_thread, reuse_thread, fresh_session)", h.TargetKind)
	}
	if h.CoalesceSeconds != 0 && (h.CoalesceSeconds < MinCoalesceSeconds || h.CoalesceSeconds > MaxCoalesceSeconds) {
		return errors.New("coalesce window must be 0 or 10 to 3600 seconds")
	}
	if h.RateLimitPerMin < 0 {
		return errors.New("webhook rate limit must be 0 (default 60) or more requests per minute")
	}
	for i, f := range h.Filters {
		if strings.TrimSpace(f.Path) == "" {
			return fmt.Errorf("filter %d: path is required", i+1)
		}
		switch f.Op {
		case OpExists, OpEquals, OpNotEquals, OpContains, OpPrefix:
		default:
			return fmt.Errorf("filter %d: unknown operator %q (valid: exists, equals, not_equals, contains, prefix)", i+1, f.Op)
		}
	}
	return nil
}

// IncomingEvent is one HTTP delivery before verification.
type IncomingEvent struct {
	DeliveryID string
	EventType  string
	Signature  string
	Headers    map[string]string
	Body       []byte
	ReceivedAt time.Time
}

type DeliveryStatus string

const (
	StatusQueued           DeliveryStatus = "queued"
	StatusCoalesced        DeliveryStatus = "coalesced"
	StatusDispatched       DeliveryStatus = "dispatched"
	StatusFiltered         DeliveryStatus = "filtered"
	StatusDuplicate        DeliveryStatus = "duplicate"
	StatusRateLimited      DeliveryStatus = "rate_limited"
	StatusInvalidSignature DeliveryStatus = "invalid_signature"
	StatusFailed           DeliveryStatus = "failed"
)

// DeliveryRecord is one entry of the delivery log.
type DeliveryRecord struct {
	ID             string
	HookID         string
	DeliveryID     string
	EventType      string
	Status         DeliveryStatus
	Reason         string
	ThreadID       string
	ReceivedAt     time.Time
	DispatchedAt   time.Time
	PayloadSummary string
}
