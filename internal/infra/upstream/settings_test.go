package upstream

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/mcpconfig"
)

func settings(t *testing.T) Settings { return Settings{Home: filepath.Join(t.TempDir(), "hive")} }
func TestSharedAndProjectSettings(t *testing.T) {
	s := settings(t)
	if v, e := s.Load(); e != nil || len(v.Servers) != 0 {
		t.Fatal(e)
	}
	update := func(project, name, op string, spec mcpconfig.Server) error {
		return s.Change(t.Context(), project, name, op, spec)
	}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if err := update("", fmt.Sprintf("server%d", i), "add", mcpconfig.Server{Command: "demo"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if err := update("", "server0", "add", mcpconfig.Server{Command: "x"}); err == nil {
		t.Fatal("duplicate")
	}
	if err := update("/p", "server1", "disable", mcpconfig.Server{}); err != nil {
		t.Fatal(err)
	}
	if err := update("/p", "server2", "add", mcpconfig.Server{URL: "https://example.invalid", OAuth: &mcpconfig.OAuth{}}); err != nil {
		t.Fatal(err)
	}
	if err := update("/p", "server3", "add", mcpconfig.Server{URL: "https://example.invalid", BearerEnv: "MISSING"}); err != nil {
		t.Fatal(err)
	}
	rows, err := s.List("/p", func(string) (string, bool) { return "", false })
	if err != nil || len(rows) != 8 || rows[0].State != "configured" || rows[0].Scope != "user" || rows[1].State != "disabled" || rows[2].Scope != "project" || rows[2].State != "login_required" || rows[3].State != "unavailable" {
		t.Fatal(rows, err)
	}
	for _, bad := range []string{"{", `{"servers":{"hive":{"command":"x"}}}`} {
		if err = os.WriteFile(filepath.Join(s.Home, settingsFile), []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := s.List("", os.LookupEnv); err == nil {
			t.Fatal(bad)
		}
		if err := update("", "server4", "remove", mcpconfig.Server{}); err == nil {
			t.Fatal(bad)
		}
	}
}
