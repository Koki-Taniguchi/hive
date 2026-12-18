package provider

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

// Account probes always use the profile home. No project, prompt, session
// ID, approval handler or tool grant can enter this launch.
func (a adapter) probeLaunch() (Launch, error) {
	cfg := Launch{Binary: a.binary, Env: slices.Clone(a.env)}
	for _, v := range a.env {
		if home, ok := strings.CutPrefix(v, "HOME="); ok && filepath.IsAbs(home) {
			cfg.Dir = home
		}
	}
	if cfg.Dir == "" {
		return Launch{}, errors.New("account checks require an absolute HOME")
	}
	switch a.binary {
	case "codex":
		cfg.Args = codexArgs(agent.Request{Ephemeral: true})
	case "claude":
		cfg.Args = append(claudeArgs(agent.Request{Ephemeral: true}), "--strict-mcp-config", "--setting-sources", "", "--settings", `{"disableAllHooks":true}`)
		cfg.Env = append(claudeTemporaryEnv(cfg.Env), "CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1")
	}
	return cfg, nil
}

func (a adapter) readLimits(ctx context.Context) (agent.Allowance, error) {
	var out agent.Allowance
	cfg, err := a.probeLaunch()
	if err != nil {
		return out, err
	}
	var read func(Wire, *agent.Allowance) error
	switch a.binary {
	case "codex":
		read = codexQuota
	case "claude":
		read = claudeQuota
	case "agy":
		cfg.Args = []string{"usage", "--json"}
		cfg.SingleDocument = true
		read = agyQuota
	default:
		return out, errors.New("no limit reader")
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if err := a.transport.Exchange(ctx, cfg, func(w Wire) error { return read(w, &out) }); err != nil {
		return agent.Allowance{}, err
	}
	return out, nil
}

func codexQuota(w Wire, out *agent.Allowance) error {
	var u agent.Usage
	var data struct {
		RateLimits            codexLimits
		RateLimitsByLimitID   map[string]codexLimits
		OrdinaryUsageAllowed  *bool
		RateLimitResetCredits *struct{ AvailableCount *int64 }
	}
	c := rpc{w: w}
	if err := initializeCodex(&c, false); err != nil {
		return err
	}
	if err := c.call("account/rateLimits/read", object{"excludeResetCreditDetails": true}, &data); err != nil {
		return err
	}
	// rateLimits is the legacy projection of the main bucket. Do not
	// display it twice when rateLimitsByLimitId is also present.
	for _, id := range slices.Sorted(maps.Keys(data.RateLimitsByLimitID)) {
		v := data.RateLimitsByLimitID[id]
		if v.LimitID == "" {
			v.LimitID = id
		}
		v.merge(&u)
	}
	// Some installations omit the primary ID from a partial bucket map.
	if len(u.Limits) == 0 {
		data.RateLimits.merge(&u)
	} else if data.RateLimits.LimitID != "" {
		var legacy agent.Usage
		data.RateLimits.merge(&legacy)
		for _, q := range legacy.Limits {
			if len(u.Limits) < 128 && !slices.ContainsFunc(u.Limits, func(v agent.Quota) bool { return v.Name == q.Name }) {
				u.Limits = append(u.Limits, q)
			}
		}
	}
	out.Windows = u.Limits
	out.Allowed = data.OrdinaryUsageAllowed
	if v := data.RateLimitResetCredits; v != nil && v.AvailableCount != nil && *v.AvailableCount >= 0 {
		out.Resets = v.AvailableCount
	}
	return nil
}

func parseReset(v string) *int64 {
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return nil
	}
	n := t.Unix()
	return &n
}

func claudeProbe(w Wire, id, method string, u *agent.Usage) (claudeEnvelope, error) {
	req := object{"subtype": method}
	if id == "init" {
		req["hooks"] = nil
	}
	if err := w.Send(object{"type": "control_request", "request_id": id, "request": req}); err != nil {
		return claudeEnvelope{}, err
	}
	for {
		var m claudeEnvelope
		if err := w.Receive(&m); err != nil {
			return claudeEnvelope{}, err
		}
		switch m.Type {
		case "rate_limit_event":
			m.mergeQuota(u)
		case "control_request":
			return claudeEnvelope{}, errors.New("unexpected request during Claude account check")
		}
		if m.Type != "control_response" || m.Response.RequestID != id {
			continue
		}
		if m.Response.Subtype != "success" {
			return claudeEnvelope{}, errors.New("Claude account check failed")
		}
		return m, nil
	}
}

func claudeQuota(w Wire, out *agent.Allowance) error {
	var u agent.Usage
	if _, err := claudeProbe(w, "init", "initialize", &u); err != nil {
		return err
	}
	m, err := claudeProbe(w, "usage", "get_usage", &u)
	if err != nil {
		return err
	}
	if err := mergeClaudeQuota(m, &u); err != nil {
		return err
	}
	out.Windows = u.Limits
	return nil
}

func mergeClaudeQuota(m claudeEnvelope, u *agent.Usage) error {
	var data struct {
		Available *bool                      `json:"rate_limits_available"`
		Limits    map[string]json.RawMessage `json:"rate_limits"`
	}
	if err := decode(m.Response.Payload, &data); err != nil {
		return err
	}
	if data.Available != nil && !*data.Available {
		return nil
	}
	// get_usage reports percentages. Stream events use fractions.
	for _, k := range slices.Sorted(maps.Keys(data.Limits)) {
		if k != "five_hour" && k != "seven_day" && !strings.HasPrefix(k, "seven_day_") {
			continue
		}
		var v struct {
			Utilization *float64
			Resets      string `json:"resets_at"`
		}
		if decode(data.Limits[k], &v) == nil && v.Utilization != nil {
			addQuota(u, k, *v.Utilization, parseReset(v.Resets))
		}
	}
	return nil
}

func agyQuota(w Wire, out *agent.Allowance) error {
	var msg struct {
		Status  string
		Command struct {
			Name string
			Data struct {
				Groups []struct {
					Buckets []struct {
						ID        string
						Remaining *float64 `json:"remaining_fraction"`
						Reset     string   `json:"reset_time"`
					}
				}
			}
		}
	}
	if err := w.Receive(&msg); err != nil {
		return err
	}
	if msg.Status != "SUCCESS" || msg.Command.Name != "usage" {
		return errors.New("unexpected agy usage response")
	}
	var u agent.Usage
	for _, group := range msg.Command.Data.Groups {
		for _, b := range group.Buckets {
			if b.Remaining != nil && *b.Remaining >= 0 {
				left := *b.Remaining * 100
				addQuota(&u, b.ID, 100-left, parseReset(b.Reset))
			}
		}
	}
	out.Windows = u.Limits
	return nil
}
