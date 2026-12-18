package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestThreadOrganizationThroughCLI(t *testing.T) {
	w := setup(t)
	isolate(t, w)
	invoke(t, 0, "thread", "start", "--request-id", "api", w.dir, "Find  the\n入口")
	const title = "認可フロー"
	if got := invoke(t, 0, "thread", "list"); !strings.Contains(got, "Find the 入口") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "rename", "api", title)
	invoke(t, 0, "thread", "pin", "api")
	if got := invoke(t, 0, "thread", "list", "--state", "pinned", "--project", w.dir); !strings.Contains(got, "★ "+title) {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "thread", "search", "--exact", "--project", w.dir, title); !strings.Contains(got, "api") {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "thread", "search", "--json", "echo find"); strings.Contains(got, "echo Find") || !strings.Contains(got, "api") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "snooze", "api", "30m")
	if got := invoke(t, 0, "thread", "list", "--state", "snoozed"); !strings.Contains(got, "snoozed") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "restore", "api")
	invoke(t, 0, "thread", "settle", "api")
	if got := invoke(t, 0, "thread", "list", "--json"); got != "[]\n" {
		t.Fatal(got)
	}
	if got := invoke(t, 0, "thread", "search", "入口"); !strings.Contains(got, "api") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "undo-state", "api")
	invoke(t, 0, "thread", "unpin", "api")
	invoke(t, 0, "thread", "archive", "api")
	if got := invoke(t, 0, "thread", "search", "--json", "入口"); got != "[]\n" {
		t.Fatal(got)
	}
	if got := invoke(t, 1, "thread", "send", "api", "ignored"); !strings.Contains(got, "archived") {
		t.Fatal(got)
	}
	invoke(t, 0, "thread", "restore", "api")
	invoke(t, 0, "thread", "retitle", "api")
	var items []domain.Thread
	raw := invoke(t, 0, "thread", "list", "--json", "--state", "all")
	if err := json.Unmarshal([]byte(raw), &items); err != nil || len(items) != 1 || items[0].Title != "Find the 入口" || items[0].Layout.Pinned || items[0].Head != 1 {
		t.Fatal(raw, err)
	}
}
