package agent

import (
	"strings"
	"testing"
)

func TestGuidancePreservesCurrentUserMessage(t *testing.T) {
	for _, tt := range []struct{ user, project, want string }{
		{"", "", "now"},
		{"x", "", "User instructions for all projects:\nx\n\nCurrent user message:\nnow"},
		{"", "y", "User instructions for this project:\ny\n\nCurrent user message:\nnow"},
		{"x", "y", "User instructions for all projects:\nx\n\nUser instructions for this project:\ny\n\nCurrent user message:\nnow"},
	} {
		got := WithInstructions("now", tt.user, tt.project)
		if got != tt.want {
			t.Fatal(got)
		}
		text := (Request{Prompt: got, Context: "quoted history"}).Text()
		if !strings.HasPrefix(text, ContextLabel) || !strings.HasSuffix(text, tt.want) {
			t.Fatal(text)
		}
	}
}
