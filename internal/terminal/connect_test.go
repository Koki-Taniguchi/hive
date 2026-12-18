package terminal

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestConnectionPolicyAfterParsing(t *testing.T) {
	for _, tt := range []struct {
		line        string
		interactive bool
		want        string
	}{
		{"", true, "auto"}, {"resume --last", true, "auto"}, {"-p hello", true, "ordinary"},
		{"--continue -p body", false, "ordinary"}, {"exec prompt", false, "ordinary"},
		{"thread start --detach prompt", false, "auto"}, {"thread send --queue t hello", false, "auto"},
		{"thread send t --detach", false, "ordinary"}, {"thread start --provider --queue hi", false, "ordinary"},
		{"usage", true, "ordinary"}, {"memory list", true, "ordinary"}, {"thread list", true, "ordinary"},
		{"queue resume t", true, "auto"}, {"queue now t req", false, "auto"}, {"queue add t text", false, "auto"},
		{"queue pause t", false, "ordinary"}, {"queue list t", false, "ordinary"},
		{"--wrong", true, ""}, {"thread start --detach", false, ""}, {"--continue", false, ""},
	} {
		got := ""
		c := Client{Projects: fixtureProjects{}, In: strings.NewReader(""), Out: io.Discard, Err: io.Discard, Interactive: tt.interactive,
			Connect: func(ctx context.Context, persist bool) (host.Executor, error) {
				if persist {
					got += "auto"
				} else {
					got += "ordinary"
				}
				return nil, errors.New("probe done")
			}}
		if c.Run(t.Context(), strings.Fields(tt.line)) == 0 || got != tt.want {
			t.Error(tt, got)
		}
	}
	c := Client{Projects: fixtureProjects{}, In: strings.NewReader("/exit\n"), Out: io.Discard, Err: io.Discard, Interactive: true,
		Connect: func(context.Context, bool) (host.Executor, error) {
			return fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) { return host.Response{}, nil }), nil
		}}
	if c.Run(t.Context(), nil) != 0 {
		t.Fatal("interactive bootstrap")
	}
}
