// Package mcpauth is the OAuth client for explicitly registered MCP services.
// Credentials are scoped to one configuration, never to the model using it.
package mcpauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

var (
	ErrMetadata     = errors.New("invalid or unavailable MCP authorization metadata")
	ErrLogin        = errors.New("MCP login required")
	ErrCallback     = errors.New("invalid or rejected OAuth callback")
	ErrRegistration = errors.New("MCP client registration failed, configure a client ID")
	ErrToken        = errors.New("MCP authorization failed")
)

const maxResponse = 512 << 10

// Discovery is untrusted. Check every resolved address immediately before
// connect, not just the host spelling or an earlier DNS lookup.
func allowedIP(ip netip.Addr) bool {
	ip = ip.Unmap()
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLinkLocalUnicast() && ip.Zone() == "" &&
		!netip.MustParsePrefix("100.64.0.0/10").Contains(ip) &&
		!netip.MustParsePrefix("198.18.0.0/15").Contains(ip) &&
		!netip.MustParsePrefix("0.0.0.0/8").Contains(ip) &&
		!netip.MustParsePrefix("240.0.0.0/4").Contains(ip)
}

func safeDial(loopback bool, addr string) error {
	ap, err := netip.ParseAddrPort(addr)
	if err != nil || loopback != ap.Addr().IsLoopback() || !loopback && !allowedIP(ap.Addr()) {
		return ErrMetadata
	}
	return nil
}

func location(raw, resource string) (local bool, err error) {
	if !mcpconfig.ValidURL(raw) {
		return false, ErrMetadata
	}
	u, _ := url.Parse(raw)
	host := strings.ToLower(strings.TrimSuffix(u.Hostname(), "."))
	ip, ipErr := netip.ParseAddr(host)
	if host == "localhost" || ip.IsLoopback() {
		base, err := url.Parse(resource)
		if err != nil || u.Scheme != base.Scheme || u.Host != base.Host {
			return false, ErrMetadata
		}
		return true, nil
	}
	if ipErr == nil && !allowedIP(ip) || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".local") || !strings.ContainsAny(host, ".:") {
		return false, ErrMetadata
	}
	return false, nil
}

func (a Account) client(local bool) *http.Client {
	tr := a.Transport
	if tr == nil {
		dialer := &net.Dialer{Timeout: 10 * time.Second, ControlContext: func(_ context.Context, _, address string, _ syscall.RawConn) error {
			return safeDial(local, address)
		}}
		tr = &http.Transport{DialContext: dialer.DialContext, TLSHandshakeTimeout: 10 * time.Second, DisableKeepAlives: true, MaxResponseHeaderBytes: 64 << 10}
	}
	return &http.Client{Transport: tr, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

type submission struct {
	kind                 string
	data                 []byte
	basicID, basicSecret string
}

func (a Account) send(ctx context.Context, address string, post *submission) (*http.Response, error) {
	local, err := location(address, a.Server.Spec.URL)
	if err != nil {
		return nil, err
	}
	method := http.MethodGet
	var body io.Reader
	if post != nil {
		method = http.MethodPost
		body = bytes.NewReader(post.data)
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, ErrMetadata
	}
	req.Header.Set("Accept", "application/json")
	if post != nil {
		req.Header.Set("Content-Type", post.kind)
		if post.basicID != "" {
			req.SetBasicAuth(url.QueryEscape(post.basicID), url.QueryEscape(post.basicSecret))
		}
	}
	res, err := a.client(local).Do(req)
	if err != nil {
		return nil, ErrMetadata
	}
	return res, nil
}

func (a Account) fetch(ctx context.Context, address string, post *submission, dst any) error {
	res, err := a.send(ctx, address, post)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK && !(post != nil && res.StatusCode == http.StatusCreated) {
		return ErrMetadata
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, maxResponse+1))
	if err != nil || len(data) > maxResponse || json.Unmarshal(data, dst) != nil {
		return ErrMetadata
	}
	return nil
}
