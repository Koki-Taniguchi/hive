package terminal

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

type connectorList struct {
	list  []Connector
	calls []string
	err   error
}

func (s *connectorList) List(_ context.Context, project, provider string) ([]Connector, error) {
	s.calls = append(s.calls, "list "+project+" "+provider)
	return slices.Clone(s.list), s.err
}

func (s *connectorList) Allow(_ context.Context, project string, all bool, provider string, c Connector, on bool) error {
	s.calls = append(s.calls, fmt.Sprint(project, " ", provider, " ", c.ID, " all=", all, " on=", on))
	if c.ID == "broken" {
		return errors.New("cannot save")
	}
	return nil
}

func TestConnectorMenu(t *testing.T) {
	servers := []MCPServer{{Name: "local", State: "configured"}}
	c, out := mcpClient(&servers, func(context.Context, []string) error { return nil })
	run := func(store *connectorList, keys string) []string {
		out.Reset()
		c.Connectors = store
		c.handleMCP(t.Context(), dialogue{dir: "/p"}, "", lineinput.New(strings.NewReader(keys), out))
		return store.calls
	}
	const down = "\x1b[B"
	store := &connectorList{list: []Connector{{ID: "d", Name: "Drive"}, {ID: "m", Name: "Mail", NeedsAuth: true}}}
	// Allow here, allow everywhere, turn off here, turn off everywhere.
	got := run(store, "claude\r"+"Drive\r\r"+"Drive\r"+down+"\r"+"Drive\r\r"+"Drive\r"+down+"\r"+"\x1b")
	want := []string{"list /p claude", "/p claude d all=false on=true", "/p claude d all=true on=true", "/p claude d all=false on=false", "/p claude d all=true on=false"}
	if !slices.Equal(got, want) {
		t.Fatalf("%q\n%s", got, out)
	}
	for _, text := range []string{"Claude connectors", "on (this project)", "off (this project)", "needs sign-in"} {
		if !strings.Contains(out.String(), text) {
			t.Error("missing", text)
		}
	}
	run(&connectorList{list: store.list}, "claude\rMail\r\x1b")
	if !strings.Contains(out.String(), "Sign in to Mail at https://claude.ai") {
		t.Fatal(out)
	}
	if run(&connectorList{}, "Codex\r\x1b"); !strings.Contains(out.String(), "No connectors found") {
		t.Fatal(out)
	}
	if run(&connectorList{err: errors.New("not signed in")}, "Codex\r\x1b"); !strings.Contains(out.String(), "not signed in") {
		t.Fatal(out)
	}
	if run(&connectorList{list: []Connector{{ID: "broken", Name: "X"}}}, "Codex\rX\r\r\x1b"); !strings.Contains(out.String(), "cannot save") {
		t.Fatal(out)
	}
	if state, actions := (Connector{User: true, NeedsAuth: true, Effective: true}).status(); state != "on" || len(actions) != 2 {
		t.Fatal(state, actions)
	}
}
