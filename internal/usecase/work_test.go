package usecase

import (
	"reflect"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/history"
)

func TestWorkRecordsCommandsFilesAndNotes(t *testing.T) {
	long := "cat > run.sh <<'E'\n" + strings.Repeat("手順\n", 400)
	log := activity.Log{
		Items: []activity.Item{
			{Number: 1, Kind: activity.Command}, {Number: 2, Kind: activity.Edit}, {Number: 3, Kind: activity.Edit}, {Number: 4, Kind: activity.Command, ExitCode: new(1)},
			{Number: 5, Kind: activity.Command}, {Number: 6, Kind: activity.Command}, {Number: 7, Kind: activity.Edit}, {Number: 8, Kind: activity.Read},
		},
		Headings: map[int]activity.Heading{2: {Subject: "a.go"}, 3: {Subject: "a.go"}, 8: {Subject: "b.go"}},
		Scripts:  map[int]string{1: "make test", 4: "make test", 5: "deploy --token abcd", 6: long},
		Thoughts: []activity.Thought{{Text: "private reasoning"}, {Text: " The script is in kit/ \n", Narration: true}, {Text: "password=" + "correcthorse", Narration: true}, {Text: "Next I check the port"}},
	}
	turn := domain.Turn{Prompt: "Measure it", Status: domain.Completed, Reply: agent.Result{Activity: log}}
	w := workOf(turn)
	if len(w.Commands) != 2 || len(w.Commands[1].Run) > maxWorkCommand || !strings.HasSuffix(w.Commands[1].Run, "…") {
		t.Fatal(w)
	}
	w.Commands = w.Commands[:1]
	want := history.Work{Request: "Measure it", Commands: []history.Command{{Run: "make test", Exit: 1}}, Edited: []string{"a.go"}, Notes: []string{"The script is in kit/"}, Withheld: 1}
	if !reflect.DeepEqual(w, want) {
		t.Fatal(w)
	}
	// An unfinished turn has no answer that tells how far it came.
	turn.Status, turn.Prompt = domain.Interrupted, "use password="+"correcthorse"
	if w := workOf(turn); w.Request != "" || len(w.Notes) != 2 || w.Notes[1] != "Next I check the port" {
		t.Fatal(w)
	}
	if got := recentWork([]domain.Turn{{Prompt: "1"}, {Prompt: "2"}, {Prompt: "3"}, {Prompt: "4"}}); len(got) != 3 || got[0].Request != "2" {
		t.Fatal(got)
	}
}

func TestWorkWithholdsCredentials(t *testing.T) {
	for _, bad := range []string{
		"curl -u alice:hunter2 https://example.com", "curl --user=alice:hunter2 x", "tool --password hunter2", "tool --api-key=abc", "x --auth-token 'abc'",
		"sshpass -p hunter2 ssh host", "mysql -h db -phunter2 app", "DB_PASS=hunter2 ./run", "export SERVICE_KEY=\"abc\"", "curl -H 'Authorization: " + "Bearer abc' x",
	} {
		if !unsafeWork(bad) {
			t.Errorf("kept %q", bad)
		}
	}
	for _, fine := range []string{
		"make test", "run --max-tokens 100", "git commit -m 'count tokens per second'", "mkdir -p build", "docker run -u 1000 image", "grep -n password_field a.go", "DB_PASS=$PASS ./run", "ssh -p 22 host",
	} {
		if unsafeWork(fine) {
			t.Errorf("withheld %q", fine)
		}
	}
}
