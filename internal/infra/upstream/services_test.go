package upstream

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestServiceToolsExpire(t *testing.T) {
	now := time.Unix(1000, 0)
	s := ServiceTools{Dir: filepath.Join(t.TempDir(), "tools"), Now: func() time.Time { return now }}
	if got := s.LoadServiceTools("codex", "mail"); got != nil {
		t.Fatal(got)
	}
	s.SaveServiceTools("codex", "mail", []agent.ServiceTool{{Name: "find", ReadOnly: true, Input: json.RawMessage(`{}`)}, {Name: "send"}})
	got := s.LoadServiceTools("codex", "mail")
	if len(got) != 2 || !got[0].ReadOnly || string(got[0].Input) != "{}" || got[1].Input != nil {
		t.Fatalf("%+v", got)
	}
	if s.LoadServiceTools("claude", "mail") != nil || s.LoadServiceTools("codex", "chat") != nil {
		t.Fatal("shared between services")
	}
	files, err := os.ReadDir(s.Dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if info, _ := f.Info(); info.Mode().Perm()&0077 != 0 {
			t.Fatal(f.Name(), info.Mode())
		}
	}
	now = now.Add(serviceToolsAge + time.Second)
	if s.LoadServiceTools("codex", "mail") != nil {
		t.Fatal("used an old list")
	}
}
