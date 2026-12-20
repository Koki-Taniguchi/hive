package remoteinfra

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/remote"
)

// HTTPClient invokes a remote hive environment over HTTP + Bearer token and
// implements host.Executor (RMT-01, RMT-04, RMT-08, RMT-09).
type HTTPClient struct {
	Routes     []remote.Route
	BaseURL    string
	Token      string
	Link       *remote.EnvLink // optional: enforces RMT-08/RMT-09 client-side as well as server-side
	HTTPClient *http.Client
	Now        func() time.Time
}

func (c *HTTPClient) httpClient() *http.Client {
	if c.HTTPClient != nil {
		return c.HTTPClient
	}
	return &http.Client{Timeout: 30 * time.Second}
}

func (c *HTTPClient) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().UTC()
}

func (c *HTTPClient) endpoint() (string, error) {
	if len(c.Routes) > 0 {
		if best, ok := remote.SelectBestRoute(c.Routes); ok && strings.TrimSpace(best.Address) != "" {
			return strings.TrimRight(strings.TrimSpace(best.Address), "/"), nil
		}
	}
	base := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if base == "" {
		return "", errors.New("remote client has no healthy route or base URL")
	}
	return base, nil
}

// ProbeRoutes measures RTT against GET /api/v1/health for each configured route (RMT-04).
func (c *HTTPClient) ProbeRoutes(ctx context.Context) []remote.Route {
	out := make([]remote.Route, len(c.Routes))
	client := c.httpClient()
	for i, r := range c.Routes {
		r.LastChecked = c.now()
		start := time.Now()
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(r.Address, "/")+"/api/v1/health", nil)
		if err != nil {
			r.Healthy = false
			out[i] = r
			continue
		}
		resp, err := client.Do(req)
		if err != nil {
			r.Healthy = false
			out[i] = r
			continue
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		r.Healthy = resp.StatusCode == http.StatusOK
		if r.Healthy {
			r.RTT = time.Since(start)
			if r.RTT <= 0 {
				r.RTT = time.Microsecond
			}
		}
		out[i] = r
	}
	c.Routes = out
	return out
}

// Health queries GET /api/v1/health on the selected remote endpoint.
func (c *HTTPClient) Health(ctx context.Context) (HealthInfo, error) {
	base, err := c.endpoint()
	if err != nil {
		return HealthInfo{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/health", nil)
	if err != nil {
		return HealthInfo{}, err
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return HealthInfo{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return HealthInfo{}, fmt.Errorf("remote health HTTP %d", resp.StatusCode)
	}
	var info HealthInfo
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&info); err != nil {
		return HealthInfo{}, err
	}
	return info, nil
}

// ExchangePairing exchanges a one-time pairing code at POST /api/v1/pair/exchange.
func (c *HTTPClient) ExchangePairing(ctx context.Context, code, label string) (PairExchangeResponse, error) {
	base, err := c.endpoint()
	if err != nil {
		return PairExchangeResponse{}, err
	}
	body, _ := json.Marshal(pairExchangeRequest{Code: code, Label: label})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/pair/exchange", bytes.NewReader(body))
	if err != nil {
		return PairExchangeResponse{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return PairExchangeResponse{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		var errBody map[string]string
		_ = json.NewDecoder(io.LimitReader(resp.Body, 8<<10)).Decode(&errBody)
		if msg := errBody["error"]; msg != "" {
			return PairExchangeResponse{}, errors.New(msg)
		}
		return PairExchangeResponse{}, fmt.Errorf("pair exchange HTTP %d", resp.StatusCode)
	}
	var out PairExchangeResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&out); err != nil {
		return PairExchangeResponse{}, err
	}
	return out, nil
}

// Call executes one host.Request on the remote environment over POST /api/v1/rpc.
func (c *HTTPClient) Call(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
	if c.Link != nil {
		if !c.Link.Active(c.now()) {
			return host.Response{}, remote.ErrExpired
		}
		if !c.Link.AllowsOp(string(q.Op)) {
			return host.Response{}, remote.ErrScopeDenied
		}
		if q.Op == host.Send || q.Op == host.Enqueue || q.Op == host.Steer || q.Op == host.Compare {
			capped, err := remote.CapPermission(c.Link.Level, q.Submit.Permission)
			if err != nil {
				return host.Response{}, err
			}
			q.Submit.Permission = capped
		}
	}
	base, err := c.endpoint()
	if err != nil {
		return host.Response{}, err
	}
	payload, err := json.Marshal(q)
	if err != nil {
		return host.Response{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/v1/rpc", bytes.NewReader(payload))
	if err != nil {
		return host.Response{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if strings.TrimSpace(c.Token) != "" {
		req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(c.Token))
	}
	resp, err := c.httpClient().Do(req)
	if err != nil {
		return host.Response{}, err
	}
	defer resp.Body.Close()
	var env rpcResponse
	if err := json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(&env); err != nil {
		return host.Response{}, fmt.Errorf("decode remote RPC response (HTTP %d): %w", resp.StatusCode, err)
	}
	if env.Error != "" {
		return host.Response{}, errors.New(env.Error)
	}
	if resp.StatusCode != http.StatusOK {
		return host.Response{}, fmt.Errorf("remote RPC HTTP %d", resp.StatusCode)
	}
	return env.Result, nil
}
