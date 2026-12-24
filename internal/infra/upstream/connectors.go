package upstream

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"slices"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

const connectorsFile = "connectors.json"

func readConnectors(read func(any) error) (mcpconfig.Connectors, error) {
	var c mcpconfig.Connectors
	if err := read(&c); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return mcpconfig.Connectors{}, err
	}
	if err := c.Validate(); err != nil {
		return mcpconfig.Connectors{}, err
	}
	return c, nil
}

func (s Settings) Connectors() (mcpconfig.Connectors, error) {
	return readConnectors(func(v any) error { return (private.Store{Dir: s.Home}).Read(connectorsFile, v) })
}

func (s Settings) ChooseConnector(ctx context.Context, project string, all bool, provider, id string, v mcpconfig.ConnectorChoice) error {
	return (private.Store{Dir: s.Home}).Locked(ctx, connectorsFile, func(d private.Document) error {
		c, err := readConnectors(d.Read)
		if err != nil {
			return err
		}
		if err := c.Set(project, all, provider, id, v); err != nil {
			return err
		}
		return d.Write(c)
	})
}

func allowedConnectors(c mcpconfig.Connectors, project string) map[string][]agent.Connector {
	out := map[string][]agent.Connector{}
	for _, provider := range []string{"claude", "codex"} {
		allowed := c.Effective(project, provider)
		for _, id := range slices.Sorted(maps.Keys(allowed)) {
			out[provider] = append(out[provider], agent.Connector{ID: id, Name: allowed[id].Name})
		}
	}
	return out
}
