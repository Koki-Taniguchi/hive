package upstream

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

func TestConnectorSnapshot(t *testing.T) {
	s := settings(t)
	for _, v := range [][3]string{{"codex", "app_b", "B"}, {"codex", "app_a", "A"}, {"claude", "https://a.example/mcp", "Mail"}} {
		if err := s.ChooseConnector(t.Context(), "/p", false, v[0], v[1], mcpconfig.ConnectorChoice{Name: v[2], On: true}); err != nil {
			t.Fatal(err)
		}
	}
	g := Gateway{Settings: s}
	got := g.Snapshot()("/p", "/p")
	if c := got.Connectors; len(c["codex"]) != 2 || c["codex"][0].ID != "app_a" || len(c["claude"]) != 1 || c["claude"][0].Name != "Mail" || got.Warning != "" || got.Identity != "" {
		t.Fatalf("%+v", got)
	}
	if other := g.Snapshot()("/other", "/p"); len(other.Connectors) != 0 {
		t.Fatal(other)
	}
	// A bad server list does not turn the connectors off, nor the reverse.
	if err := os.WriteFile(filepath.Join(s.Home, settingsFile), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := g.Snapshot()("/p", "/p"); len(got.Connectors) != 2 || got.Warning == "" {
		t.Fatal(got)
	}
	for _, bad := range []string{"bad", `{"user":{"claude":{"https://*":{"name":"x","on":true}}}}`} {
		if err := os.WriteFile(filepath.Join(s.Home, connectorsFile), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(s.Home, settingsFile), []byte("{}"), 0600); err != nil {
			t.Fatal(err)
		}
		if got := g.Snapshot()("/p", "/p"); len(got.Connectors) != 0 || !strings.HasPrefix(got.Warning, "cannot read connectors.json") {
			t.Fatal(got)
		}
		if s.ChooseConnector(t.Context(), "/p", true, "codex", "a", mcpconfig.ConnectorChoice{Name: "A", On: true}) == nil {
			t.Fatal("overwrote an unreadable file")
		}
	}
}
