package terminal

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/models"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestModelArguments(t *testing.T) {
	assertRequest(t, "providers --models", host.Request{Op: host.Models, Project: testProject})
	for _, name := range []string{"codex", "claude", "pi", "agy"} {
		assertRequest(t, "providers --models --provider "+name+" --refresh --project /link", host.Request{Op: host.Models, Project: testProject, Provider: name, Refresh: true})
	}
	for _, args := range []string{"providers list", "providers --models extra", "providers --models --provider", "providers --models --bad", "providers --models --provider other", "providers --models --provider pi --provider pi"} {
		if q, _, err := parse(nil, strings.Fields(args)); err == nil || q.Op != "" {
			t.Fatal(args, q, err)
		}
	}
	if q, _, err := parse(nil, strings.Fields("providers --models --project /unavailable")); !errors.Is(err, errNoProject) || q.Op != "" {
		t.Fatal(q, err)
	}
}

func TestModelCommandReturnsOnlyTheCatalog(t *testing.T) {
	when := time.Date(2026, 12, 17, 3, 7, 0, 0, time.Local)
	list := models.Build("pi", models.Snapshot{At: when, Options: []models.Option{{ID: "a/b", Label: "Sample"}}}, nil)
	list.Refresh = "updated"
	api := fakeAPI(func(_ context.Context, q host.Request, e host.Events) (host.Response, error) {
		if !reflect.DeepEqual(q, host.Request{Op: host.Models, Project: testProject, Provider: "pi", Refresh: true}) || e.Confirm != nil || e.Input != nil {
			t.Fatal(q)
		}
		return host.Response{Models: &list, Output: "private"}, nil
	})
	args := []string{"providers", "--models", "--provider", "pi", "--refresh"}
	code, out, log := client(t, api, "", false, args...)
	want := "pi  cached 2026-12-17 03:07\n  Default  Provider default\n  a/b  Sample\n"
	if code != 0 || out != want || log != "" {
		t.Fatal(code, out, log)
	}
	code, out, log = client(t, api, "", false, append(args, "--json")...)
	data, _ := json.Marshal(list)
	if code != 0 || out != string(data)+"\n" || log != "" {
		t.Fatal(code, out, log)
	}
}

func TestModelHeaderShowsRefreshFailureWithoutControlSequences(t *testing.T) {
	for state, want := range map[string]string{
		"": "", "disabled": "Provider is disabled in settings; refresh skipped.\n",
		"busy\x1b": "Could not refresh models (busy�); showing cached or bundled list.\n",
	} {
		var b strings.Builder
		modelHeader(&b, models.Catalog{Provider: "claude", Refresh: state, Source: "bundled"})
		if b.String() != "claude  bundled\n"+want {
			t.Error(state, b.String())
		}
	}
}

func TestModelResponseMustMatchTheRequest(t *testing.T) {
	list := models.Build("claude", models.Snapshot{}, nil)
	if matchesModels("", &models.Catalog{Provider: "unknown", Options: list.Options}) || !matchesModels("", &list) || !matchesModels("claude", &list) {
		t.Fatal(list)
	}
	for _, v := range []*models.Catalog{nil, &list, {Provider: "pi"}, {Provider: "unknown", Options: list.Options},
		{Provider: "pi", Options: list.Options[1:]}, {Provider: "pi", Options: []models.Option{{ID: "Default"}, {ID: "-id"}}},
		{Provider: "pi", Options: []models.Option{{ID: "Default"}, {ID: "Default"}}}} {
		c := Client{API: fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{Models: v}, nil
		})}
		if got, err := c.call(t.Context(), host.Request{Op: host.Models, Provider: "pi"}, true, nil); !errors.Is(err, usecase.ErrChanged) || got.Models != nil {
			t.Fatal(got, err)
		}
	}
}
