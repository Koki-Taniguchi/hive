package usecase

import (
	"slices"
	"strings"
	"testing"
)

func TestStepWarningsAreBoundedPlainText(t *testing.T) {
	got := boundWarnings([]string{"a\nb\u202e\x1b", " ", strings.Repeat("x", maxStepWarningBytes+1)})
	if !slices.Equal(got, []string{"a b", strings.Repeat("x", maxStepWarningBytes)}) {
		t.Fatal(got)
	}
	if got := boundWarnings(slices.Repeat([]string{"x"}, maxStepWarnings+1)); len(got) != maxStepWarnings {
		t.Fatal(len(got))
	}
}
