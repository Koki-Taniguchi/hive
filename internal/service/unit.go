// Package service generates OS daemon definitions (macOS launchd, Linux
// systemd user units per OPS-01/OPS-02), evaluates hive doctor diagnostics
// (OPS-03), and checks version skew/update channels (OPS-04/OPS-07).
package service

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

const (
	DefaultLaunchdLabel = "com.hive.daemon"
	DefaultSystemdUnit  = "hive.service"
	DefaultListenAddr   = "127.0.0.1:8788"
)

var (
	ErrInvalidConfig = errors.New("invalid service configuration")
	ErrInvalidEnv    = errors.New("invalid environment variable entry")
)

// Config describes a background hive daemon installation (OPS-01, OPS-02).
type Config struct {
	Label         string            `json:"label,omitempty"`
	Executable    string            `json:"executable"`
	HomeDir       string            `json:"home_dir"`
	LogDir        string            `json:"log_dir,omitempty"`
	EnvFile       string            `json:"env_file,omitempty"`
	RemoteListen  string            `json:"remote_listen,omitempty"`
	WebhookListen string            `json:"webhook_listen,omitempty"`
	MemoryHighMB  int               `json:"memory_high_mb,omitempty"`
	MemoryMaxMB   int               `json:"memory_max_mb,omitempty"`
	ExtraEnv      map[string]string `json:"extra_env,omitempty"`
}

// Normalize applies safe defaults (localhost-only listener per OPS-01).
func (c Config) Normalize() Config {
	c.Label = strings.TrimSpace(c.Label)
	if c.Label == "" {
		c.Label = DefaultLaunchdLabel
	}
	c.Executable = strings.TrimSpace(c.Executable)
	c.HomeDir = strings.TrimSpace(c.HomeDir)
	c.LogDir = strings.TrimSpace(c.LogDir)
	if c.LogDir == "" && c.HomeDir != "" {
		c.LogDir = strings.TrimRight(c.HomeDir, "/") + "/logs"
	}
	c.EnvFile = strings.TrimSpace(c.EnvFile)
	c.RemoteListen = strings.TrimSpace(c.RemoteListen)
	c.WebhookListen = strings.TrimSpace(c.WebhookListen)
	return c
}

func hasControlOrNewline(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// Validate checks paths, labels, memory limits, and environment entries.
func (c Config) Validate() error {
	c = c.Normalize()
	if c.Executable == "" {
		return fmt.Errorf("%w: executable path is required", ErrInvalidConfig)
	}
	if c.HomeDir == "" {
		return fmt.Errorf("%w: HIVE_HOME directory is required", ErrInvalidConfig)
	}
	for _, field := range []struct{ name, val string }{
		{"label", c.Label},
		{"executable", c.Executable},
		{"home_dir", c.HomeDir},
		{"log_dir", c.LogDir},
		{"env_file", c.EnvFile},
		{"remote_listen", c.RemoteListen},
		{"webhook_listen", c.WebhookListen},
	} {
		if hasControlOrNewline(field.val) {
			return fmt.Errorf("%w: %s contains control characters", ErrInvalidConfig, field.name)
		}
	}
	if c.MemoryHighMB < 0 || c.MemoryMaxMB < 0 {
		return fmt.Errorf("%w: memory limits must not be negative", ErrInvalidConfig)
	}
	if c.MemoryHighMB > 0 && c.MemoryMaxMB > 0 && c.MemoryHighMB > c.MemoryMaxMB {
		return fmt.Errorf("%w: memory_high_mb (%d) exceeds memory_max_mb (%d)", ErrInvalidConfig, c.MemoryHighMB, c.MemoryMaxMB)
	}
	for k, v := range c.ExtraEnv {
		if !validEnvKey(k) || hasControlOrNewline(v) {
			return fmt.Errorf("%w: invalid env entry %q", ErrInvalidConfig, k)
		}
	}
	return nil
}

func (c Config) programArgs() []string {
	args := []string{c.Executable, "serve"}
	if c.RemoteListen != "" {
		args = append(args, "--remote-listen", c.RemoteListen)
	}
	if c.WebhookListen != "" {
		args = append(args, "--webhook-listen", c.WebhookListen)
	}
	return args
}

// RenderLaunchdPlist builds a macOS LaunchAgent plist for hive serve (OPS-01).
func RenderLaunchdPlist(cfg Config) (string, error) {
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n<dict>\n")
	b.WriteString("  <key>Label</key>\n  <string>" + xmlEscape(cfg.Label) + "</string>\n")
	b.WriteString("  <key>ProgramArguments</key>\n  <array>\n")
	for _, arg := range cfg.programArgs() {
		b.WriteString("    <string>" + xmlEscape(arg) + "</string>\n")
	}
	b.WriteString("  </array>\n")
	b.WriteString("  <key>RunAtLoad</key>\n  <true/>\n")
	b.WriteString("  <key>KeepAlive</key>\n  <true/>\n")
	b.WriteString("  <key>StandardOutPath</key>\n  <string>" + xmlEscape(cfg.LogDir+"/daemon.out.log") + "</string>\n")
	b.WriteString("  <key>StandardErrorPath</key>\n  <string>" + xmlEscape(cfg.LogDir+"/daemon.err.log") + "</string>\n")

	env := map[string]string{"HIVE_HOME": cfg.HomeDir}
	maps.Copy(env, cfg.ExtraEnv)
	keys := slices.Sorted(maps.Keys(env))
	b.WriteString("  <key>EnvironmentVariables</key>\n  <dict>\n")
	for _, k := range keys {
		b.WriteString("    <key>" + xmlEscape(k) + "</key>\n    <string>" + xmlEscape(env[k]) + "</string>\n")
	}
	b.WriteString("  </dict>\n")
	b.WriteString("</dict>\n</plist>\n")
	return b.String(), nil
}

// RenderSystemdUnit builds a Linux systemd --user unit file with optional
// memory protection bounds (OPS-01, OPS-02).
func RenderSystemdUnit(cfg Config) (string, error) {
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=hive local agent daemon\n")
	b.WriteString("After=network.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=simple\n")
	quotedArgs := make([]string, len(cfg.programArgs()))
	for i, arg := range cfg.programArgs() {
		quotedArgs[i] = systemdQuote(arg)
	}
	b.WriteString("ExecStart=" + strings.Join(quotedArgs, " ") + "\n")
	b.WriteString("Restart=on-failure\n")
	b.WriteString("RestartSec=3\n")
	b.WriteString("Environment=" + systemdQuote("HIVE_HOME="+cfg.HomeDir) + "\n")
	for _, k := range slices.Sorted(maps.Keys(cfg.ExtraEnv)) {
		b.WriteString("Environment=" + systemdQuote(k+"="+cfg.ExtraEnv[k]) + "\n")
	}
	if cfg.EnvFile != "" {
		b.WriteString("EnvironmentFile=-" + cfg.EnvFile + "\n")
	}
	if cfg.MemoryHighMB > 0 {
		b.WriteString("MemoryHigh=" + strconv.Itoa(cfg.MemoryHighMB) + "M\n")
	}
	if cfg.MemoryMaxMB > 0 {
		b.WriteString("MemoryMax=" + strconv.Itoa(cfg.MemoryMaxMB) + "M\n")
	}
	b.WriteString("\n[Install]\n")
	b.WriteString("WantedBy=default.target\n")
	return b.String(), nil
}

// RenderEnvFile formats a sorted KEY=VALUE service environment file (OPS-01).
func RenderEnvFile(vars map[string]string) (string, error) {
	var b strings.Builder
	b.WriteString("# hive background service environment variables\n")
	for _, k := range slices.Sorted(maps.Keys(vars)) {
		v := vars[k]
		if !validEnvKey(k) || hasControlOrNewline(v) {
			return "", fmt.Errorf("%w: %q", ErrInvalidEnv, k)
		}
		b.WriteString(k + "=" + v + "\n")
	}
	return b.String(), nil
}

// ParseEnvFile parses a KEY=VALUE service environment file, ignoring comments and blanks.
func ParseEnvFile(raw string) (map[string]string, error) {
	out := make(map[string]string)
	for i, line := range strings.Split(raw, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		k, v, ok := strings.Cut(trimmed, "=")
		if !ok {
			return nil, fmt.Errorf("%w: line %d missing '='", ErrInvalidEnv, i+1)
		}
		k = strings.TrimSpace(k)
		if !validEnvKey(k) {
			return nil, fmt.Errorf("%w: line %d invalid key %q", ErrInvalidEnv, i+1, k)
		}
		out[k] = strings.TrimSpace(v)
	}
	return out, nil
}

func validEnvKey(k string) bool {
	if k == "" {
		return false
	}
	for i, r := range k {
		isLetter := (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || r == '_'
		isDigit := r >= '0' && r <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

var xmlEscaper = strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;")

func xmlEscape(s string) string { return xmlEscaper.Replace(s) }

func systemdQuote(s string) string {
	if !strings.ContainsAny(s, " \t\"\\") {
		return s
	}
	escaped := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
	return `"` + escaped + `"`
}
