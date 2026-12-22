package stdio

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

// Pi has no setting for an endpoint without authentication: it refuses every
// provider that lacks a key, and its documentation recommends a dummy one.
// This value is public and is only ever filed under a keyless local provider.
const piDummyKey = "hive-local"

const piModelList = "get_available_models"

func piFlag(args []string, name string) string {
	if i := slices.Index(args, name); i >= 0 && i+1 < len(args) {
		return args[i+1]
	}
	return ""
}

// piProfile is the directory Pi would read its configuration from.
func piProfile(c provider.Launch) string {
	if dir := piFlag(c.Args, "--agent-dir"); dir != "" {
		return dir
	}
	values := map[string]string{}
	for _, pair := range c.Env {
		k, v, _ := strings.Cut(pair, "=")
		values[k] = v
	}
	if dir := values["PI_CODING_AGENT_DIR"]; dir != "" {
		return dir
	}
	return filepath.Join(values["HOME"], ".pi", "agent")
}

func readPiFile(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxFrame {
		return nil, errors.New("unsupported Pi configuration file")
	}
	return os.ReadFile(path)
}

// keylessPi returns nothing if either file is unreadable. Pi then starts
// with the user's profile and reports the problem itself.
func keylessPi(base string) map[string]provider.PiLocal {
	if !filepath.IsAbs(base) {
		return nil
	}
	config, err := readPiFile(filepath.Join(base, "models.json"))
	if err != nil {
		return nil
	}
	auth, err := readPiFile(filepath.Join(base, "auth.json"))
	if errors.Is(err, fs.ErrNotExist) {
		auth, err = []byte("{}"), nil
	}
	if err != nil {
		return nil
	}
	return provider.PiKeyless(config, auth)
}

func (p Process) exchangePi(ctx context.Context, c provider.Launch, f func(provider.Wire) error) error {
	base := piProfile(c)
	local := keylessPi(base)
	if len(local) == 0 {
		return p.exchange(ctx, c, f)
	}
	model := piFlag(c.Args, "--model")
	if model == "" {
		return p.exchange(ctx, c, func(w provider.Wire) error {
			return f(&piDiscovery{Wire: w, local: func() ([]json.RawMessage, error) { return p.localPiModels(ctx, c, base, local) }})
		})
	}
	name, id, _ := strings.Cut(model, "/")
	for known := range local {
		if !strings.EqualFold(known, name) {
			continue
		}
		// With the user's sign-ins, Pi could match another provider's model.
		one, ok := local[name].Only(id)
		if !ok {
			return errors.New("Pi local model not found in models.json; select an exact provider/model")
		}
		return p.withLocalPi(c, base, map[string]provider.PiLocal{name: one}, func(c provider.Launch) error {
			return p.exchange(ctx, c, func(w provider.Wire) error { return f(&piGate{Wire: w, provider: name, id: id}) })
		})
	}
	return p.exchange(ctx, c, f)
}

// withLocalPi runs Pi with a disposable profile whose only credentials are
// dummies for the given providers. The user's sign-ins, settings, extensions
// and packages are absent. Pi reads the verified snapshot of models.json, so
// a later edit of the user's file cannot redirect a prompt.
func (p Process) withLocalPi(c provider.Launch, base string, local map[string]provider.PiLocal, run func(provider.Launch) error) (result error) {
	if !filepath.IsAbs(p.PrivateDir) {
		return errors.New("Pi requires an absolute hive data directory")
	}
	dir, err := os.MkdirTemp(p.PrivateDir, "mcp-run-")
	if err != nil {
		return err
	}
	lease, err := private.LeaseRun(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return err
	}
	defer func() {
		if private.ReleaseRun(dir, lease) != nil {
			result = errors.Join(result, errors.New("failed to remove temporary Pi profile"))
		}
	}()
	profile := filepath.Join(dir, "pi")
	if err := os.Mkdir(profile, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(base)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		switch entry.Name() {
		case "mcp.json", "SYSTEM.md", "APPEND_SYSTEM.md", "AGENTS.override.md", "AGENTS.md", "AGENTS.MD", "CLAUDE.md", "CLAUDE.MD":
			if err := os.Symlink(filepath.Join(base, entry.Name()), filepath.Join(profile, entry.Name())); err != nil {
				return err
			}
		}
	}
	auth := map[string]map[string]string{}
	for name := range local {
		auth[name] = map[string]string{"type": "api_key", "key": piDummyKey}
	}
	if err := os.WriteFile(filepath.Join(profile, "models.json"), provider.PiConfig(local), 0400); err != nil {
		return err
	}
	data, _ := json.Marshal(auth)
	if err := os.WriteFile(filepath.Join(profile, "auth.json"), data, 0600); err != nil {
		return err
	}
	c.Args = slices.Clone(c.Args)
	if i := slices.Index(c.Args, "--agent-dir"); i >= 0 {
		c.Args[i+1] = profile
	} else {
		c.Args = append(c.Args, "--agent-dir", profile)
	}
	return run(c)
}

// piGate withholds everything but the state request until Pi reports exactly
// the intended model. Pi may match a similar model of another provider, for
// which the environment can hold a key.
type piGate struct {
	provider.Wire
	provider, id string
	open         bool
}

func (w *piGate) Send(v any) error {
	if m, ok := v.(map[string]any); !w.open && (!ok || m["type"] != "get_state" && m["type"] != "extension_ui_response") {
		return errors.New("pi did not confirm the local model, refusing to send")
	}
	return w.Wire.Send(v)
}

func (w *piGate) Receive(v any) error {
	if w.open {
		return w.Wire.Receive(v)
	}
	var raw json.RawMessage
	if err := w.Wire.Receive(&raw); err != nil {
		return err
	}
	var m struct {
		Type, Command string
		Success       bool
		Data          struct{ Model struct{ Provider, ID string } }
	}
	if json.Unmarshal(raw, &m) == nil && m.Type == "response" && m.Command == "get_state" && m.Success {
		if m.Data.Model.Provider != w.provider || m.Data.Model.ID != w.id {
			return errors.New("pi selected a different model, refusing to send")
		}
		w.open = true
	}
	if json.Unmarshal(raw, v) != nil {
		return errors.New("invalid JSON from provider")
	}
	return nil
}

type piModelReply struct {
	Type    string
	Command string
	Success bool
	Data    struct{ Models []json.RawMessage }
}

// localPiModels asks Pi itself, so a models.json that Pi rejects never adds
// a model that cannot run.
func (p Process) localPiModels(ctx context.Context, c provider.Launch, base string, local map[string]provider.PiLocal) ([]json.RawMessage, error) {
	var reply piModelReply
	err := p.withLocalPi(c, base, local, func(c provider.Launch) error {
		return p.exchange(ctx, c, func(w provider.Wire) error {
			if err := w.Send(map[string]string{"type": piModelList, "id": "local"}); err != nil {
				return err
			}
			for reply.Type != "response" {
				if err := w.Receive(&reply); err != nil {
					return err
				}
			}
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if reply.Command != piModelList || !reply.Success {
		return nil, errors.New("pi did not list its local models")
	}
	var rows []json.RawMessage
	for _, row := range reply.Data.Models {
		var m struct{ Provider, ID string }
		if json.Unmarshal(row, &m) == nil {
			if _, ok := local[m.Provider].Only(m.ID); ok {
				rows = append(rows, row)
			}
		}
	}
	return rows, nil
}

// piDiscovery adds keyless local models to the answer to a model list request.
// Every other message passes through unchanged.
type piDiscovery struct {
	provider.Wire
	local   func() ([]json.RawMessage, error)
	pending bool
}

func (w *piDiscovery) Send(v any) error {
	if m, ok := v.(map[string]any); ok && m["type"] == piModelList {
		w.pending = true
	}
	return w.Wire.Send(v)
}

func (w *piDiscovery) Receive(v any) error {
	if !w.pending {
		return w.Wire.Receive(v)
	}
	var packet map[string]json.RawMessage
	if err := w.Wire.Receive(&packet); err != nil {
		return err
	}
	raw, _ := json.Marshal(packet)
	var reply piModelReply
	if json.Unmarshal(raw, &reply) == nil && reply.Command == piModelList && reply.Success && reply.Data.Models != nil {
		w.pending = false
		rows, err := w.local()
		if err != nil {
			return err
		}
		packet["data"], _ = json.Marshal(map[string]any{"models": append(reply.Data.Models, rows...)})
		raw, _ = json.Marshal(packet)
	}
	if json.Unmarshal(raw, v) != nil {
		return errors.New("invalid JSON from provider")
	}
	return nil
}
