// Package managedinfra loads administrator managed policy files fail-closed (OPS-14, J-07).
package managedinfra

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/managed"
)

const (
	EnvPolicyPath     = "HIVE_MANAGED_POLICY"
	SystemPolicyPath  = "/etc/hive/managed-policy.json"
	maxPolicyFileSize = 256 << 10
)

// LoadFile strictly reads and parses a managed policy file at path.
func LoadFile(path string) (managed.Policy, error) {
	f, err := os.Open(path)
	if err != nil {
		return managed.Policy{}, fmt.Errorf("cannot read managed policy %s: %w", path, err)
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxPolicyFileSize+1))
	if err != nil {
		return managed.Policy{}, fmt.Errorf("cannot read managed policy %s: %w", path, err)
	}
	if len(raw) > maxPolicyFileSize {
		return managed.Policy{}, fmt.Errorf("%w: managed policy %s exceeds 256 KiB", managed.ErrInvalidPolicy, path)
	}
	return managed.Parse(raw)
}

// Load discovers and parses the active managed policy.
// Priority: HIVE_MANAGED_POLICY -> <HIVE_HOME>/managed-policy.json -> /etc/hive/managed-policy.json.
// If a policy file is configured or present on disk and cannot be read or validated,
// Load fails closed and returns a non-nil error (OPS-14).
func Load(home string) (pol managed.Policy, source string, active bool, err error) {
	if envPath := strings.TrimSpace(os.Getenv(EnvPolicyPath)); envPath != "" {
		p, err := LoadFile(envPath)
		if err != nil {
			return managed.Policy{}, envPath, false, err
		}
		return p, envPath, true, nil
	}
	candidates := []string{}
	if strings.TrimSpace(home) != "" {
		candidates = append(candidates, filepath.Join(home, "managed-policy.json"))
	}
	candidates = append(candidates, SystemPolicyPath)
	for _, path := range candidates {
		if _, statErr := os.Stat(path); errors.Is(statErr, fs.ErrNotExist) {
			continue
		}
		p, err := LoadFile(path)
		if err != nil {
			return managed.Policy{}, path, false, err
		}
		return p, path, true, nil
	}
	return managed.Policy{}, "", false, nil
}
