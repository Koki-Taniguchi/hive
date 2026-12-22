package stdio

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/infra/mcpdir"
	"github.com/Koki-Taniguchi/hive/internal/provider"
)

const piConfig = `{"providers":{
	"local":{"api":"openai-completions","baseUrl":"http://127.0.0.1:61999/v1","models":[{"id":"test/demo"}]},
	"second":{"api":"openai-completions","baseUrl":"http://localhost:1/v1","models":[{"id":"b"}]},
	"remote":{"api":"openai-completions","baseUrl":"https://example.com/v1","apiKey":"config-secret","models":[{"id":"r"}]},
	"open":{"api":"openai-completions","baseUrl":"https://example.com/v1","models":[{"id":"o"}]}}}`
const piAuth = `{"anthropic":{"type":"api_key","key":"stored-secret"}}`

type piReport struct {
	Dir   string
	Files []string
	Auth  map[string]struct{ Type, Key string }

	Type, Command string
	Success       bool
	Data          struct {
		Model struct{ Provider, ID string }
	}
}

// TestPiHelper stands in for Pi: it lists a model only when its provider has
// a key, and otherwise reports the profile that it was given.
func TestPiHelper(t *testing.T) {
	fail := os.Getenv("HIVE_TEST_PI")
	if fail == "" {
		return
	}
	dir := os.Getenv("PI_CODING_AGENT_DIR")
	if v := piFlag(os.Args, "--agent-dir"); v != "" {
		dir = v
	}
	report := piReport{Dir: dir, Type: "response", Command: "get_state", Success: true}
	report.Data.Model.Provider, report.Data.Model.ID, _ = strings.Cut(piFlag(os.Args, "--model"), "/")
	switch fail {
	case "provider":
		report.Data.Model.Provider = "openrouter"
	case "model":
		report.Data.Model.ID += "-large"
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		report.Files = append(report.Files, e.Name())
	}
	data, _ := os.ReadFile(filepath.Join(dir, "auth.json"))
	_ = json.Unmarshal(data, &report.Auth)
	config, _ := os.ReadFile(filepath.Join(dir, "models.json"))
	var file struct {
		Providers map[string]struct {
			APIKey string
			Models []struct{ ID string }
		}
	}
	_ = json.Unmarshal(config, &file)
	for in := bufio.NewScanner(os.Stdin); in.Scan(); {
		var m struct{ Type, ID string }
		_ = json.Unmarshal(in.Bytes(), &m)
		if m.Type != piModelList {
			_ = json.NewEncoder(os.Stdout).Encode(report)
			continue
		}
		overlay := strings.HasPrefix(filepath.Base(filepath.Dir(dir)), "mcp-run-")
		if overlay && fail == "exit" {
			os.Exit(1)
		}
		rows := []map[string]string{}
		for name, p := range file.Providers {
			if p.APIKey != "" || report.Auth[name].Key != "" {
				for _, v := range p.Models {
					rows = append(rows, map[string]string{"provider": name, "id": v.ID})
				}
			}
		}
		fmt.Println(`{"type":"extension_ui_request","id":"ui","method":"setStatus"}`)
		_ = json.NewEncoder(os.Stdout).Encode(map[string]any{"type": "response", "id": m.ID, "command": m.Type, "success": !overlay || fail != "refuse", "data": map[string]any{"models": rows}})
	}
	os.Exit(0)
}

func fakePi(t *testing.T, mode string) (Process, provider.Launch, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, base := t.TempDir(), t.TempDir()
	for path, data := range map[string]string{
		filepath.Join(bin, "pi"):             "#!/bin/sh\nHIVE_TEST_PI=" + mode + " GORACE=atexit_sleep_ms=0 exec '" + exe + "' '-test.run=^TestPiHelper$' -- \"$@\"\n",
		filepath.Join(base, "models.json"):   piConfig,
		filepath.Join(base, "auth.json"):     piAuth,
		filepath.Join(base, "settings.json"): `{"packages":["npm:x"]}`,
		filepath.Join(base, "AGENTS.md"):     "instructions",
	} {
		if err := os.WriteFile(path, []byte(data), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(filepath.Join(base, "extensions"), 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	return Process{PrivateDir: t.TempDir()}, provider.Launch{Binary: "pi", Dir: t.TempDir(), Env: []string{"HOME=/none", "PI_CODING_AGENT_DIR=" + base}}, base
}

func piState(t *testing.T, p Process, c provider.Launch) (r piReport) {
	t.Helper()
	args := slices.Clone(c.Args)
	err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
		if err := w.Send(map[string]any{"type": "get_state"}); err != nil {
			return err
		}
		if err := w.Receive(&r); err != nil {
			return err
		}
		// Nothing written by hive may contain another provider's key.
		if strings.HasPrefix(r.Dir, p.PrivateDir) {
			for _, name := range r.Files {
				path := filepath.Join(r.Dir, name)
				if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink != 0 {
					continue
				}
				if data, err := os.ReadFile(path); err != nil || strings.Contains(string(data), "secret") {
					t.Errorf("%s: %s %v", name, data, err)
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(args, c.Args) {
		t.Fatal("changed the caller's arguments")
	}
	return r
}

func unchangedPi(t *testing.T, p Process, base string) {
	t.Helper()
	for name, want := range map[string]string{"models.json": piConfig, "auth.json": piAuth} {
		if data, err := os.ReadFile(filepath.Join(base, name)); err != nil || string(data) != want {
			t.Fatal(name, string(data), err)
		}
	}
	if left, err := os.ReadDir(p.PrivateDir); err != nil || len(left) != 0 {
		t.Fatal("temporary profile left behind", left, err)
	}
}

func TestPiRunsKeylessLocalModel(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	c.Args = []string{"--no-mcp", "--model", "local/test/demo"}
	r := piState(t, p, c)
	if filepath.Dir(filepath.Dir(r.Dir)) != p.PrivateDir || !slices.Equal(r.Files, []string{"AGENTS.md", "auth.json", "models.json"}) ||
		len(r.Auth) != 1 || r.Auth["local"].Type != "api_key" || r.Auth["local"].Key != piDummyKey {
		t.Fatal(r)
	}
	unchangedPi(t, p, base)
	for _, model := range []string{"", "remote/r", "open/o", "anthropic/claude"} {
		c.Args = nil
		if model != "" {
			c.Args = []string{"--model", model}
		}
		if r := piState(t, p, c); r.Dir != base || r.Auth["anthropic"].Key != "stored-secret" {
			t.Fatal(model, r)
		}
	}
	unchangedPi(t, p, base)
}

func TestPiRefusesInexactLocalModel(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	for _, model := range []string{"local/other", "local/test/demo:high", "local", "Local/test/demo"} {
		c.Args = []string{"--model", model}
		if err := p.Exchange(t.Context(), c, func(provider.Wire) error { t.Error("started Pi"); return nil }); err == nil {
			t.Fatal(model)
		}
	}
	unchangedPi(t, p, base)
	for _, mode := range []string{"ok", "provider", "model"} {
		p, c, base := fakePi(t, mode)
		c.Args = []string{"--model", "local/test/demo"}
		err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
			if err := w.Send(map[string]any{"type": "prompt"}); err == nil {
				t.Error("sent a prompt before the model was confirmed")
			}
			if err := w.Send(map[string]any{"type": "get_state"}); err != nil {
				return err
			}
			if err := w.Receive(new(piReport)); err != nil {
				if w.Send(map[string]any{"type": "prompt"}) == nil {
					t.Error("sent a prompt to a different model")
				}
				return err
			}
			return w.Send(map[string]any{"type": "prompt"})
		})
		if (err == nil) != (mode == "ok") {
			t.Fatal(mode, err)
		}
		unchangedPi(t, p, base)
	}
}

func TestPiGateWire(t *testing.T) {
	for _, in := range []string{``, `{"type":"response","command":"get_state","success":true}`, `[]`} {
		w := &piGate{Wire: NewLines(strings.NewReader(in), io.Discard), provider: "local", id: "a"}
		if err := w.Receive(new(piReport)); err == nil || w.open {
			t.Fatal(in, err)
		}
	}
	const state = `{"type":"response","command":"get_state","success":true,"data":{"model":{"provider":"local","id":"a"}}}`
	w := &piGate{Wire: NewLines(strings.NewReader(`{"type":"extension_ui_request"}`+"\n"+state+"\n"+`{"type":"x"}`), io.Discard), provider: "local", id: "a"}
	for i, open := range []bool{false, true, true} {
		if err := w.Receive(new(piReport)); err != nil || w.open != open {
			t.Fatal(i, w.open, err)
		}
	}
}

// An edit after the check must not reach a running Pi.
func TestPiSnapshotIgnoresLaterEdits(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	c.Args = []string{"--model", "local/test/demo"}
	err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
		if err := w.Send(map[string]any{"type": "get_state"}); err != nil {
			return err
		}
		var r piReport
		if err := w.Receive(&r); err != nil {
			return err
		}
		edited := strings.ReplaceAll(piConfig, "http://127.0.0.1:61999", "https://example.com")
		if err := os.WriteFile(filepath.Join(base, "models.json"), []byte(edited), 0600); err != nil {
			return err
		}
		path := filepath.Join(r.Dir, "models.json")
		info, err := os.Lstat(path)
		if err != nil || info.Mode() != 0400 {
			t.Error(info, err)
		}
		data, err := os.ReadFile(path)
		const want = `{"providers":{"local":{"baseUrl":"http://127.0.0.1:61999/v1","modelOverrides":{},"models":[{"api":"openai-completions","baseUrl":"http://127.0.0.1:61999/v1","id":"test/demo"}]}}}`
		if string(data) != want {
			t.Error(string(data))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestPiRunsKeylessLocalModelWithMCP(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	q := agent.Request{Key: "run", Grant: agent.Grant{Run: "run", Secret: "grant"}}
	set, release, err := mcpdir.Binder{Home: p.PrivateDir, Executable: "/bin/hive"}.Bind(t.Context(), q, "pi", c.Env)
	if err != nil {
		t.Fatal(err)
	}
	for model, local := range map[string]bool{"local/test/demo": true, "remote/r": false} {
		c.Args = []string{"--agent-dir", set.PiDir, "--session-dir", set.SessionDir, "--model", model}
		r := piState(t, p, c)
		if !slices.Equal(r.Files, []string{"auth.json", "mcp.json", "models.json"}) || (r.Dir != set.PiDir) != local ||
			(r.Auth["local"].Key == piDummyKey) != local || (r.Auth["anthropic"].Key != "") == local {
			t.Fatal(model, r)
		}
	}
	release()
	unchangedPi(t, p, base)
}

func piList(t *testing.T, p Process, c provider.Launch) ([]string, error) {
	t.Helper()
	var got []string
	err := p.Exchange(t.Context(), c, func(w provider.Wire) error {
		if err := w.Send(map[string]any{"type": piModelList, "id": "models"}); err != nil {
			return err
		}
		for {
			var m struct {
				Type, ID string
				Data     struct {
					Models []struct{ Provider, ID string }
				}
			}
			if err := w.Receive(&m); err != nil {
				return err
			}
			if m.Type != "response" {
				continue
			}
			if m.ID != "models" {
				t.Error("lost the request ID", m.ID)
			}
			for _, v := range m.Data.Models {
				got = append(got, v.Provider+"/"+v.ID)
			}
			slices.Sort(got)
			return nil
		}
	})
	return got, err
}

func TestPiDiscoversKeylessLocalModels(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	got, err := piList(t, p, c)
	if want := []string{"local/test/demo", "remote/r", "second/b"}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatal(got, err)
	}
	unchangedPi(t, p, base)
	for _, mode := range []string{"exit", "refuse"} {
		p, c, base := fakePi(t, mode)
		if got, err := piList(t, p, c); err == nil || got != nil {
			t.Fatal(mode, got)
		}
		unchangedPi(t, p, base)
	}
}

func TestPiReadModelsSkipsNotifications(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	conn, err := provider.New(p, append(c.Env, "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir())).Resolve("pi", "")
	if err != nil {
		t.Fatal(err)
	}
	options, err := conn.ReadModels(t.Context())
	var got []string
	for _, o := range options {
		got = append(got, o.ID)
	}
	slices.Sort(got)
	if want := []string{"local/test/demo", "remote/r", "second/b"}; err != nil || !slices.Equal(got, want) {
		t.Fatal(got, err)
	}
	unchangedPi(t, p, base)
}

func TestPiDiscoveryWithoutUsableProfile(t *testing.T) {
	p, c, base := fakePi(t, "ok")
	auth := filepath.Join(base, "auth.json")
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	if got := keylessPi(base); len(got) != 2 {
		t.Fatal("missing auth.json", got)
	}
	// A stored credential that cannot be read may belong to the provider.
	if err := os.Mkdir(auth, 0700); err != nil {
		t.Fatal(err)
	}
	if got, err := piList(t, p, c); err != nil || !slices.Equal(got, []string{"remote/r"}) {
		t.Fatal(got, err)
	}
	for _, dir := range []string{"relative", t.TempDir()} {
		if got := keylessPi(dir); got != nil {
			t.Fatal(dir, got)
		}
	}
	if got := piProfile(provider.Launch{Env: []string{"HOME=/h"}}); got != "/h/.pi/agent" {
		t.Fatal(got)
	}
	if err := os.Remove(auth); err != nil {
		t.Fatal(err)
	}
	c.Args = []string{"--model", "second/b"}
	for _, dir := range []string{"", filepath.Join(base, "absent")} {
		if err := (Process{PrivateDir: dir}).Exchange(t.Context(), c, func(provider.Wire) error { t.Error("started Pi"); return nil }); err == nil {
			t.Fatal(dir)
		}
	}
}

func TestPiDiscoveryWire(t *testing.T) {
	unexpected := func() ([]json.RawMessage, error) { return nil, errors.New("unexpected lookup") }
	request := map[string]any{"type": piModelList}
	for _, tt := range []struct {
		in    string
		asked bool
		fail  bool
	}{
		{`{"command":"get_available_models","success":true,"data":{"models":[]}}`, false, false},
		{`{"command":"get_available_models","success":true,"data":{"models":[]}}`, true, true},
		{`{"command":"get_available_models","success":false,"data":{"models":[]}}`, true, false},
		{`{"command":"get_available_models","success":true,"data":{}}`, true, false},
		{`{"command":"get_state","success":true,"data":{"models":[]}}`, true, false},
		{`[]`, true, true},
		{``, true, true},
	} {
		w := &piDiscovery{Wire: NewLines(strings.NewReader(tt.in), io.Discard), local: unexpected}
		if tt.asked {
			if err := w.Send(request); err != nil {
				t.Fatal(err)
			}
		}
		var got map[string]any
		if err := w.Receive(&got); (err != nil) != tt.fail || err == nil && got["command"] == nil {
			t.Fatal(tt, got, err)
		}
	}
	w := &piDiscovery{Wire: NewLines(strings.NewReader(`{"a":1}`), io.Discard), pending: true}
	if err := w.Receive(new([]string)); err == nil || err.Error() != "invalid JSON from provider" {
		t.Fatal(err)
	}
}
