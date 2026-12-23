package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type agySession struct {
	SessionID     string
	ConfigOptions modelRows[agyConfig]
	Models        struct {
		CurrentModelID  string
		AvailableModels modelRows[struct{ ModelID string }]
	}
}

type agyConfig struct {
	ID, CurrentValue string
	Options          modelRows[struct{ Value string }]
}

// Other ACP settings can use different value types, such as booleans.
// Only the two select controls used here affect a model choice.
func (o *agyConfig) UnmarshalJSON(b []byte) error {
	var key struct{ ID string }
	if err := json.Unmarshal(b, &key); err != nil {
		return err
	}
	if key.ID != "model" && key.ID != "thought_level" {
		return nil
	}
	type plain agyConfig
	return json.Unmarshal(b, (*plain)(o))
}

func (s agySession) setting(id string) (agyConfig, bool) {
	for _, o := range s.ConfigOptions {
		if o.ID == id {
			return o, true
		}
	}
	return agyConfig{}, false
}

func (o agyConfig) supports(value string) bool {
	return slices.ContainsFunc(o.Options, func(v struct{ Value string }) bool { return v.Value == value })
}

// agyNoLevel reports a model without the requested effort.
type agyNoLevel string

func (e agyNoLevel) Error() string { return string(e) }

// A model switch can change both the current effort and the available
// levels. Always use the options returned by that switch, never the previous
// family's levels. No model prompt is sent if the selection fails.
func (s agySession) configure(c *rpc, sid, model string, effort policy.Effort) (string, error) {
	family, modern := s.setting("model")
	if !modern {
		return s.legacyModel(c, sid, model, effort)
	}
	if model != "" && !family.supports(model) {
		base, level := models.AgyVariant(model)
		if level != "" && family.supports(base) {
			model = base
			if effort == "" {
				effort = policy.Effort(level)
			}
		} else {
			// A provider may expose a custom ID only on the legacy endpoint.
			return s.legacyModel(c, sid, model, effort)
		}
	}
	set := func(id, value string) error {
		var next agySession
		params := object{"sessionId": sid, "configId": id, "value": value}
		if err := c.call("session/set_config_option", params, &next); err != nil {
			return err
		}
		if selected, ok := next.setting(id); !ok || selected.CurrentValue != value {
			return fmt.Errorf("agy did not apply the selected %s", id)
		}
		if current, ok := next.setting("model"); ok && model != "" && current.CurrentValue != model {
			return errors.New("agy changed the selected model while setting effort")
		}
		s = next
		return nil
	}
	resolved := family.CurrentValue
	if model != "" && model != family.CurrentValue {
		if err := set("model", model); err != nil {
			return "", err
		}
		resolved = model
	}
	if effort == "" {
		return resolved, nil
	}
	level, ok := s.setting("thought_level")
	if !ok || !level.supports(string(effort)) {
		return "", agyNoLevel(fmt.Sprintf("agy model does not support effort %q; check /model --refresh agy", effort))
	}
	if level.CurrentValue == string(effort) {
		return resolved, nil
	}
	if err := set("thought_level", string(effort)); err != nil {
		return "", err
	}
	if current, ok := s.setting("model"); ok && current.CurrentValue != "" {
		resolved = current.CurrentValue
	}
	return resolved, nil
}

// Older ACP servers expose only session/set_model, with one ID per level.
// Prefer a real advertised variant and preserve opaque, non-variant IDs.
func (s agySession) legacyModel(c *rpc, sid, id string, effort policy.Effort) (string, error) {
	if id == "" {
		if effort == "" {
			return s.Models.CurrentModelID, nil
		}
		id = s.Models.CurrentModelID
		if id == "" {
			return "", agyNoLevel("agy needs a model to set effort")
		}
	}
	base, level := models.AgyVariant(id)
	if effort != "" {
		level = string(effort)
	}
	selected := ""
	known := false
	for _, row := range s.Models.AvailableModels {
		name, tier := models.AgyVariant(row.ModelID)
		if name != base {
			continue
		}
		known = true
		if tier == level {
			selected = row.ModelID
			break
		}
		if level == "" && (selected == "" || row.ModelID == s.Models.CurrentModelID) {
			selected = row.ModelID
		}
	}
	if selected == "" {
		if known {
			return "", agyNoLevel("agy model does not support this effort; check /model --refresh agy")
		}
		// An old CLI may omit the model list entirely. Only synthesize a
		// variant when the caller supplied one or a bundled family lists it.
		selected = id
		if effort != "" {
			if base == id {
				opts := models.Build("agy", models.Snapshot{}, nil).Options
				if !slices.ContainsFunc(opts, func(o models.Option) bool { return o.ID == base && slices.Contains(o.Efforts, level) }) {
					return "", agyNoLevel("agy cannot verify the requested effort for this model")
				}
			}
			selected = base + "-" + level
		}
	}
	if err := c.call("session/set_model", object{"sessionId": sid, "modelId": selected}, nil); err != nil {
		return "", err
	}
	return selected, nil
}
