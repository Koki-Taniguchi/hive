// Package mcpconfig validates administrator-selected MCP servers. It never
// opens a file, reads a process environment or makes a network connection.
package mcpconfig

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const MaxServers = 32

type Catalog struct {
	Servers  map[string]Server            `json:"servers,omitempty"`
	Projects map[string]map[string]Server `json:"projects,omitempty"`
}

type Server struct {
	Enabled   *bool             `json:"enabled,omitempty"`
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	URL       string            `json:"url,omitempty"`
	BearerEnv string            `json:"bearer_env,omitempty"`
	OAuth     *OAuth            `json:"oauth,omitempty"`
}

type OAuth struct {
	ClientID  string   `json:"client_id,omitempty"`
	SecretEnv string   `json:"client_secret_env,omitempty"`
	Scopes    []string `json:"scopes,omitempty"`
}

func (s Server) Active() bool { return s.Enabled == nil || *s.Enabled }
func (s Server) Transport() string {
	if s.URL != "" {
		return "http"
	}
	if s.Command != "" {
		return "stdio"
	}
	return ""
}

var namePattern = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,47}$`)
var variable = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
var secretArg = regexp.MustCompile(`(?i)(password|passphrase|secret|api[-_]?key|access[-_]?key|authorization|bearer |token|-----BEGIN |://[^/]+@)`)

func ValidName(name string) bool { return name != "hive" && namePattern.MatchString(name) }
func clean(s string) bool {
	return len(s) <= 4096 && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func ValidURL(address string) bool {
	v, err := url.Parse(address)
	if err != nil || !clean(address) || v.Hostname() == "" || v.User != nil || v.RawQuery != "" || v.ForceQuery || strings.ContainsAny(address, "#\\$") {
		return false
	}
	return v.Scheme == "https" || v.Scheme == "http" && slices.Contains([]string{"127.0.0.1", "localhost", "::1"}, v.Hostname())
}

func (s Server) Validate() error {
	switch s.Transport() {
	case "http":
		return s.validateHTTP()
	case "stdio":
		return s.validateStdio()
	default:
		// A project may contain a disable marker for an inherited server.
		if !s.Active() && len(s.Env) == 0 && len(s.Args) == 0 && s.OAuth == nil && s.BearerEnv == "" {
			return nil
		}
		return errors.New("specify an MCP command or URL")
	}
}

func (s Server) validateHTTP() error {
	if s.Command != "" || len(s.Args) > 0 || len(s.Env) > 0 || !ValidURL(s.URL) {
		return errors.New("use an HTTPS MCP endpoint without credentials, query or fragment")
	}
	if s.BearerEnv != "" && (!variable.MatchString(s.BearerEnv) || s.OAuth != nil) {
		return errors.New("choose OAuth or a bearer token environment variable")
	}
	if s.OAuth != nil {
		return s.OAuth.validate()
	}
	return nil
}

func (o OAuth) validate() error {
	if !clean(o.ClientID) || o.SecretEnv != "" && (o.ClientID == "" || !variable.MatchString(o.SecretEnv)) || len(o.Scopes) > 32 {
		return errors.New("invalid OAuth client")
	}
	for _, scope := range o.Scopes {
		if !clean(scope) || scope == "" || strings.ContainsAny(scope, " \"\\") {
			return errors.New("invalid OAuth scope")
		}
	}
	return nil
}

func (s Server) validateStdio() error {
	if !clean(s.Command) || strings.HasPrefix(s.Command, "-") || !filepath.IsAbs(s.Command) && (filepath.Base(s.Command) != s.Command || strings.ContainsAny(s.Command, " $")) {
		return errors.New("use an executable name or an absolute path for stdio")
	}
	if s.BearerEnv != "" || s.OAuth != nil || len(s.Args) > 128 || len(s.Env) > 64 {
		return errors.New("invalid stdio parameters")
	}
	for _, a := range s.Args {
		if !clean(a) || secretArg.MatchString(a) || strings.Contains(a, "${") {
			return errors.New("use environment references for credentials, never command arguments")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.Env)) {
		v := s.Env[key]
		if !variable.MatchString(key) || !clean(v) {
			return errors.New("invalid MCP environment")
		}
		if _, err := expand(v, func(string) (string, bool) { return "value", true }); err != nil {
			return err
		}
	}
	return nil
}

func validProject(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && utf8.ValidString(path) && !strings.ContainsRune(path, 0)
}

func (c Catalog) Validate() error {
	for project, servers := range c.Projects {
		if !validProject(project) {
			return errors.New("invalid MCP project")
		}
		if err := validateServers(servers); err != nil {
			return err
		}
	}
	return validateServers(c.Servers)
}

func validateServers(servers map[string]Server) error {
	if len(servers) > MaxServers {
		return errors.New("too many MCP servers")
	}
	for name, s := range servers {
		if !ValidName(name) {
			return errors.New("invalid or reserved MCP server name")
		}
		if err := s.Validate(); err != nil {
			return fmt.Errorf("MCP %s: %w", name, err)
		}
	}
	return nil
}

func (c Catalog) Effective(project string) map[string]Server {
	out := map[string]Server{}
	maps.Copy(out, c.Servers)
	maps.Copy(out, c.Projects[project])
	return out
}

// Set applies an edit to one scope. A project may mask an inherited setting
// with a disable marker. Removing that marker restores inheritance.
func (c *Catalog) Set(scope, name, op string, v Server) error {
	if !ValidName(name) || scope != "" && !validProject(scope) {
		return errors.New("invalid MCP scope or reserved name")
	}
	servers := c.Servers
	if scope != "" {
		servers = c.Projects[scope]
	}
	prior, own := servers[name]
	switch op {
	case "add":
		if prior.Transport() != "" {
			return errors.New("server already exists in this scope")
		}
	case "remove":
		if !own {
			return errors.New("no server in this scope")
		}
		delete(servers, name)
		return nil
	case "disable", "enable":
		if prior.Transport() == "" && c.Servers[name].Transport() == "" {
			return errors.New("no such server")
		}
		on := op == "enable"
		if prior.Transport() == "" {
			if on {
				delete(servers, name)
				return nil
			}
			v = Server{Enabled: &on}
		} else {
			v = prior
			v.Enabled = &on
		}
	default:
		return errors.New("unknown MCP change")
	}
	if err := v.Validate(); err != nil {
		return err
	}
	if !own && len(servers) >= MaxServers {
		return errors.New("too many MCP servers")
	}
	if servers == nil {
		servers = map[string]Server{}
	}
	servers[name] = v
	if scope == "" {
		c.Servers = servers
	} else {
		if c.Projects == nil {
			c.Projects = map[string]map[string]Server{}
		}
		c.Projects[scope] = servers
	}
	return nil
}

// ID hashes public configuration only. No resolved credential is included.
func (s Server) ID(name string) string {
	s.Enabled = nil
	data, _ := json.Marshal(s)
	h := sha256.Sum256(append(append([]byte(name), 0), data...))
	return hex.EncodeToString(h[:])
}
