package main

import (
	"context"
	"errors"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

// connectorStore asks the CLI for its connectors and keeps the user's choices.
type connectorStore struct {
	settings upstream.Settings
	check    func(provider string) error
	resolve  func(provider, model string) (agent.Connection, error)
}

func (s connectorStore) List(ctx context.Context, project, provider string) ([]terminal.Connector, error) {
	choices, err := s.settings.Connectors()
	if err != nil {
		return nil, err
	}
	if err := s.check(provider); err != nil {
		return nil, err
	}
	conn, err := s.resolve(provider, "")
	if err != nil {
		return nil, err
	}
	if conn.ReadConnectors == nil {
		return nil, errors.New("this CLI has no connectors")
	}
	list, err := conn.ReadConnectors(ctx)
	if err != nil {
		return nil, err
	}
	allowed := choices.Effective(project, provider)
	var out []terminal.Connector
	for _, v := range list {
		out = append(out, terminal.Connector{ID: v.ID, Name: v.Name, NeedsAuth: v.NeedsAuth, User: choices.User[provider][v.ID].On, Effective: allowed[v.ID].On})
	}
	return out, nil
}

func (s connectorStore) Allow(ctx context.Context, project string, all bool, provider string, c terminal.Connector, on bool) error {
	return s.settings.ChooseConnector(ctx, project, all, provider, c.ID, mcpconfig.ConnectorChoice{Name: c.Name, On: on})
}
