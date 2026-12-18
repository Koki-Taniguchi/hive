package terminal

import (
	"reflect"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func TestDiffUsesSameSelectionAsGitCommand(t *testing.T) {
	for _, tc := range []struct {
		line, key string
		args      []string
		want      domain.Inspection
	}{
		{"/diff --source working", "", []string{"--source", "working", "t"}, domain.Inspection{Action: "diff", Source: "working"}},
		{`/diff --source base --revision main --path "src/test file.go"   --search "func main" --ignore-space`, "",
			[]string{"--source", "base", "--revision", "main", "--path", "src/test file.go", "--search", "func main", "--ignore-space", "t"},
			domain.Inspection{Action: "diff", Source: "base", Revision: "main", Path: "src/test file.go", Search: "func main", IgnoreSpace: true}},
		{"/diff --source commit --revision HEAD~1", "", []string{"--source", "commit", "--revision", "HEAD~1", "t"},
			domain.Inspection{Action: "diff", Source: "commit", Revision: "HEAD~1"}},
		{`/diff --path $(name) --search "a ""quote""" run`, "run", []string{"--path", "$(name)", "--search", `a "quote"`, "t", "run"},
			domain.Inspection{Action: "diff", Source: "turn", Path: "$(name)", Search: `a "quote"`}},
		{"/diff -- -run", "-run", []string{"t", "-run"}, domain.Inspection{Action: "diff", Source: "turn"}},
	} {
		t.Run(tc.line, func(t *testing.T) {
			d := dialogue{id: "t", provider: "pi"}
			before := d
			want := host.Request{Op: host.Inspect, Thread: "t", Key: tc.key, Inspection: tc.want}
			got, err := d.threadCommand(split(tc.line))
			if err != nil || d != before || !reflect.DeepEqual(got, want) {
				t.Fatal(got, err, d)
			}
			cmd, machine, err := parse(nil, append([]string{"git", "diff"}, tc.args...))
			if err != nil || machine || !reflect.DeepEqual(cmd, want) {
				t.Fatal(cmd, machine, err)
			}
		})
	}
}

func TestInvalidDiffDoesNotSelectAnotherConversation(t *testing.T) {
	for _, arg := range []string{
		"--json", "--source wrong", "--revision main", "--source commit", "--source turn",
		"--source base turn", "--source working turn", "--source turn --revision main turn",
		"foreign turn", "--unknown", "--path", `--path "unterminated`, "run\nother", "bad/id", `""`,
	} {
		d := dialogue{id: "current"}
		before := d
		q, err := d.threadCommand("/diff", arg)
		if err == nil || !reflect.DeepEqual(q, host.Request{}) || d != before {
			t.Error(arg, q, err, d)
		}
	}
	for _, args := range [][]string{
		{"diff", ""}, {"diff", "bad/id"}, {"diff", "th", "bad/id"}, {"diff", "th", "turn", "extra"},
		{"diff", "--source", "commit", "th"}, {"diff", "--source", "wrong", "th"}, {"diff", "--source", "commit", "--revision", "a", "th", "turn"},
	} {
		q, _, err := parse(nil, append([]string{"git"}, args...))
		if err == nil || q.Op != "" {
			t.Error(args, q, err)
		}
	}
}
