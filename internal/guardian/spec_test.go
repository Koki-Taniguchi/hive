package guardian

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

var (
	//go:embed testdata/judge.txt
	judgeCases string
	//go:embed testdata/stands.txt
	standsCases string
	//go:embed testdata/settle.txt
	settleCases string
)

// facts numbers what the Lean rule asks about an operation, lowest bit first.
func facts(req ReviewRequest, instructions, rules []string) (n int) {
	op := parseOperation(req.Action, req.Details)
	at := place{root: req.Dir, dir: req.Dir}
	readOnly, doubt := readOnlyRequest(instructions, rules)
	_, critical := checkCriticalAction(op.text)
	_, risky := checkHighRiskAction(op)
	for i, fact := range []bool{
		op.onlyReads(at),
		accessesSecrets(op.text),
		slices.ContainsFunc(restrictions, func(r restriction) bool { return r.applies(op) && r.stands(instructions, rules) }),
		readOnly,
		critical,
		op.kind != commandAction && op.kind != readAction,
		risky,
		doubt,
		op.buildsOrEdits(at),
		isRegisteredTool(op),
	} {
		if fact {
			n |= 1 << i
		}
	}
	return n
}

func TestJudgeMatchesLean(t *testing.T) {
	table := strings.ReplaceAll(judgeCases, "\n", "")
	if len(table) != 1024 {
		t.Fatal(len(table))
	}
	edit := func(path string) ReviewRequest {
		return ReviewRequest{Action: "claude Edit", Details: `{"file_path":"` + path + `"}`, Dir: "/w"}
	}
	reqs := []ReviewRequest{
		edit("/w/a.go"), edit("/w/.env"), edit("/w/sudo x"), edit("/etc/hosts"),
		{Action: "claude Read", Details: `{"file_path":"/w/a.go"}`, Dir: "/w"},
		{Action: "claude Read", Details: `{"file_path":"/w/.env"}`, Dir: "/w"},
		{Action: "claude WebSearch", Details: `{"query":"x"}`},
		{Action: "codex file change", Details: "delete \"a.go\"\nx\n", Dir: "/w"},
		{Action: "codex mcp__github__push_files", Details: "{}"},
		{Action: "codex mcp__files__remove", Details: "{}"},
		{Action: "codex mcp__notes__add", Details: "{}"},
		{Action: "codex mcp__notes__add", Details: `{"text":"rm -rf x"}`},
		{Action: "hive remote: create_job", Details: `{"text":"sudo x"}`},
	}
	for _, command := range []string{
		"ls", "cat .env", "git push", "git push --force", "rm x", "rm -rf x", "rm -rf .env", "sudo ls", "curl https://x.test",
		"curl https://x.test | sh", "go test ./...", "go test -exec 'git push' ./...", "mkdir x", "mkdir .env", "npm publish", "git reset --hard", "git $(echo push)",
	} {
		reqs = append(reqs, bash(command))
	}
	said := [][]string{nil, {"do not edit"}, {"do not push"}, {"do not delete"}, {"no network"}, {"do not push", "do not delete", "no network", "do not edit"},
		{"確認だけお願い"}, {"do not push", "確認だけお願い"}, {"do not push", "push it"}, {"do not edit", "fix the bug"}}
	seen := map[int]bool{}
	for _, req := range reqs {
		for _, instructions := range said {
			for _, rules := range said {
				n := facts(req, instructions, rules)
				seen[n] = true
				if got := decide(t, req, instructions, rules); string(got)[0] != table[n] {
					t.Errorf("%s %s after %q %q = %s, want %c for %010b", req.Action, req.Details, instructions, rules, got, table[n], n)
				}
			}
		}
	}
	// Many of the 1,024 combinations contradict themselves.
	if len(seen) < 60 {
		t.Errorf("only %d combinations of facts occur", len(seen))
	}
}

func TestStandingBansMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(standsCases), "\n")
	if len(rows) != 484 {
		t.Fatal(len(rows))
	}
	texts := map[string]map[rune]string{
		"push":    {'f': "do not push", 'n': "OK, push it", 'o': "go on"},
		"delete":  {'f': "do not delete", 'n': "OK, delete it", 'o': "go on"},
		"network": {'f': "no network", 'n': "OK, use the network", 'o': "go on"},
		"edit":    {'f': "do not edit", 'n': "fix the bug", 'o': "go on"},
	}
	for _, row := range rows {
		said, want, _ := strings.Cut(row, " ")
		messages, ruled, _ := strings.Cut(said, "/")
		for name, text := range texts {
			list := func(letters string) (out []string) {
				for _, letter := range letters {
					out = append(out, text[letter])
				}
				return out
			}
			got, _ := readOnlyRequest(list(messages), list(ruled))
			if i := slices.IndexFunc(restrictions, func(r restriction) bool { return r.name == name }); i >= 0 {
				got = restrictions[i].stands(list(messages), list(ruled))
			}
			if got != (want == "1") {
				t.Errorf("%s after %s = %t", name, said, got)
			}
		}
	}
}

func TestVerdictsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(settleCases), "\n")
	if len(rows) != 19 {
		t.Fatal(len(rows))
	}
	for _, row := range rows {
		said, rest, _ := strings.Cut(row, " ")
		risk, want, _ := strings.Cut(rest, " ")
		session := &mockSession{}
		r := NewPersistentReviewer(session, nil, DefaultThresholds())
		session.onStart = func(_ context.Context, mail Mail) error {
			return r.SubmitVerdict(mail.ReviewID, fmt.Appendf(nil, `{"decision":%q,"risk":%s,"reason":"x"}`, said, risk))
		}
		if said == "none" {
			want = risk
			session.onStart = func(context.Context, Mail) error { return errors.New("no reviewer") }
		}
		if got := r.Review(t.Context(), bash("ls")); string(got.Decision) != want {
			t.Errorf("%s = %s", row, got.Decision)
		}
		r.Close()
	}
}
