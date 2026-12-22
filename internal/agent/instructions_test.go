package agent

import "testing"

func TestGuidancePreservesCurrentUserMessage(t *testing.T) {
	for _, tt := range []struct{ user, project, want string }{
		{"", "", "now"},
		{"x", "", "User instructions for all projects:\nx\n\nCurrent user message:\nnow"},
		{"", "y", "User instructions for this project:\ny\n\nCurrent user message:\nnow"},
		{"x", "y", "User instructions for all projects:\nx\n\nUser instructions for this project:\ny\n\nCurrent user message:\nnow"},
	} {
		r := Request{Instructions: Instructions(tt.user, tt.project), Prompt: "now"}
		if got := r.Text(); got != tt.want {
			t.Fatal(got)
		}
		// Only the text after the instructions differs between turns.
		r.Context = "quoted history"
		if got, want := r.Text(), r.Instructions+ContextLabel+"quoted history\n\nCurrent user message:\nnow"; got != want {
			t.Fatal(got)
		}
	}
}
