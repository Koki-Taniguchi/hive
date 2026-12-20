// Package acpclient holds the pure decisions of the generic ACP client
// (ACP-01..ACP-08): agent registry entries, install paths, checksums,
// protocol negotiation, and approval answers. It never branches on an agent
// ID (ACP-04); a missing feature is read from the agent's Capabilities.
package acpclient

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
)

const (
	SourceRegistry = "registry"
	SourceCustom   = "custom"
)

var (
	ErrInvalidAgent       = errors.New("invalid ACP agent")
	ErrInvalidInstallPath = errors.New("invalid ACP install path")
	ErrChecksumMismatch   = errors.New("ACP agent checksum mismatch")
)

// AgentSpec is an agent added from the ACP Registry or a local command
// (ACP-01). Command and Args are passed to the process as is, never through
// a shell.
type AgentSpec struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Command    string   `json:"command"`
	Args       []string `json:"args,omitempty"`
	Version    string   `json:"version,omitempty"`
	SHA256     string   `json:"sha256,omitempty"`
	InstallDir string   `json:"install_dir,omitempty"`
	Source     string   `json:"source"`
	Builtin    bool     `json:"builtin,omitempty"`
}

type ProtocolVersion string

const (
	ProtocolV2Preview ProtocolVersion = "v2-preview"
	ProtocolV1        ProtocolVersion = "v1"
)

// Capabilities is what an agent declares about itself. Models, commands and
// skills come only from here (ACP-06).
type Capabilities struct {
	Protocol       ProtocolVersion `json:"protocol"`
	Models         []string        `json:"models,omitempty"`
	Commands       []string        `json:"commands,omitempty"`
	Skills         []string        `json:"skills,omitempty"`
	SupportsResume bool            `json:"supports_resume,omitempty"`
	SupportsRewind bool            `json:"supports_rewind,omitempty"`
}

// BuiltinRegistry returns a fresh copy of the ACP Registry agents hive
// offers without a download of the registry index. The commands are the
// launch commands listed on agentclientprotocol.com.
func BuiltinRegistry() []AgentSpec {
	return []AgentSpec{
		{ID: "gemini-acp", Name: "Gemini CLI", Command: "gemini", Args: []string{"--acp"}, Source: SourceRegistry, Builtin: true},
		{ID: "kiro", Name: "Kiro CLI", Command: "kiro-cli", Args: []string{"acp"}, Source: SourceRegistry, Builtin: true},
		{ID: "opencode", Name: "OpenCode", Command: "opencode", Args: []string{"acp"}, Source: SourceRegistry, Builtin: true},
	}
}

// shellMeta are characters a shell would split on, expand, or quote. Command
// names one executable, so any of them means a command line was pasted where
// separate Args were expected.
const shellMeta = " |&;<>()$`\\\"'*?[]{}~#!"

// Validate checks an agent before it is saved or launched.
func (a AgentSpec) Validate() error {
	if !validID(a.ID) {
		return fmt.Errorf("%w: id %q must be lowercase letters, digits, '-' or '_'", ErrInvalidAgent, a.ID)
	}
	if strings.TrimSpace(a.Name) == "" || hasControl(a.Name) {
		return fmt.Errorf("%w: name %q must be non-empty text", ErrInvalidAgent, a.Name)
	}
	if a.Command == "" || hasControl(a.Command) || strings.ContainsAny(a.Command, shellMeta) {
		return fmt.Errorf("%w: command %q must name one executable without shell syntax", ErrInvalidAgent, a.Command)
	}
	for i, arg := range a.Args {
		if arg == "" || hasControl(arg) {
			return fmt.Errorf("%w: argument %d must be non-empty without control characters", ErrInvalidAgent, i)
		}
	}
	if a.SHA256 != "" {
		if _, err := hex.DecodeString(a.SHA256); err != nil || len(a.SHA256) != sha256.Size*2 {
			return fmt.Errorf("%w: sha256 must be %d hex characters", ErrInvalidAgent, sha256.Size*2)
		}
	}
	if a.Source != SourceRegistry && a.Source != SourceCustom {
		return fmt.Errorf("%w: unsupported source %q", ErrInvalidAgent, a.Source)
	}
	return nil
}

// InstallPath returns <hiveHome>/tools/<agentID>/<version> (ACP-02). The ID
// and version are single path elements, so the result cannot leave
// <hiveHome>/tools.
func InstallPath(hiveHome, agentID, version string) (string, error) {
	if !path.IsAbs(hiveHome) {
		return "", fmt.Errorf("%w: hive home %q must be absolute", ErrInvalidInstallPath, hiveHome)
	}
	if !validID(agentID) {
		return "", fmt.Errorf("%w: agent id %q", ErrInvalidInstallPath, agentID)
	}
	if !validVersion(version) {
		return "", fmt.Errorf("%w: version %q", ErrInvalidInstallPath, version)
	}
	return path.Join(hiveHome, "tools", agentID, version), nil
}

// VerifyChecksum checks data against a SHA-256 hex digest in either case
// (ACP-02). An empty digest means the registry did not provide one.
func VerifyChecksum(data []byte, expectedSHA256 string) error {
	if expectedSHA256 == "" {
		return nil
	}
	sum := sha256.Sum256(data)
	got := hex.EncodeToString(sum[:])
	if subtle.ConstantTimeCompare([]byte(got), []byte(strings.ToLower(expectedSHA256))) != 1 {
		return fmt.Errorf("%w: got %s, want %s", ErrChecksumMismatch, got, expectedSHA256)
	}
	return nil
}

// NegotiateProtocol prefers the ACP v2 preview and falls back to v1 (ACP-03).
func NegotiateProtocol(agentSupported []ProtocolVersion) ProtocolVersion {
	if slices.Contains(agentSupported, ProtocolV2Preview) {
		return ProtocolV2Preview
	}
	return ProtocolV1
}

func validID(id string) bool {
	return id != "" && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
	})
}

// validVersion accepts versions such as "1.2.3" or "v0.4.0-beta+1". The
// first character is alphanumeric, so neither "." nor ".." is possible.
func validVersion(v string) bool {
	return v != "" && isAlnum(rune(v[0])) && !strings.ContainsFunc(v, func(r rune) bool {
		return !isAlnum(r) && !strings.ContainsRune("._+-", r)
	})
}

func isAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

func hasControl(s string) bool {
	return strings.ContainsFunc(s, unicode.IsControl)
}
