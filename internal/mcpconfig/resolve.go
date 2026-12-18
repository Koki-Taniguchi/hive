package mcpconfig

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
)

type Lookup func(string) (string, bool)

// Environment values are references. No quoting rules, command substitution
// or recursive expansion are involved.
func expand(ref string, lookup Lookup) (string, error) {
	bad := errors.New("use an environment reference such as ${NAME}")
	if !strings.HasPrefix(ref, "${") || !strings.HasSuffix(ref, "}") {
		return "", bad
	}
	expr := ref[2 : len(ref)-1]
	name, fallback, has := strings.Cut(expr, ":-")
	name = strings.TrimPrefix(name, "env:")
	if !variable.MatchString(name) || strings.ContainsAny(fallback, "{}$") {
		return "", bad
	}
	v, ok := lookup(name)
	if !ok || v == "" {
		if !has {
			return "", fmt.Errorf("missing environment variable %s", name)
		}
		v = fallback
	}
	if len(v) > 64<<10 || strings.ContainsRune(v, 0) {
		return "", fmt.Errorf("invalid environment variable %s", name)
	}
	return v, nil
}

// Resolved lives only in the server process. Do not print its fields.
type Resolved struct {
	Spec         Server            `json:"-"`
	Environment  map[string]string `json:"-"`
	Bearer       string            `json:"-"`
	ClientSecret string            `json:"-"`
}

func (s Server) Resolve(lookup Lookup) (Resolved, error) {
	if err := s.Validate(); err != nil {
		return Resolved{}, err
	}
	if !s.Active() {
		return Resolved{}, errors.New("disabled")
	}
	out := Resolved{Spec: s, Environment: map[string]string{}}
	for _, key := range slices.Sorted(maps.Keys(s.Env)) {
		v, err := expand(s.Env[key], lookup)
		if err != nil {
			return Resolved{}, err
		}
		out.Environment[key] = v
	}
	var err error
	if s.BearerEnv != "" {
		out.Bearer, err = expand("${"+s.BearerEnv+"}", lookup)
		if strings.ContainsAny(out.Bearer, "\r\n ") {
			return Resolved{}, errors.New("invalid bearer token")
		}
	}
	if s.OAuth != nil && s.OAuth.SecretEnv != "" {
		out.ClientSecret, err = expand("${"+s.OAuth.SecretEnv+"}", lookup)
	}
	if err != nil {
		return Resolved{}, err
	}
	return out, nil
}
