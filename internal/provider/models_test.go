package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/models"
)

func modelProbe(t *testing.T, name, raw string, want ...models.Option) *replay {
	t.Helper()
	w := script(raw)
	c, err := New(w, []string{"HOME=/mine", "SECRET=hidden"}).Resolve(name, "")
	if err != nil || c.ReadModels == nil || !c.Capabilities.Models {
		t.Fatal(err)
	}
	got, err := c.ReadModels(t.Context())
	cfg := w.launch
	if err != nil || !reflect.DeepEqual(got, want) || w.calls != 1 || cfg.Dir != "/mine" || cfg.Binary != name || slices.Contains(cfg.Env, "SECRET=hidden") || cfg.SingleDocument != (name == "agy") || cfg.TemporaryAgy {
		t.Fatal(got, err, cfg, w.calls)
	}
	return w
}

func TestCodexModelsFollowVisiblePagesWithoutStartingAThread(t *testing.T) {
	w := modelProbe(t, "codex", codexReady+`{"id":2,"result":{"data":[{"id":"internal","model":"send-this","displayName":"First"},{"model":"x","hidden":true}],"nextCursor":"opaque 1"}}
	{"id":3,"result":{"data":[{"model":"next","displayName":"Second","hidden":false}],"nextCursor":null}}`,
		models.Option{ID: "send-this", Label: "First"}, models.Option{ID: "next", Label: "Second"})
	checkWire(t, w.sent, `
	{"id":1,"method":"initialize","params":{"clientInfo":{"name":"hive","version":"0.1.0"},"capabilities":{"experimentalApi":false}}}
	{"method":"initialized","params":{}}
	{"id":2,"method":"model/list","params":{"includeHidden":false,"limit":100}}
	{"id":3,"method":"model/list","params":{"includeHidden":false,"limit":100,"cursor":"opaque 1"}}`)
	if !slices.Equal(w.launch.Args, temporaryCodexArgs()) {
		t.Fatal(w.launch)
	}
}

const modelInit = `{"type":"control_response","response":{"request_id":"init","subtype":"success","response":`
const piList = `{"type":"response","id":"models","command":"get_available_models","success":true,"data":{"models":[{"id":"id/sub","provider":"local","name":"Local"}]}}`

func TestClaudeModelsOnlyNeedInitialization(t *testing.T) {
	w := modelProbe(t, "claude", `{"type":"system"}{"type":"control_response","response":{"request_id":"other","subtype":"error"}}`+
		modelInit+`{"models":[{"value":"default","resolvedModel":"claude-opus-5-6","displayName":"CLI"},{"value":"Default","displayName":"CLI"},{"value":"opus","resolvedModel":"claude-opus-5-6","displayName":"Opus"},{"value":"s","displayName":"Sonnet"}]}}}`,
		models.Option{ID: "claude-opus-5-6", Label: "Opus"}, models.Option{ID: "s", Label: "Sonnet"})
	checkWire(t, w.sent, `{"type":"control_request","request_id":"init","request":{"subtype":"initialize","hooks":null}}`)
	for _, flag := range []string{"--strict-mcp-config", "--no-session-persistence", "--setting-sources", "--settings", `{"disableAllHooks":true}`} {
		if !slices.Contains(w.launch.Args, flag) {
			t.Fatal(flag, w.launch)
		}
	}
}

func TestPiModelsKeepProviderPrefix(t *testing.T) {
	w := modelProbe(t, "pi", piList, models.Option{ID: "local/id/sub", Label: "Local"})
	checkWire(t, w.sent, `{"type":"get_available_models","id":"models"}`)
	want := []string{"--mode", "rpc", "--no-tools", "--no-extensions", "--no-mcp", "--no-approve", "--no-skills", "--no-prompt-templates", "--no-session"}
	if !slices.Equal(w.launch.Args, want) {
		t.Fatal(w.launch)
	}
	modelProbe(t, "pi", `{"type":"response","id":"models","command":"get_available_models","success":true,"data":{"models":[]}}`)
}

func TestAgyModelColumns(t *testing.T) {
	raw, _ := json.Marshal("\nAvailable models:\r\n  gemini-3.8-flash-low   Gemini 3.8 Flash (Low)  \r\n p-x_y\tOther\n")
	w := modelProbe(t, "agy", string(raw), models.Option{ID: "gemini-3.8-flash-low", Label: "Gemini 3.8 Flash (Low)"}, models.Option{ID: "p-x_y", Label: "Other"})
	if len(w.sent) != 0 || !slices.Equal(w.launch.Args, []string{"models"}) {
		t.Fatal(w.sent, w.launch)
	}
}

func TestProviderEffortMetadata(t *testing.T) {
	modelProbe(t, "codex", codexReady+`{"id":2,"result":{"data":[{"model":"old","displayName":"Old","supportedReasoningEfforts":null}]}}`,
		models.Option{ID: "old", Label: "Old"})
	modelProbe(t, "claude", modelInit+`{"models":[{"value":"old","displayName":"Old","supportedEffortLevels":null}]}}}`,
		models.Option{ID: "old", Label: "Old"})
	modelProbe(t, "claude", modelInit+`{"models":[{"value":"fable","displayName":"Fable","supportsEffort":true,"supportedEffortLevels":["low","medium","high","xhigh","max"]},{"value":"fixed","displayName":"Fixed","supportsEffort":false}]}}}`,
		models.Option{ID: "fable", Label: "Fable", Efforts: []string{"low", "medium", "high", "xhigh", "max"}}, models.Option{ID: "fixed", Label: "Fixed", Efforts: []string{}})
	modelProbe(t, "codex", codexReady+`{"id":2,"result":{"data":[{"model":"latest","displayName":"Latest","supportedReasoningEfforts":[{"reasoningEffort":"high"},{"reasoningEffort":"ultra"}]},{"model":"simple","displayName":"Simple","supportedReasoningEfforts":[]}]}}`,
		models.Option{ID: "latest", Label: "Latest", Efforts: []string{"high", "ultra"}}, models.Option{ID: "simple", Label: "Simple", Efforts: []string{}})
	modelProbe(t, "pi", strings.Replace(piList, `"name":"Local"`, `"name":"Local","reasoning":false`, 1),
		models.Option{ID: "local/id/sub", Label: "Local", Efforts: []string{}})
}

func TestInvalidModelProbesNeverReturnAnIncompleteList(t *testing.T) {
	for name, data := range map[string][]string{
		"codex":  {"", codexReady + `{"id":2,"result":{}}`, codexReady + `{"id":2,"result":{"data":[{"model":"old"}],"nextCursor":"a"}}{"id":3,"error":{"code":429}}`},
		"claude": {"", initQuota, modelInit + `{}}}`, `{"type":"control_request"}`},
		"pi":     {"", `{"type":"response","id":"models","command":"get_available_models","success":true,"data":{}}`},
		"agy":    {"", `"single"`, `"Unknown status"`, `"unknown status"`, `"x label"`, `"not-ok! Name"`, `"-x Label"`, `"a-b Good\nError: no login"`},
	} {
		for _, raw := range data {
			w := script(raw)
			a := New(w, []string{"HOME=/h"}).adapters[name]
			if out, err := a.readModels(t.Context()); err == nil || out != nil || w.calls != 1 {
				t.Fatal(name, raw, out, err)
			}
		}
	}
	for _, pair := range [][2]string{
		{"response", "other"}, {"models\"", "next\""}, {"get_available_models", "wrong"}, {"true", "false"}, {"local", ""}, {"local", "a/b"}, {"id/sub", ""},
	} {
		raw := strings.Replace(piList, pair[0], pair[1], 1)
		if out, err := piModels(script(raw)); !errors.Is(err, errModelList) || out != nil {
			t.Fatal(pair, out, err)
		}
	}
	for _, read := range []func(Wire) ([]models.Option, error){piModels, claudeModels, codexModels} {
		w := &failSend{replay: script("")}
		if v, e := read(w); !errors.Is(e, injected) || v != nil {
			t.Fatal(v, e)
		}
	}
	w := script("")
	for _, a := range []adapter{{binary: "other", env: []string{"HOME=/h"}, transport: w}, {binary: "pi", env: []string{"HOME=rel"}, transport: w}} {
		if _, err := a.readModels(t.Context()); err == nil || w.calls != 0 {
			t.Fatal(err, w.calls)
		}
	}
}

func TestModelDiscoveryDistinguishesTransportAndPayloadErrors(t *testing.T) {
	for _, reader := range []func(Wire) ([]models.Option, error){piModels, claudeModels, agyModels} {
		if got, err := reader(script("")); !errors.Is(err, io.EOF) || got != nil {
			t.Fatal(got, err)
		}
	}
	failure := rpcFailure{Method: "model/list", Code: -32600}
	if v, err := codexModels(script(codexReady + `{"id":2,"error":{"code":-32600}}`)); err != failure || v != nil {
		t.Fatal(err, v)
	}
	if got, err := codexModels(script(codexReady + `{"id":2,"result":{"data":[],"nextCursor":"next"}}`)); !errors.Is(err, io.EOF) || got != nil {
		t.Fatal(got, err)
	}
}

func TestCodexModelPageLimits(t *testing.T) {
	for _, n := range []int{1024, 1025} {
		frame := codexReady + `{"id":2,"result":{"data":[` + strings.Repeat("{},", n-1) + `{}]}}`
		got, err := codexModels(script(frame))
		if (err == nil) != (n == 1024) || err == nil && len(got) != n || err != nil && got != nil {
			t.Fatal(n, len(got), err)
		}
	}
	for _, tc := range []struct {
		pages, size  int
		repeated, ok bool
	}{
		{32, 4, false, true}, {33, 4, false, false}, {1, 4096, false, true}, {1, 4097, false, false}, {2, 4, true, false},
	} {
		var s strings.Builder
		s.WriteString(codexReady)
		for i := range tc.pages {
			key := strings.Repeat("a", tc.size)
			if !tc.repeated {
				key = fmt.Sprintf("%0*d", tc.size, i)
			}
			fmt.Fprintf(&s, `{"id":%d,"result":{"data":[],"nextCursor":%q}}`, i+2, key)
		}
		fmt.Fprintf(&s, `{"id":%d,"result":{"data":[]}}`, tc.pages+2)
		if _, err := codexModels(script(s.String())); (err == nil) != tc.ok || err != nil && !errors.Is(err, errModelList) {
			t.Fatal(tc, err)
		}
	}
}

type modelTimeout struct{ t *testing.T }

func (m modelTimeout) Exchange(ctx context.Context, _ Launch, _ func(Wire) error) error {
	deadline, ok := ctx.Deadline()
	if left := time.Until(deadline); !ok || left != 15*time.Second {
		m.t.Fatal(deadline)
	}
	return injected
}

func TestModelCheckHasAShortDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c, _ := New(modelTimeout{t}, []string{"HOME=/p"}).Resolve("agy", "")
		if v, err := c.ReadModels(t.Context()); !errors.Is(err, injected) || v != nil {
			t.Fatal(v, err)
		}
	})
}
