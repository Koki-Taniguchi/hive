package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

var errModelList = errors.New("unexpected model list from provider")

// Manual and background discovery use the same metadata-only exchange.
// Do not bind tools or create a conversation for the model picker.
func (a adapter) readModels(ctx context.Context) ([]models.Option, error) {
	cfg, err := a.probeLaunch()
	if err != nil {
		return nil, err
	}
	var read func(Wire) ([]models.Option, error)
	switch a.binary {
	case "codex":
		read = codexModels
	case "claude":
		read = claudeModels
	case "pi":
		cfg.Args = piArgs(agent.Request{Ephemeral: true})
		read = piModels
	case "agy":
		cfg.Args = []string{"models"}
		cfg.SingleDocument = true
		read = agyModels
	default:
		return nil, errModelList
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	var out []models.Option
	err = a.transport.Exchange(ctx, cfg, func(w Wire) error {
		var e error
		out, e = read(w)
		return e
	})
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// The transport bounds bytes, but a short JSON value such as {} can
// otherwise allocate millions of row structs before validation. encoding/json
// validates the entire JSON value before calling UnmarshalJSON.
type modelRows[T any] []T

func (rows *modelRows[T]) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	if token, err := d.Token(); err != nil || token != json.Delim('[') {
		return errModelList
	}
	result := modelRows[T]{}
	for d.More() {
		if len(result) == models.MaxOptions {
			return errModelList
		}
		var row T
		if err := d.Decode(&row); err != nil {
			return errModelList
		}
		result = append(result, row)
	}
	*rows = result
	return nil
}

func codexModels(w Wire) ([]models.Option, error) {
	c := rpc{w: w}
	if err := initializeCodex(&c, false); err != nil {
		return nil, err
	}
	var out []models.Option
	seen := make(map[string]bool)
	params := object{"limit": 100, "includeHidden": false}
	for {
		var page struct {
			Data modelRows[struct {
				Model, DisplayName        string
				Hidden                    bool
				SupportedReasoningEfforts *modelRows[struct{ ReasoningEffort string }]
			}]
			NextCursor string
		}
		if err := c.call("model/list", params, &page); err != nil {
			return nil, err
		}
		if page.Data == nil {
			return nil, errModelList
		}
		for _, m := range page.Data {
			if !m.Hidden {
				o := models.Option{ID: m.Model, Label: m.DisplayName}
				if m.SupportedReasoningEfforts != nil {
					o.Efforts = make([]string, 0, len(*m.SupportedReasoningEfforts))
					for _, level := range *m.SupportedReasoningEfforts {
						o.Efforts = append(o.Efforts, level.ReasoningEffort)
					}
				}
				out = append(out, o)
			}
		}
		if len(out) > models.MaxOptions {
			return nil, errModelList
		}
		cursor := page.NextCursor
		if cursor == "" {
			return out, nil
		}
		// A broken server may return empty pages or repeat a previous one.
		if seen[cursor] || len(seen) >= 32 || len(cursor) > 4096 {
			return nil, errModelList
		}
		seen[cursor] = true
		params["cursor"] = cursor
	}
}

func claudeModels(w Wire) ([]models.Option, error) {
	m, err := claudeProbe(w, "init", "initialize", new(agent.Usage))
	if err != nil {
		return nil, err
	}
	var data struct {
		Models modelRows[struct {
			Value, ResolvedModel, DisplayName string
			SupportsEffort                    *bool
			SupportedEffortLevels             *modelRows[string]
		}]
	}
	if decode(m.Response.Payload, &data) != nil || data.Models == nil {
		return nil, errModelList
	}
	var out []models.Option
	seen := make(map[string]bool)
	for _, v := range data.Models {
		if strings.EqualFold(v.Value, models.Default) {
			continue
		}
		id := v.Value
		if v.ResolvedModel != "" && models.ValidID(v.ResolvedModel) {
			id = v.ResolvedModel
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		o := models.Option{ID: id, Label: v.DisplayName}
		if v.SupportsEffort != nil && !*v.SupportsEffort {
			o.Efforts = []string{}
		} else if v.SupportedEffortLevels != nil {
			o.Efforts = *v.SupportedEffortLevels
		}
		out = append(out, o)
	}
	return out, nil
}

func piModels(w Wire) ([]models.Option, error) {
	const command = "get_available_models"
	if err := w.Send(object{"type": command, "id": "models"}); err != nil {
		return nil, err
	}
	type reply struct {
		Type, ID, Command, Method string
		Success                   bool
		Data                      struct {
			Models modelRows[struct {
				Provider, ID, Name string
				Reasoning          *bool
			}]
		}
	}
	var m reply
	for {
		m = reply{}
		if err := w.Receive(&m); err != nil {
			return nil, err
		}
		if m.Type != "extension_ui_request" {
			break
		}
		// Pi reports its startup state this way before it answers.
		if err := piCancel(w, m.Method, m.ID); err != nil {
			return nil, err
		}
	}
	if m.Type != "response" || m.ID != "models" || m.Command != command || !m.Success || m.Data.Models == nil {
		return nil, errModelList
	}
	var out []models.Option
	for _, v := range m.Data.Models {
		if v.Provider == "" || strings.Contains(v.Provider, "/") || v.ID == "" {
			return nil, errModelList
		}
		o := models.Option{ID: v.Provider + "/" + v.ID, Label: v.Name}
		if v.Reasoning != nil && !*v.Reasoning {
			o.Efforts = []string{}
		}
		out = append(out, o)
	}
	return out, nil
}

// agy models prints the CLI slug and the display name in separate columns.
// Refuse unfamiliar output rather than adding a diagnostic to the menu.
func agyModels(w Wire) ([]models.Option, error) {
	var raw PlainText
	if err := w.Receive(&raw); err != nil {
		return nil, err
	}
	var out []models.Option
	for row := range strings.SplitSeq(string(raw), "\n") {
		line := strings.TrimSpace(row)
		if line == "" || line == "Available models:" {
			continue
		}
		i := strings.IndexAny(line, " \t")
		if i < 0 || len(out) == models.MaxOptions {
			return nil, errModelList
		}
		id, label := line[:i], strings.TrimSpace(line[i:])
		if !strings.Contains(id, "-") || strings.Trim(id, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" || !models.ValidID(id) {
			return nil, errModelList
		}
		out = append(out, models.Option{ID: id, Label: label})
	}
	return out, nil
}
