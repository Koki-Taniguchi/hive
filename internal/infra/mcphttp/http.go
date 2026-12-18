package mcphttp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"time"
)

type Endpoint struct {
	URL       string
	Transport http.RoundTripper
	Token     func(context.Context) (string, error)
}

// Redirects could replay both authorization and tool arguments against
// another endpoint. The owner configures a single final URL.
func (e Endpoint) request(ctx context.Context, headers http.Header, body []byte) (*http.Response, string, error) {
	method := http.MethodPost
	if body == nil {
		method = http.MethodDelete
	}
	req, err := http.NewRequestWithContext(ctx, method, e.URL, bytes.NewReader(body))
	if err != nil {
		return nil, "", ErrProtocol
	}
	req.Header = headers
	req.Header.Set("Accept", "application/json, text/event-stream")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	var token string
	if e.Token != nil {
		token, err = e.Token(ctx)
		if err != nil || token == "" {
			return nil, "", ErrAuth
		}
		req.Header.Set("Authorization", "Bearer "+token)
	}
	c := http.Client{Transport: e.Transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return nil, "", ErrRemote
	}
	return res, token, nil
}

type session struct{ id, version string }

func (s session) headers() http.Header {
	h := make(http.Header)
	if s.id != "" {
		h.Set("Mcp-Session-Id", s.id)
	}
	if s.version != "" {
		h.Set("Mcp-Protocol-Version", s.version)
	}
	return h
}

func (e Endpoint) close(ctx context.Context, s session) {
	if s.id == "" {
		return
	}
	end, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if res, _, err := e.request(end, s.headers(), nil); err == nil {
		res.Body.Close()
	}
}

func (b *bridge) exchange(ctx context.Context, s session, q envelope, body []byte) (session, error) {
	h := s.headers()
	if err := q.headers(h); err != nil {
		return s, err
	}
	res, token, err := b.endpoint.request(ctx, h, body)
	if err != nil {
		return s, err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusForbidden, http.StatusUnauthorized:
		return s, ErrAuth
	case http.StatusAccepted:
		if !q.request() {
			return s, nil
		}
		return s, ErrProtocol
	case http.StatusOK, http.StatusBadRequest:
	default:
		return s, ErrRemote
	}
	if !q.request() {
		return s, ErrProtocol
	}
	kind, _, err := mime.ParseMediaType(res.Header.Get("Content-Type"))
	if err != nil {
		return s, ErrProtocol
	}
	deliver := func(data []byte) (bool, error) {
		m, err := parse(data)
		if err != nil || len(token) > 7 && bytes.Contains(data, []byte(token)) {
			return false, ErrProtocol
		}
		done := m.Method == ""
		if done && key(m.ID) != key(q.ID) || !done && (kind != "text/event-stream" || q.Params.Meta.Version != "" && m.ID != nil) || res.StatusCode == 400 && m.Error == nil {
			return false, ErrProtocol
		}
		if q.Method == "initialize" && done && m.Error == nil {
			var result struct{ ProtocolVersion string }
			sid := res.Header.Get("Mcp-Session-Id")
			if json.Unmarshal(m.Result, &result) != nil || !visible(result.ProtocolVersion) || sid != "" && !visible(sid) || len(res.Header.Values("Mcp-Session-Id")) > 1 {
				return false, ErrProtocol
			}
			s = session{id: sid, version: result.ProtocolVersion}
		}
		return done, b.write(data)
	}
	switch kind {
	case "text/event-stream":
		err = events(res.Body, deliver)
	case "application/json":
		data, readErr := io.ReadAll(io.LimitReader(res.Body, limit+1))
		if readErr != nil {
			return s, ErrRemote
		}
		_, err = deliver(data)
	default:
		err = ErrProtocol
	}
	return s, err
}
