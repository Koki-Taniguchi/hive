package provider

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func resetAt(epoch *int64) *time.Time {
	if epoch == nil || *epoch < 0 || *epoch > 253402300799 {
		return nil
	}
	t := time.Unix(*epoch, 0).UTC()
	return &t
}
func validWindow(name string) bool {
	return strings.TrimSpace(name) != "" && len(name) <= 256 && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Snapshot only windows reported as exhausted during the failed attempt.
// Do not use cached account state or assume a single reset releases all
// quotas. A rejected window can lack a percentage, but still have a reset.
func (out *answer) limited(kind agent.LimitKind, rejected *agent.LimitWindow) error {
	stop := &agent.StopLimit{Kind: kind}
	if rejected != nil && validWindow(rejected.Name) {
		stop.Windows = append(stop.Windows, *rejected)
	}
	if kind == agent.RateLimit || kind == agent.UsageLimit {
		for _, v := range out.Usage.Limits {
			if v.UsedPercent < 100 {
				continue
			}
			if len(stop.Windows) > 0 && stop.Windows[0].Name == v.Name {
				if stop.Windows[0].ResetsAt == nil {
					stop.Windows[0].ResetsAt = v.ResetsAt
				}
				continue
			}
			stop.Windows = append(stop.Windows, agent.LimitWindow{Name: v.Name, ResetsAt: v.ResetsAt})
		}
	}
	out.Usage.Limit = stop
	return stop
}

type codexFailure struct{ CodexErrorInfo, Message json.RawMessage }

func (v codexFailure) kind() agent.LimitKind {
	var name string
	if json.Unmarshal(v.CodexErrorInfo, &name) == nil {
		switch name {
		case "usageLimitExceeded":
			return agent.UsageLimit
		case "rateLimitExceeded":
			return agent.RateLimit
		case "apiKeySpendLimitExceeded", "projectSpendLimitExceeded", "organizationSpendLimitExceeded", "gatewaySpendLimitExceeded":
			return agent.SpendLimit
		case "sessionBudgetExceeded":
			return agent.SessionBudget
		}
		return ""
	}
	var detail map[string]struct{ HTTPStatusCode int }
	if json.Unmarshal(v.CodexErrorInfo, &detail) == nil && len(detail) == 1 {
		for method, cause := range detail {
			switch method {
			case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
				if cause.HTTPStatusCode == 429 {
					return agent.RateLimit
				}
			}
		}
	}
	return ""
}

// An HTTP status means that the server was reached. Once its retries run out,
// codex reports a transport failure as "other" and only its own message tells
// it apart from an error event sent by the server.
func (v codexFailure) lost() bool {
	var name string
	if json.Unmarshal(v.CodexErrorInfo, &name) == nil {
		var text string
		_ = json.Unmarshal(v.Message, &text)
		cause, ok := strings.CutPrefix(text, "stream disconnected before completion: ")
		return name == "other" && ok && slices.ContainsFunc([]string{
			"error sending request", "Transport error: ", "idle timeout waiting for ", "stream closed before response.completed",
		}, func(known string) bool { return strings.HasPrefix(cause, known) })
	}
	var detail map[string]struct{ HTTPStatusCode *int }
	if json.Unmarshal(v.CodexErrorInfo, &detail) == nil && len(detail) == 1 {
		for method, cause := range detail {
			switch method {
			case "httpConnectionFailed", "responseStreamConnectionFailed", "responseStreamDisconnected", "responseTooManyFailedAttempts":
				return cause.HTTPStatusCode == nil
			}
		}
	}
	return false
}

// Pi has no error codes, but its own error field starts with a fixed phrase
// from the SDK or fetch when no response arrived. HTTP errors start with
// their status.
func piLost(raw json.RawMessage) bool {
	var text string
	_ = json.Unmarshal(raw, &text)
	for _, known := range []string{"Connection error.", "fetch failed", "terminated"} {
		if rest, ok := strings.CutPrefix(text, known); ok && (rest == "" || strings.HasPrefix(rest, ": ")) {
			return true
		}
	}
	return false
}

// Only inspect the provider's error field. Assistant replies and tool
// output can quote errors from unrelated requests.
func http429(raw json.RawMessage) bool {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		text = strings.TrimSpace(text)
		switch text {
		case "rate_limit_error", "rate_limit", "rateLimitExceeded":
			return true
		}
		for _, prefix := range []string{"HTTP error ", "HTTP ", "HTTP/1.1 ", "HTTP/2 "} {
			if rest, ok := strings.CutPrefix(text, prefix); ok {
				text = rest
				break
			}
		}
		return text == "429" || strings.HasPrefix(text, "429 ") || strings.HasPrefix(text, "429:")
	}
	var v map[string]json.RawMessage
	if json.Unmarshal(raw, &v) != nil {
		return false
	}
	for _, key := range []string{"code", "status", "statusCode", "httpStatusCode"} {
		if string(v[key]) == "429" {
			return true
		}
	}
	return false
}
