package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
)

func TestRewindAndForkNameTheMissingTurn(t *testing.T) {
	_, _, err := ancestry{turns: []domain.Turn{{Key: "one"}}, inheritable: 1}.planRewind(domain.Thread{ID: "id"}, "other", Rewind{}, "/home")
	_, _, empty := ancestry{}.planRewind(domain.Thread{ID: "id"}, "one", Rewind{}, "/home")
	fork := ancestry{turns: []domain.Turn{{Key: "one"}}, inheritable: 1}.applyFork(&domain.Thread{}, domain.Thread{ID: "id"}, Submit{AtTurn: "other"})
	for _, err := range []error{err, empty, fork, (&Service{}).Rewind(t.Context(), "id", "not/a/key", Rewind{})} {
		if !errors.Is(err, domain.ErrMissing) || err.Error() != "turn not found" {
			t.Error(err)
		}
	}
	if err := (&Service{}).Rewind(t.Context(), "not/an/id", "one", Rewind{}); err != domain.ErrMissing {
		t.Error(err)
	}
}
