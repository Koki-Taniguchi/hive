package host

import (
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestOnlyTheSubmittedTurnCanStart(t *testing.T) {
	for _, op := range []Op{Send, Follow, Steer} {
		for _, thread := range []string{"", "existing"} {
			for _, key := range []string{"", "request"} {
				q := Request{Op: op, Submit: usecase.Submit{Thread: thread, Key: key}}
				for _, id := range []string{"", "existing", "request", "other"} {
					for _, run := range []string{"", "request", "other"} {
						e := domain.Effect{Thread: id, Key: run}
						rightThread := thread == "" && id == "request" || thread == "existing" && id == "existing"
						want := op == Send && key == "request" && run == "request" && rightThread
						if q.MatchesStart(e) != want {
							t.Fatal(op, thread, key, e, want)
						}
					}
				}
			}
		}
	}
}
