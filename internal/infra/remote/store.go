// Package remoteinfra persists remote access credentials (pairings, scoped
// sessions, environment links with NFR-06 separated secrets) and serves the
// authenticated HTTP RPC and external-agent MCP endpoints (RMT-01..RMT-13).
package remoteinfra

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/remote"
)

const (
	remoteConfigFile  = "remote_config.json"
	remoteSecretsFile = "remote_secrets.json"
)

var ErrNotFound = errors.New("not found")

type configDocument struct {
	Version         int              `json:"version"`
	EnvironmentName string           `json:"environment_name,omitempty"`
	ListenAddr      string           `json:"listen_addr,omitempty"`
	PublicURL       string           `json:"public_url,omitempty"`
	Pairings        []remote.Pairing `json:"pairings,omitempty"`
	Sessions        []remote.Session `json:"sessions,omitempty"`
	Links           []remote.EnvLink `json:"links,omitempty"`
}

type secretsDocument struct {
	Version int               `json:"version"`
	Secrets map[string]string `json:"secrets,omitempty"`
}

// Store persists remote environment config and separated 0600 secrets under
// <HIVE_HOME>/userdata/ (NFR-06).
type Store struct {
	store private.Store
}

func NewStore(home string) Store {
	return Store{store: private.Store{Dir: filepath.Join(home, "userdata")}}
}

func (s Store) readDoc() (configDocument, error) {
	var doc configDocument
	err := s.store.Read(remoteConfigFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return configDocument{Version: 1}, nil
	}
	return doc, err
}

func (s Store) readSecrets() (map[string]string, error) {
	var doc secretsDocument
	err := s.store.Read(remoteSecretsFile, &doc)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]string{}, nil
	}
	if err != nil {
		return nil, err
	}
	if doc.Secrets == nil {
		return map[string]string{}, nil
	}
	return doc.Secrets, nil
}

func (s Store) setSecret(ctx context.Context, id, value string) error {
	return s.store.Locked(ctx, remoteSecretsFile, func(d private.Document) error {
		var doc secretsDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		if doc.Secrets == nil {
			doc.Secrets = map[string]string{}
		}
		if value == "" {
			delete(doc.Secrets, id)
		} else {
			doc.Secrets[id] = value
		}
		return d.Write(doc)
	})
}

func (s Store) EnvironmentName() (string, error) {
	doc, err := s.readDoc()
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(doc.EnvironmentName) != "" {
		return doc.EnvironmentName, nil
	}
	host, _ := os.Hostname()
	if host == "" {
		return "local", nil
	}
	return host, nil
}

func (s Store) SetEnvironmentName(ctx context.Context, name string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("environment name is required")
	}
	return s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		doc.EnvironmentName = name
		return d.Write(doc)
	})
}

func (s Store) Endpoints() (listenAddr, publicURL string, err error) {
	doc, err := s.readDoc()
	if err != nil {
		return "", "", err
	}
	return doc.ListenAddr, doc.PublicURL, nil
}

func (s Store) SetEndpoints(ctx context.Context, listenAddr, publicURL string) error {
	return s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		if strings.TrimSpace(listenAddr) != "" {
			doc.ListenAddr = strings.TrimSpace(listenAddr)
		}
		if strings.TrimSpace(publicURL) != "" {
			doc.PublicURL = strings.TrimRight(strings.TrimSpace(publicURL), "/")
		}
		return d.Write(doc)
	})
}

// CreatePairing generates a single-use pairing code, storing only its SHA-256 hash.
func (s Store) CreatePairing(ctx context.Context, label string, level remote.AccessLevel, scopes []remote.Scope, ttl time.Duration, now time.Time) (remote.Pairing, string, error) {
	if level == "" {
		level = remote.LevelStandard
	}
	if level == remote.LevelStandard && len(scopes) == 0 {
		scopes = []remote.Scope{remote.ScopeRead, remote.ScopeWrite}
	}
	if ttl <= 0 {
		ttl = remote.DefaultPairingTTL
	}
	rawCode := randomCode()
	p := remote.Pairing{
		ID:        randomID("pair"),
		Label:     strings.TrimSpace(label),
		CodeHash:  remote.HashSecret(rawCode),
		Level:     level,
		Scopes:    slices.Clone(scopes),
		CreatedAt: now,
		ExpiresAt: now.Add(ttl),
	}
	if p.Label == "" {
		p.Label = p.ID
	}
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		doc.Pairings = append(doc.Pairings, p)
		return d.Write(doc)
	})
	return p, rawCode, err
}

func (s Store) ListPairings() ([]remote.Pairing, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	return slices.Clone(doc.Pairings), nil
}

func (s Store) RevokePairing(ctx context.Context, id string, now time.Time) (bool, error) {
	revoked := false
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, p := range doc.Pairings {
			if p.ID == id {
				doc.Pairings[i].RevokedAt = now
				revoked = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return revoked, err
}

// ExchangePairing atomically consumes a one-time pairing code and issues a new
// bearer session token (returning the raw token once to the caller).
func (s Store) ExchangePairing(ctx context.Context, rawCode, clientLabel string, now time.Time) (remote.Session, string, error) {
	rawToken := "hv_" + randomHex(24)
	var issued remote.Session
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return remote.ErrInvalidCredential
			}
			return err
		}
		idx, used, err := remote.ExchangePairing(doc.Pairings, rawCode, now)
		if err != nil {
			return err
		}
		doc.Pairings[idx] = used
		label := strings.TrimSpace(clientLabel)
		if label == "" {
			label = used.Label
		}
		issued = remote.Session{
			ID:         randomID("sess"),
			Label:      label,
			TokenHash:  remote.HashSecret(rawToken),
			Level:      used.Level,
			Scopes:     slices.Clone(used.Scopes),
			CreatedAt:  now,
			LastUsedAt: now,
		}
		doc.Sessions = append(doc.Sessions, issued)
		return d.Write(doc)
	})
	return issued, rawToken, err
}

// CreateSession issues a scoped API token directly (RMT-11).
func (s Store) CreateSession(ctx context.Context, label string, level remote.AccessLevel, scopes []remote.Scope, now time.Time) (remote.Session, string, error) {
	if level == "" {
		level = remote.LevelStandard
	}
	if level == remote.LevelStandard && len(scopes) == 0 {
		scopes = []remote.Scope{remote.ScopeRead}
	}
	rawToken := "hv_" + randomHex(24)
	sess := remote.Session{
		ID:         randomID("sess"),
		Label:      strings.TrimSpace(label),
		TokenHash:  remote.HashSecret(rawToken),
		Level:      level,
		Scopes:     slices.Clone(scopes),
		CreatedAt:  now,
		LastUsedAt: now,
	}
	if sess.Label == "" {
		sess.Label = sess.ID
	}
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		doc.Sessions = append(doc.Sessions, sess)
		return d.Write(doc)
	})
	return sess, rawToken, err
}

func (s Store) ListSessions() ([]remote.Session, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	return slices.Clone(doc.Sessions), nil
}

func (s Store) RevokeSession(ctx context.Context, id string, now time.Time) (bool, error) {
	revoked := false
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, sess := range doc.Sessions {
			if sess.ID == id {
				doc.Sessions[i].RevokedAt = now
				revoked = true
				return d.Write(doc)
			}
		}
		return nil
	})
	return revoked, err
}

// VerifyToken checks a bearer token for required scope, enforces 30-day idle
// expiry, and updates LastUsedAt cleanly.
func (s Store) VerifyToken(ctx context.Context, rawToken string, required remote.Scope, now time.Time) (remote.Session, error) {
	var verified remote.Session
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return remote.ErrInvalidCredential
			}
			return err
		}
		idx, updated, err := remote.VerifySession(doc.Sessions, rawToken, required, now)
		if err != nil {
			return err
		}
		doc.Sessions[idx] = updated
		verified = updated
		return d.Write(doc)
	})
	return verified, err
}

// AddLink stores a one-way environment link with its bearer token isolated in
// userdata/remote_secrets.json (RMT-08, NFR-06).
func (s Store) AddLink(ctx context.Context, name, targetURL, rawToken string, level remote.AccessLevel, now time.Time) (remote.EnvLink, error) {
	if level == "" {
		level = remote.LevelReadOnly
	}
	linkID := randomID("lnk")
	secretID := "link_" + linkID
	link := remote.EnvLink{
		ID:         linkID,
		Name:       strings.TrimSpace(name),
		TargetURL:  strings.TrimRight(strings.TrimSpace(targetURL), "/"),
		SecretID:   secretID,
		Level:      level,
		CreatedAt:  now,
		LastUsedAt: now,
	}
	if err := link.Validate(); err != nil {
		return remote.EnvLink{}, err
	}
	if strings.TrimSpace(rawToken) == "" {
		return remote.EnvLink{}, errors.New("remote: link token is required")
	}
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		doc.Version = 1
		for _, existing := range doc.Links {
			if existing.Name == link.Name && existing.RevokedAt.IsZero() {
				return fmt.Errorf("environment link %q already exists", link.Name)
			}
		}
		doc.Links = append(doc.Links, link)
		return d.Write(doc)
	})
	if err != nil {
		return remote.EnvLink{}, err
	}
	if err := s.setSecret(ctx, secretID, strings.TrimSpace(rawToken)); err != nil {
		return remote.EnvLink{}, err
	}
	return link, nil
}

func (s Store) ListLinks() ([]remote.EnvLink, error) {
	doc, err := s.readDoc()
	if err != nil {
		return nil, err
	}
	return slices.Clone(doc.Links), nil
}

// matchesLink lets a new link take over the name of a revoked one.
func matchesLink(l remote.EnvLink, idOrName string) bool {
	return l.ID == idOrName || l.Name == idOrName && l.RevokedAt.IsZero()
}

func (s Store) GetLink(idOrName string) (remote.EnvLink, string, bool, error) {
	doc, err := s.readDoc()
	if err != nil {
		return remote.EnvLink{}, "", false, err
	}
	secrets, err := s.readSecrets()
	if err != nil {
		return remote.EnvLink{}, "", false, err
	}
	for _, l := range doc.Links {
		if matchesLink(l, idOrName) {
			return l, secrets[l.SecretID], true, nil
		}
	}
	return remote.EnvLink{}, "", false, nil
}

func (s Store) RevokeLink(ctx context.Context, idOrName string, now time.Time) (bool, error) {
	revoked := false
	secretID := ""
	err := s.store.Locked(ctx, remoteConfigFile, func(d private.Document) error {
		var doc configDocument
		if err := d.Read(&doc); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		for i, l := range doc.Links {
			if matchesLink(l, idOrName) {
				doc.Links[i].RevokedAt = now
				secretID = l.SecretID
				revoked = true
				return d.Write(doc)
			}
		}
		return nil
	})
	if err == nil && revoked && secretID != "" {
		_ = s.setSecret(ctx, secretID, "")
	}
	return revoked, err
}

func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func randomID(prefix string) string {
	return prefix + "_" + randomHex(8)
}

func randomCode() string {
	raw := strings.ToUpper(randomHex(6))
	return raw[:4] + "-" + raw[4:8] + "-" + raw[8:12]
}
