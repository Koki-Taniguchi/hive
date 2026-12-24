package main

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/upstream"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
)

func TestConnectorStore(t *testing.T) {
	blocked := errors.New("blocked")
	conn := agent.Connection{ReadConnectors: func(context.Context) ([]agent.Connector, error) {
		return []agent.Connector{{ID: "a", Name: "A"}, {ID: "b", Name: "B", NeedsAuth: true}}, nil
	}}
	s := connectorStore{
		settings: upstream.Settings{Home: filepath.Join(t.TempDir(), "hive")},
		check: func(name string) error {
			if name != "codex" {
				return blocked
			}
			return nil
		},
		resolve: func(string, string) (agent.Connection, error) { return conn, nil },
	}
	if err := s.Allow(t.Context(), "/p", false, "codex", terminal.Connector{ID: "a", Name: "A"}, true); err != nil {
		t.Fatal(err)
	}
	got, err := s.List(t.Context(), "/p", "codex")
	if err != nil || len(got) != 2 || !got[0].Effective || got[0].User || got[1].Effective || !got[1].NeedsAuth {
		t.Fatal(got, err)
	}
	if _, err := s.List(t.Context(), "/p", "claude"); !errors.Is(err, blocked) {
		t.Fatal(err)
	}
	conn.ReadConnectors = nil
	if _, err := s.List(t.Context(), "/p", "codex"); err == nil {
		t.Fatal("listed nothing")
	}
}
