package provider

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

const piLocalEntry = `{"api":"openai-completions","baseUrl":"http://127.0.0.1:61999/v1","models":[{"id":"test/demo"}]}`

func piLocalConfig(entry string) []byte { return []byte(`{"providers":{"local":` + entry + `}}`) }

func keylessIDs(config, auth []byte) map[string][]string {
	found := map[string][]string{}
	for name, p := range PiKeyless(config, auth) {
		for _, m := range p.Models {
			found[name] = append(found[name], m.ID)
		}
	}
	return found
}

func TestPiKeylessProviders(t *testing.T) {
	want := map[string][]string{"local": {"test/demo"}}
	edit := func(old, text string) string { return strings.Replace(piLocalEntry, old, text, 1) }
	for _, entry := range []string{
		piLocalEntry,
		edit("127.0.0.1:61999/v1", "localhost"),
		edit("http://127.0.0.1:61999/v1", "https://[::1]:8080/"),
		edit(`"api"`, `"authHeader":false,"api"`),
		`{"baseUrl":"http://localhost:1","models":[{"id":"test/demo","api":"openai-responses","baseUrl":"http://localhost:2"}]}`,
		edit(`]}`, `,{"id":"draw","type":"image","api":"openai-images"},{"id":"other","api":"google-vertex"}]}`),
		edit(`]}`, `],"modelOverrides":{"test/demo":{"name":"Demo"}}}`),
	} {
		if got := keylessIDs(piLocalConfig(entry), []byte(`{"remote":{"type":"api_key","key":"real"}}`)); !reflect.DeepEqual(got, want) {
			t.Error(entry, got)
		}
	}
	commented := "\ufeff{ // \"local\" server\n\"providers\": {\"local\": {\"api\": \"openai-completions\", \"baseUrl\": \"http://localhost:1/v1\", // default\n" +
		`"name": "a // \" ,] b", "models": [{"id": "test/demo"}, ], }, }}`
	if got := keylessIDs([]byte(commented), []byte("\ufeff{}")); !reflect.DeepEqual(got, want) {
		t.Fatal(got)
	}
}

func TestPiKeylessRejectsAuthenticatedProviders(t *testing.T) {
	for _, field := range []string{
		`"apiKey":"real"`, `"apiKey":"$TOKEN"`, `"apiKey":"!op read"`, `"apiKey":""`, `"apiKey":null`,
		`"oauth":"radius"`, `"headers":{"X-Api-Key":"real"}`, `"headers":{}`, `"authHeader":true`, `"authHeader":"no"`,
		`"modelOverrides":{"x":{"headers":{"A":"b"}}}`, `"modelOverrides":{"x":{"headers":null}}`, `"imageModelOverrides":{"x":{"headers":{"A":"b"}}}`, `"classifierModelOverrides":{"x":{"headers":{"A":"b"}}}`,
	} {
		if got := keylessIDs(piLocalConfig(`{`+field+`,`+piLocalEntry[1:]), []byte(`{}`)); len(got) != 0 {
			t.Error(field, got)
		}
	}
	for _, auth := range []string{`{"local":{"type":"api_key","key":"real"}}`, `{"local":null}`, `[]`, `{`, ``} {
		if got := keylessIDs(piLocalConfig(piLocalEntry), []byte(auth)); len(got) != 0 {
			t.Error(auth, got)
		}
	}
	for _, name := range []string{"openai", "OpenRouter", "anthropic", "a/b", "", "__proto__", "a b"} {
		config := strings.Replace(string(piLocalConfig(piLocalEntry)), "local", name, 1)
		if got := keylessIDs([]byte(config), []byte(`{}`)); len(got) != 0 {
			t.Error(name, got)
		}
	}
}

func TestPiKeylessRejectsAmbiguousEndpoints(t *testing.T) {
	const local = "http://127.0.0.1:61999/v1"
	for _, endpoint := range []string{
		"", "https://api.example.com/v1", "http://localhost.example.com", "http://127.0.0.1.example.com", "http://127.0.0.1@example.com/",
		"http://user:key@localhost/v1", "http://localhost:80@example.com", "http://localhost\\\\@example.com", "http://localhost/?key=a", "http://localhost/#a", "http://localhost/%2e",
		"http://0.0.0.0:1", "http://127.1", "http://127.0.0.2", "http://2130706433", "http://0x7f.0.0.1", "http://[::]", "http://[::ffff:127.0.0.1]", "http://192.168.0.2",
		"http://localhost.", "HTTP://localhost", "http://LOCALHOST", " http://localhost", "http://localhost\\n", "ws://localhost", "unix:/tmp/a", "localhost:1", "$HOST", "http://localhost:",
	} {
		entry := strings.Replace(piLocalEntry, local, endpoint, 1)
		if got := keylessIDs(piLocalConfig(entry), []byte(`{}`)); len(got) != 0 {
			t.Errorf("provider %q: %v", endpoint, got)
		}
		if endpoint == "" {
			continue // Pi falls back to the provider's own endpoint.
		}
		entry = strings.Replace(piLocalEntry, `]}`, `,{"id":"other","baseUrl":"`+endpoint+`"}]}`, 1)
		if got := keylessIDs(piLocalConfig(entry), []byte(`{}`)); len(got) != 0 {
			t.Errorf("model %q: %v", endpoint, got)
		}
	}
	for _, config := range []string{
		``, `null`, `{}`, `{"providers":[]}`, `{"providers":{"local":null}}`,
		string(piLocalConfig(strings.Replace(piLocalEntry, `{"id":"test/demo"}`, `{"id":"test/demo","headers":{"A":"b"}}`, 1))),
		string(piLocalConfig(strings.Replace(piLocalEntry, "openai-completions", "bedrock-converse-stream", 1))),
		string(piLocalConfig(strings.Replace(piLocalEntry, `"id":"test/demo"`, `"id":""`, 1))),
		string(piLocalConfig(strings.Replace(piLocalEntry, `"api"`, `"baseUrl":"https://example.com","api"`, 1))),
		string(piLocalConfig(strings.Replace(piLocalEntry, "baseUrl", "BASEURL", 1))),
		`{"providers":{"local":` + piLocalEntry + `,"local":` + piLocalEntry + `}}`,
		`{"providers":{"local":` + piLocalEntry + `,"Local":` + piLocalEntry + `}}`,
	} {
		if got := keylessIDs([]byte(config), []byte(`{}`)); len(got) != 0 {
			t.Error(config, got)
		}
	}
}

func TestPiConfigKeepsOnlySafeFields(t *testing.T) {
	config := `{"providers":{"local":{"api":"openai-completions","baseUrl":"http://localhost:1/v1","name":"secret","extra":"secret",
		"compat":{"supportsDeveloperRole":false,"maxTokensField":"max_tokens","note":"secret","chatTemplateKwargs":{"a":{"$var":"thinking.enabled"},"b":"secret"}},
		"models":[{"id":"m","contextWindow":1},
			{"id":"m","name":"Demo","api":"openai-responses","baseUrl":"http://localhost:2","apiKey":"secret","reasoning":true,"contextWindow":4096,"input":["text","image"],
				"samplingParams":{"temperature":0.5,"user":"secret","stop":["secret"]},"thinkingLevelMap":{"off":null,"high":"high","max":"secret"},"compat":["secret"]},
			{"id":"other"}],
		"modelOverrides":{"m":{"maxTokens":10,"extra":"secret"},"other":{"maxTokens":20}}}}}`
	local := PiKeyless([]byte(config), []byte(`{}`))["local"]
	one, ok := local.Only("m")
	if !ok {
		t.Fatal(local)
	}
	const want = `{"providers":{"local":{"baseUrl":"http://localhost:1/v1",` +
		`"compat":{"chatTemplateKwargs":{"a":{"$var":"thinking.enabled"}},"maxTokensField":"max_tokens","supportsDeveloperRole":false},` +
		`"modelOverrides":{"m":{"maxTokens":10}},` +
		`"models":[{"api":"openai-responses","baseUrl":"http://localhost:2","contextWindow":4096,"id":"m","input":["text","image"],"name":"Demo","reasoning":true,` +
		`"samplingParams":{"temperature":0.5},"thinkingLevelMap":{"high":"high","off":null}}]}}}`
	if got := string(PiConfig(map[string]PiLocal{"local": one})); got != want {
		t.Fatal(got)
	}
	if _, ok := local.Only("absent"); ok || len(local.Models) != 3 {
		t.Fatal(local)
	}
}

func TestPiUsageAlwaysNamesTheProvider(t *testing.T) {
	for id, want := range map[string]string{"m": "local/m", "local/m": "local/local/m"} {
		out, err := script(`{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"s","messageCount":0,"pendingMessageCount":0,"model":{"provider":"local","id":"`+id+`"}}}
		{"type":"response","id":"turn","command":"prompt","success":true}{"type":"agent_settled"}`).run(t, "pi", request(), agent.Hooks{})
		if err != nil || out.Usage.Model != want {
			t.Fatal(out.Usage.Model, err)
		}
	}
}

func TestPiModelsAfterUIRequests(t *testing.T) {
	const requests = `{"type":"extension_ui_request","id":"a","method":"setStatus"}{"type":"extension_ui_request","id":"b","method":"confirm"}`
	w := modelProbe(t, "pi", requests+piList, models.Option{ID: "local/id/sub", Label: "Local"})
	checkWire(t, w.sent, `{"type":"get_available_models","id":"models"}{"type":"extension_ui_response","id":"b","cancelled":true}`)
	if got, err := piModels(&failSend{replay: script(requests), fail: 1}); !errors.Is(err, injected) || got != nil {
		t.Fatal(got, err)
	}
}

func TestPiRejectionIsNeutral(t *testing.T) {
	f := script(`{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"s","messageCount":0,"pendingMessageCount":0}}
	{"type":"response","id":"turn","command":"prompt","success":false,"error":"No API key found for local. Use /login"}`)
	_, err := f.run(t, "pi", request(), agent.Hooks{})
	if err == nil || err.Error() != "pi rejected prompt; check the model and provider configuration" {
		t.Fatal(err)
	}
}

func TestPiDisappearedModelCannotFallBackToAnotherProvider(t *testing.T) {
	for _, name := range []string{"local", "remote"} {
		req := request()
		req.Model = "local/test/demo"
		w := script(`{"type":"response","id":"state","command":"get_state","success":true,"data":{"sessionId":"s","messageCount":0,"pendingMessageCount":0,"model":{"provider":"` + name + `","id":"test/demo"}}}
		{"type":"response","id":"turn","command":"prompt","success":true}{"type":"agent_settled"}`)
		_, err := w.run(t, "pi", req, agent.Hooks{})
		if name == "local" {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || !strings.Contains(err.Error(), "refusing to send") || len(w.sent) != 1 || w.sent[0]["type"] != "get_state" {
			t.Fatalf("mismatched provider received a prompt: %v, %v", w.sent, err)
		}
	}
}
