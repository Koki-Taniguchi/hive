package domain

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestValidateGoalAcceptsProse(t *testing.T) {
	for _, text := range []string{
		"", "Fix the login form", strings.Repeat("x", MaxGoalBytes),
		"Rotate the API token without downtime", "token: rotation bug", "Hide secrets & <passwords> in logs",
		"トークン: 有効期限を30分にする", "パスワード認証を直す 🧑‍💻", "max_tokens=4096 for every model",
		"Revert 853aa1a0c17d66a7acdaed70ab1a593f9948853a", "Finish the task-alignment-tracking-support-2 branch",
		"Wrap sk-learn-compatible-estimators", "Bearer authentication-support for webhooks", "Read https://example.com:8080/docs@v2",
		"Explain HTTP Basic authentication and Bearer tokens", "Document the 'Authorization: Basic' header format",
		"Support X-API-Key headers", "Cookie: support multiple values", "Test if token==expected",
		"Rename TestCompactAndInheritVisibleHistoryAcrossForks2",
		"Basic dTpwA",
		"token: ab12c", "token: 123456", "token: abcdef",
		"AbcdefghIjklmnopQrstuvwxYzabc123", "ABCDEFGHIJKLMNOPQRSTUVWXYZ123456",
	} {
		if err := ValidateGoal(text); err != nil {
			t.Errorf("%q: %v", text, err)
		}
	}
}

func TestContainsSecretChecksHeadersAndLiteralValues(t *testing.T) {
	basic := base64.StdEncoding.EncodeToString([]byte("u:p"))
	for _, text := range []string{
		"Authorization: Basic " + basic,
		"Proxy-Authorization: bAsIc " + basic,
		"Basic " + base64.StdEncoding.EncodeToString([]byte("demo:dummy")),
		"Basic " + base64.RawStdEncoding.EncodeToString([]byte(":secret")),
		`{"authorization":"Bearer ` + "dummy" + `"}`,
		"curl -H 'Authorization: token " + "dummy'",
		"Authorization: Digest username=" + `"demo", response="dummy"`,
		"Authorization: ApiKey " + "dummy",
		"X-API-Key: " + "dummy",
		"X-Auth-Token: " + "dummy",
		"Cookie: session=" + "dummy",
		`Cookie: session="dummyvalue"`,
		`Cookie: empty=; session="dummyvalue"`,
		`{"Cookie": "  session = dummyvalue"}`,
		"Set-Cookie: sid=" + "dummy; HttpOnly",
		`Set-Cookie: sid = 'dummyvalue'; HttpOnly`,
		"set-cookie :\t__Host-session\t= \"dummy\"; Secure",
		"API_KEY=" + "dummyvalue",
		"client_secret = " + "'dummyvalue'",
		`"password": "` + "dummyvalue" + `"`,
		"access_token=" + "dummyvalue",
		`DB_PASSWORD="` + `one two three four"`,
		`DB_PASSWORD="` + `I'm here"`,
		`DB_PASSWORD='` + `a "b" c'`,
		`DB_PASSWORD='` + `a \z'`,
		`DB_PASSWORD="` + `a \"b\" c"`,
		"API_KEY=\u200e" + `"dummyvalue"`,
		"API_KEY=\ufffd" + `"dummyvalue"`,
		"API_KEY=\u200b" + "dummyvalue",
		"redis://:" + "dummy@localhost",
		"redis://:\ufffd@localhost",
		"ghp_" + strings.Repeat("a", 36),
		"sk-proj-" + strings.Repeat("a", 24),
		"sk-custom-token-value-1",
		"Bearer " + strings.Repeat("a", 20),
		"Bearer token-with-dots.v1-abc",
		"トークン＝dummyvalue",
		"token: a12345",
		"token: abcde1",
		"AbcdefghIjklmnopQrstuvwxYzab1234",
	} {
		if !ContainsSecret("Please diagnose this request:\n"+text+"\nThanks") || ValidateGoal(text) == nil {
			t.Errorf("missed credential in %q", text)
		}
	}
	for _, tc := range []struct {
		text string
		want bool
	}{
		{"API_KEY=\x00dummyvalue", true},
		{"pass\nword=dummyvalue", false},
		{"pass\tword=dummyvalue", false},
	} {
		if got := ContainsSecret(tc.text); got != tc.want {
			t.Errorf("ContainsSecret(%q) = %v, want %v", tc.text, got, tc.want)
		}
	}
}

func TestValidateGoalRejectsUnsafeText(t *testing.T) {
	for want, items := range map[string][]string{
		"exceeds 2048 bytes": {strings.Repeat("x", MaxGoalBytes+1), strings.Repeat("界", 683)},
		"UTF-8":              {"bad\xff"},
		"blank":              {" ", "　"},
		"one line": {"\x00a", "two\nlines", "tab\there", "esc\x1b[31m", "c1\u0085", "nul\x00", "bidi\u202e", "mark\u200f",
			"isolate\u2066", "line\u2028", "paragraph\u2029"},
		"credential": {
			"use sk-" + "proj-abcdefgh12345678", "use sk_" + "live_abcdefgh12345678", "push with ghp_" + strings.Repeat("a1", 12),
			"github_" + "pat_" + strings.Repeat("a1", 12), "glpat-" + strings.Repeat("a1", 9), "npm_" + strings.Repeat("a1", 18),
			"xoxb-" + "1234567890-abc", "AKIA" + "ABCDEFGHIJKLMN12", "AIza" + strings.Repeat("a1", 18),
			"eyJ" + "hbGciOiJIUzI1NiJ9.eyJzdWIiOiIx", "Authorization: Bearer " + strings.Repeat("a1", 10),
			"-----BEGIN RSA " + "PRIVATE KEY-----", "postgres://admin:" + "hunter@db/app", "password=" + "correcthorse",
			"password: " + "hunter22", "トークン：" + "abc12345", `"api_key": "` + `abc12345"`,
			"deploy with " + strings.Repeat("aB3x", 8),
		},
	} {
		for _, text := range items {
			if err := ValidateGoal(text); err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%q: %v, want %q", text, err, want)
			} else if want == "credential" && strings.Contains(err.Error(), text) {
				t.Errorf("error repeats the credential: %v", err)
			}
		}
	}
}

func TestInitialGoalNeedsANewConversation(t *testing.T) {
	c := Submission{Key: "k", Project: "/p", Text: "x", InitialGoal: "Ship the parser"}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.InitialGoal = "two\nlines"
	if c.Validate() == nil {
		t.Fatal("accepted an invalid goal")
	}
	c.Project, c.Thread, c.InitialGoal = "", "root", "Ship the parser"
	if c.Validate() == nil {
		t.Fatal("changed the goal of an existing conversation")
	}
}

func TestGoalRevisionNeverRepeats(t *testing.T) {
	var th Thread
	th.DropGoal()
	if th != (Thread{}) {
		t.Fatal(th)
	}
	th.PinGoal("  Ship the parser ")
	if th.Goal != "Ship the parser" || th.ShadowGoal(true) != 1 || th.ShadowGoal(false) != 0 {
		t.Fatal(th)
	}
	th.GoalDelivered = 1
	th.DropGoal()
	if th != (Thread{GoalRevision: 2}) || th.ShadowGoal(true) != 0 {
		t.Fatal(th)
	}
	proposalOnly := Thread{GoalProposal: "Pending", GoalReason: "Why", GoalRevision: 1}
	proposalOnly.DropGoal()
	if proposalOnly != (Thread{GoalRevision: 2}) {
		t.Fatal(proposalOnly)
	}
}

func TestInitialGoalClearIsExclusive(t *testing.T) {
	c := Submission{Key: "k", Project: "/p", Text: "work", InitialGoalCleared: true}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
	c.InitialGoal = "Ship the parser"
	if c.Validate() == nil {
		t.Fatal("accepted both set and clear")
	}
	c.InitialGoal, c.Project, c.Thread = "", "", "existing"
	if c.Validate() == nil {
		t.Fatal("cleared an existing thread at admission")
	}
}

func TestGoalDraftTransitions(t *testing.T) {
	var th Thread
	unchanged := func(goal, reason string) {
		t.Helper()
		before := th
		if th.ApplyGoalDraft(goal, reason) || th != before {
			t.Fatal(th)
		}
	}
	unchanged("", "")
	unchanged("not\nsafe", "")
	unchanged("safe", "bad\x1b")
	if !th.ApplyGoalDraft(" Ship ", "") || th.Goal != "Ship" || !th.GoalAuto || th.GoalRevision != 1 {
		t.Fatal(th)
	}
	unchanged("Ship ", "same")
	unchanged("Test", "")
	unchanged("Test", " ")
	unchanged("Test", "password="+"correcthorse")
	// An automatic goal follows the conversation, even past a proposal that an
	// earlier version left behind.
	auto := th
	auto.GoalProposal, auto.GoalReason = "Old", "Old reason"
	if auto.GoalPending() || !auto.ApplyGoalDraft(" Next ", "Moved on") || auto.Goal != "Next" || !auto.GoalAuto || auto.GoalProposal != "" || auto.GoalReason != "" || auto.GoalRevision != 2 {
		t.Fatal(auto)
	}
	th.GoalAuto = false
	if !th.ApplyGoalDraft(" Test ", " Scope changed ") || th.GoalProposal != "Test" || th.GoalReason != "Scope changed" || th.GoalDelivered != 0 {
		t.Fatal(th)
	}
	if !th.GoalPending() {
		t.Fatal(th)
	}
	unchanged("Replace", "different")
	th.PinGoal("")
	if !th.GoalCleared || th.GoalAuto || th.GoalProposal != "" || th.GoalReason != "" || th.GoalRevision != 3 {
		t.Fatal(th)
	}
	unchanged("Again", "")
	th.DropGoal()
	if th != (Thread{GoalRevision: 4}) {
		t.Fatal(th)
	}
	th.PinGoal("Manual")
	th.ApplyGoalDraft("Suggestion", "new scope")
	th.PinGoal("Other")
	if th.GoalProposal != "" || th.GoalReason != "" || th.GoalAuto || th.GoalCleared || th.GoalRevision != 7 {
		t.Fatal(th)
	}
	if th.ResolveGoal(true, 7) != ErrGoalChanged {
		t.Fatal("accepted absent proposal")
	}
	th.GoalProposal = "bad\ntext"
	if th.ResolveGoal(true, 7) == nil || th.Goal != "Other" {
		t.Fatal(th)
	}
}

func TestGoalResolutionTracksDeliveredReminder(t *testing.T) {
	var th Thread
	th.PinGoal("Original")
	th.GoalDelivered = th.GoalRevision
	th.ApplyGoalDraft("First proposal", "First change")
	if th.GoalDelivered != 2 || th.GoalRevision != 2 {
		t.Fatal(th)
	}
	if err := th.ResolveGoal(false, 2); err != nil || th.Goal != "Original" || th.GoalProposal != "" || th.GoalReason != "" || th.GoalDelivered != 3 || th.GoalRevision != 3 {
		t.Fatal(th, err)
	}
	th.ApplyGoalDraft("Second proposal", "Second change")
	if err := th.ResolveGoal(true, 2); err != ErrGoalChanged || th.GoalProposal != "Second proposal" {
		t.Fatal(th, err)
	}
	if err := th.ResolveGoal(true, 4); err != nil || th.Goal != "Second proposal" || th.GoalDelivered != 4 || th.GoalRevision != 5 {
		t.Fatal(th, err)
	}
	// Undelivered and stale delivered revisions must not advance on proposal edits.
	undelivered := Thread{Goal: "Manual"}
	if !undelivered.ApplyGoalDraft("Proposed", "Reason") || undelivered.GoalDelivered != 0 || undelivered.GoalRevision != 1 {
		t.Fatal(undelivered)
	}
	stale := Thread{Goal: "Second", GoalRevision: 2, GoalDelivered: 1}
	if !stale.ApplyGoalDraft("Proposed", "Reason") || stale.GoalDelivered != 1 || stale.GoalRevision != 3 {
		t.Fatal(stale)
	}
}
