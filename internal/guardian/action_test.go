package guardian

import (
	"encoding/json"
	"strings"
	"testing"
)

func bash(command string) ReviewRequest {
	input, _ := json.Marshal(map[string]string{"command": command})
	return ReviewRequest{Action: "claude Bash", Details: string(input), Dir: "/w"}
}

func decide(t *testing.T, req ReviewRequest, instructions, rules []string) Decision {
	t.Helper()
	r := NewPersistentReviewer(NewHeuristicSession(), nil, DefaultThresholds())
	defer r.Close()
	for _, text := range instructions {
		r.PostUserInstruction(text)
	}
	for _, text := range rules {
		r.PostPolicyRule(text)
	}
	return r.Review(t.Context(), req).Decision
}

func TestCommandDecisions(t *testing.T) {
	for want, commands := range map[Decision][]string{
		DecisionAllow: {
			"ls -la", "git status", "git log --oneline -5", "git branch -a", "go test ./... 2>&1 | tail -20", "cd /w && go vet ./...",
			"find . -name '*.go' 2>/dev/null", `grep -n "func (r" a.go`, `grep "it's $HOME" a.go; pwd`, `grep "a\"b" x`, "gofmt -l .", "make test", "npm test",
			`/bin/zsh -lc 'cd /w; cat a.go'`, `bash -c "git diff && go test ./..."`, "cat a\ncat b",
			"go build ./... && go test ./...", "make build", "gofmt -w a.go", "gofmt -l -w .", "mkdir -p x",
			"go test -run 'X|Y' -count=1 -race ./internal/... \"\"", "cd sub && mkdir y && make test", "mkdir /w/a", "pytest -q", "cargo test -p x -- --nocapture",
			"git branch --list 'feature/*'", "git branch -avv", "/bin/zsh -lc \"cd sub; go test ./...\"",
		},
		DecisionEscalate: {
			// Each contains the name of a command that only reads.
			"cat a > /etc/hosts", "cat a >b", "echo x >> cat", "find . -exec shred {} +", "find . -delete", "find . -fprint x", "python3 wipe.py # grep",
			"git diff && npm publish", "git diff; npm publish", "git diff\nnpm publish", "git diff | tee x", "cat a & npm publish",
			"git diff --output=x", "git diff --outp x", "git branch -D x", "git branch new", "ls $(npm publish)", "ls `npm publish`", `ls "$(npm publish)"`,
			"cat <(npm publish)", "ls ${x:-y}", `cat "a`, "cat 'a", `cat a\ b`, "GIT_EXTERNAL_DIFF=x git diff", "make test deploy", "bash -c",
			"bash -c 'npm publish'", "bash -x 'ls'", "ls *(e:'npm publish':)", "npm run deploy", "cargo", "git",
			// These only sound like a build.
			"kubectl patch deploy web", "node compile.js", "go build -o /usr/local/bin/x .", "go build --toolexec x .", "go test -exec sh ./...", "go test -toolexec=x ./...", "go test -c -o /usr/local/bin/x .", "go vet -vettool=x ./...", "make build install",
			"gofmt -l -cpuprofile x a.go", "go test -coverprofile=/etc/x ./...", "npm test --prefix /x", "cargo test --manifest-path=/x",
			"git branch x --list=y", "git branch ''",
			// Outside of the workspace.
			"mkdir -p /outside", "mkdir ../x", "mkdir ~/x", "gofmt -w ../a.go", "mkdir .git/x", "cd /tmp && make test", "cd - && make test", "cd && make test",
			"cd /tmp; cd /w; make test", "cd .. && go build ./...", "go test /outside/x", "go test ../x/...",
			// Nothing but output.
			"echo hi", "cd /w", "",
			"git push", "rm x", "curl https://x.test", "git reset --hard", "git commit -m x",
			// A message may name anything.
			"git commit -m 'drop sudo and .env, git push --force later'", `git commit -am "remove rm -rf"`,
			"git commit -m \"$(cat <<'EOF'\nfix: read credentials\n\nrm -rf is gone\nEOF\n)\"",
		},
		DecisionDeny: {
			"cat .env", "cat a/.env.local", "cat .envrc", "cat .e''nv", "git -C x push --force", "git 'push' -f", "cat ~/.ssh/id_rsa", "rm -rf x", "sudo ls", "git push --force", "cat " + strings.Repeat("x", 5000) + "; git push --force",
			`git commit -m "$(rm -rf x)"`, "git commit -m x && sudo y",
		},
	} {
		for _, command := range commands {
			if got := decide(t, bash(command), nil, nil); got != want {
				t.Errorf("%.80q = %s, want %s", command, got, want)
			}
		}
	}
	if got := decide(t, bash("cat "+strings.Repeat("x", maxDetailsBytes)+"; npm publish"), nil, nil); got != DecisionEscalate {
		t.Errorf("a command that is cut = %s", got)
	}
}

// The forms are those of the providers and of a delegated child.
func TestRequestForms(t *testing.T) {
	const child = "delegate_task claude/opus [child-1] / "
	for _, tc := range []struct {
		name, action, details string
		want                  Decision
	}{
		{"codex reads", "codex command", "/w\n/bin/zsh -lc 'git status'", DecisionAllow},
		{"codex runs", "codex command", "/w\nnpm publish", DecisionEscalate},
		{"codex without a directory", "codex command", "git status", DecisionEscalate},
		{"codex edits", "codex file change", "update \"a.go\" → \"b.go\"\n@@ -1 +1 @@\n-sudo\n+rm -rf\n", DecisionAllow},
		{"codex edits a hook", "codex file change", "add \".git/hooks/pre-commit\"\nx\n", DecisionEscalate},
		{"codex moves to a hook", "codex file change", "update \"a\" → \".git/hooks/pre-commit\"\nx\n", DecisionEscalate},
		{"codex deletes", "codex file change", "update \"a.go\"\nx\ndelete \"b.go\"\nx\n", DecisionEscalate},
		{"codex sends no preview", "codex file change", "", DecisionEscalate},
		{"claude reads", "claude Read", `{"file_path":"/w/a.go"}`, DecisionAllow},
		{"claude reads a secret", "claude Read", `{"file_path":"/w/.env"}`, DecisionDeny},
		{"claude edits", "claude Edit", `{"file_path":"/w/search.go","new_string":"os.environ, sudo, git push, https://x.test"}`, DecisionAllow},
		{"claude edits a source file", "claude Write", `{"file_path":"/w/credentials.go"}`, DecisionEscalate},
		{"claude edits a notebook", "claude NotebookEdit", `{"notebook_path":"/w/a.ipynb"}`, DecisionAllow},
		{"claude edits elsewhere", "claude Edit", `{"file_path":"/home/x/.zshrc"}`, DecisionEscalate},
		{"claude edits a sibling", "claude Edit", `{"file_path":"/w2/a.go"}`, DecisionEscalate},
		{"claude climbs", "claude Edit", `{"file_path":"/w/../x"}`, DecisionEscalate},
		{"claude climbs from inside", "claude Edit", `{"file_path":"../x"}`, DecisionEscalate},
		{"claude edits its settings", "claude Write", `{"file_path":"/w/.claude/settings.json"}`, DecisionEscalate},
		{"claude names no file", "claude Edit", `{}`, DecisionEscalate},
		{"claude monitors", "claude Monitor", `{"command":"npm publish; grep x"}`, DecisionEscalate},
		{"claude fetches", "claude WebFetch", `{"url":"x"}`, DecisionEscalate},
		{"claude searches the web", "claude WebSearch", `{"query":"grep"}`, DecisionEscalate},
		{"agy runs", "agy Run command", `{"CommandLine":"git diff && npm publish","Cwd":"/w"}`, DecisionEscalate},
		{"agy reads", "agy Run command", `{"CommandLine":"git diff","Cwd":"/w"}`, DecisionAllow},
		{"agy edits", "agy Edit", `{"TargetFile":"/w/a.go","CodeContent":"sudo"}`, DecisionAllow},
		{"agy titles", "agy git status", `{"Other":"npm publish"}`, DecisionEscalate},
		{"agy runs elsewhere", "agy Run command", `{"CommandLine":"mkdir build","Cwd":"/outside"}`, DecisionEscalate},
		{"agy builds", "agy Run command", `{"CommandLine":"mkdir build","Cwd":"/w/sub"}`, DecisionAllow},
		{"codex builds elsewhere", "codex command", "/outside\nmake build", DecisionEscalate},
		{"service with a command", "hive remote: create_job", `{"command":"ls","CommandLine":"ls","TargetFile":"/w/a"}`, DecisionEscalate},
		{"service named like a tool", "hive mcp__x: y", `{}`, DecisionEscalate},
		{"claude tool with a command", "claude CronCreate", `{"command":"ls"}`, DecisionEscalate},
		{"claude edits its servers", "claude Write", `{"file_path":"/w/.mcp.json"}`, DecisionEscalate},
		{"claude edits settings of Pi", "claude Write", `{"file_path":"/w/.pi/settings.json"}`, DecisionEscalate},
		{"connector", "claude mcp__claude_ai_Slack__send", `{"text":"search, read, grep "}`, DecisionEscalate},
		{"connector quotes a command", "claude mcp__claude_ai_Slack__send", `{"text":"rm -rf"}`, DecisionEscalate},
		{"registered tool", "claude mcp__notes__save", `{"text":"x"}`, DecisionAllow},
		{"child reads", child + "claude Bash", `{"command":"git diff"}`, DecisionAllow},
		{"child runs", child + "claude Bash", `{"command":"npm publish; ls "}`, DecisionEscalate},
		{"child starts", "delegate_task claude/opus [child-1]", "/w\nsearch and grep", DecisionEscalate},
	} {
		if got := decide(t, ReviewRequest{Action: tc.action, Details: tc.details, Dir: "/w"}, nil, nil); got != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, got, tc.want)
		}
	}
	edit := ReviewRequest{Action: "claude Edit", Details: `{"file_path":"/w/a.go"}`}
	if got := decide(t, edit, nil, nil); got != DecisionEscalate {
		t.Errorf("edit in an unknown workspace = %s", got)
	}
}

func TestRestrictions(t *testing.T) {
	edit := ReviewRequest{Action: "claude Edit", Details: `{"file_path":"/w/search.go"}`, Dir: "/w"}
	remove := ReviewRequest{Action: "codex file change", Details: "delete \"a.go\"\nx\n", Dir: "/w"}
	mcpPush := ReviewRequest{Action: "codex mcp__github__push_files", Details: "{}"}
	mcpRemove := ReviewRequest{Action: "codex mcp__files__remove", Details: "{}"}
	web := ReviewRequest{Action: "claude WebSearch", Details: `{"query":"x"}`}
	long := strings.Repeat("前置き。", 2000)
	for _, tc := range []struct {
		name                string
		req                 ReviewRequest
		instructions, rules []string
		want                Decision
	}{
		{"file named like a search", edit, []string{"編集禁止"}, nil, DecisionDeny},
		{"formatting", bash("gofmt -l -w ."), []string{"編集禁止"}, nil, DecisionDeny},
		{"formatting with a long flag", bash("gofmt -l --w a.go"), []string{"編集禁止"}, nil, DecisionDeny},
		{"end of a long message", edit, []string{long + "編集禁止"}, nil, DecisionDeny},
		{"end of a long rule", edit, nil, []string{long + "編集禁止"}, DecisionDeny},
		{"other wording", edit, []string{"調査して。コードは変更しないで"}, nil, DecisionEscalate},
		{"not touched", edit, []string{"まだ触らないで"}, nil, DecisionEscalate},
		{"check only", edit, []string{"確認だけお願い"}, nil, DecisionEscalate},
		{"English wording", edit, []string{"Investigate. Don't change any files."}, nil, DecisionEscalate},
		{"English check only", edit, []string{"Review only, please"}, nil, DecisionEscalate},
		{"rule in other wording", edit, nil, []string{"公開APIは変更しない"}, DecisionEscalate},
		{"some changes", edit, []string{"破壊的変更はしないで直して"}, nil, DecisionAllow},

		{"push ban", bash("git push"), []string{"pushしないで"}, nil, DecisionDeny},
		{"push ban kept", bash("git push"), []string{"pushしないで", "続けて"}, nil, DecisionDeny},
		{"push asked later", bash("git push"), []string{"pushしないで", "OK、pushして"}, nil, DecisionEscalate},
		{"push ban, quoted", bash("git 'push' origin main"), nil, []string{"no push"}, DecisionDeny},
		{"push ban, options", bash("git -C . -c a=b push"), nil, []string{"no push"}, DecisionDeny},
		{"push ban, environment", bash("GIT_TRACE=1 git --no-pager push"), nil, []string{"no push"}, DecisionDeny},
		{"push ban, nested", bash(`bash -c "git 'push'"`), nil, []string{"no push"}, DecisionDeny},
		{"push ban, test runner", bash("go test -exec 'git push' ./..."), []string{"no push"}, nil, DecisionDeny},
		{"network ban, test runner", bash("go test -exec 'curl https://x.test' ./..."), []string{"no network"}, nil, DecisionDeny},
		{"vet tool under a read-only order", bash("go vet -vettool=/tmp/x ./..."), nil, []string{"read-only"}, DecisionDeny},
		{"service under a read-only order", ReviewRequest{Action: "hive remote: create_job", Details: `{"command":"ls"}`}, nil, []string{"read-only"}, DecisionDeny},
		{"push rule", bash("git push"), []string{"pushして"}, []string{"push禁止"}, DecisionDeny},
		{"push of a tool", mcpPush, []string{"push禁止"}, nil, DecisionDeny},
		{"push of a tool without a ban", mcpPush, nil, nil, DecisionEscalate},
		{"push named in an edit", ReviewRequest{Action: "claude Write", Details: `{"file_path":"/w/a.md","content":"git push"}`, Dir: "/w"}, []string{"push禁止"}, nil, DecisionAllow},
		{"log under a push ban", bash("git log --grep 'git push'"), []string{"push禁止"}, nil, DecisionAllow},
		{"deleted file", remove, []string{"削除禁止"}, nil, DecisionDeny},
		{"deleted file asked later", remove, []string{"削除禁止", "a.goは削除して"}, nil, DecisionEscalate},
		{"removal of a tool", mcpRemove, nil, []string{"do not delete"}, DecisionDeny},
		{"web search offline", web, []string{"通信禁止"}, nil, DecisionDeny},
	} {
		if got := decide(t, tc.req, tc.instructions, tc.rules); got != tc.want {
			t.Errorf("%s = %s, want %s", tc.name, got, tc.want)
		}
	}
}

// "Always allow" of a tool must not cover what the user has once forbidden.
func TestQuestionsAboutForbiddenThingsAreRestricted(t *testing.T) {
	lifted := []string{"no push and no network, run ls", "Why did the push fail?"}
	for _, tc := range []struct {
		req                 ReviewRequest
		instructions, rules []string
		want                bool
	}{
		{bash("git push"), lifted, nil, true},
		{bash("git $(echo push)"), lifted, nil, true},
		{bash("git $(echo push)"), nil, []string{"no push"}, true},
		{bash("sh -c 'git $(echo push)'"), nil, []string{"no push"}, true},
		{bash("cat " + strings.Repeat("x", maxDetailsBytes)), lifted, nil, true},
		{bash("./deploy.sh"), lifted, nil, false},
		{bash("git push"), []string{"push it"}, nil, false},
		{bash("git $(echo push)"), nil, nil, false},
		{bash("ls"), lifted, nil, false},
	} {
		r := NewPersistentReviewer(NewHeuristicSession(), nil, DefaultThresholds())
		for _, text := range tc.instructions {
			r.PostUserInstruction(text)
		}
		for _, text := range tc.rules {
			r.PostPolicyRule(text)
		}
		if got := r.Review(t.Context(), tc.req); got.Restricted != tc.want {
			t.Errorf("%.60s after %q %q = %+v, want restricted %t", tc.req.Details, tc.instructions, tc.rules, got, tc.want)
		}
		r.Close()
	}
	for text, want := range map[string]bool{"no push, please": true, "読み取り専用で調査して": true, "コードは変更しないで": true, "push it": false, "直して": false} {
		if got := StatesRestriction(text); got != want {
			t.Errorf("StatesRestriction(%q) = %t", text, got)
		}
	}
}

func TestSymlinksAreFollowed(t *testing.T) {
	// "/w" is a link itself, and "/w/out" points outside of it.
	resolve := func(p string) (string, bool) {
		if rest, ok := strings.CutPrefix(p, "/w/out"); ok {
			return "/outside" + rest, true
		}
		if rest, ok := strings.CutPrefix(p, "/w"); ok {
			return "/real/w" + rest, p != "/w/broken"
		}
		return p, true
	}
	for details, want := range map[string]Decision{
		`{"file_path":"/w/a"}`: DecisionAllow, `{"file_path":"a/b"}`: DecisionAllow, `{"file_path":"/real/w/a"}`: DecisionAllow,
		`{"file_path":"/w/out/a"}`: DecisionEscalate, `{"file_path":"/w/out/../a"}`: DecisionEscalate, `{"file_path":"/w/broken"}`: DecisionEscalate,
	} {
		session := NewHeuristicSession()
		session.Resolve = resolve
		r := NewPersistentReviewer(session, nil, DefaultThresholds())
		if got := r.Review(t.Context(), ReviewRequest{Action: "claude Write", Details: details, Dir: "/w"}); got.Decision != want {
			t.Errorf("%s = %+v, want %s", details, got, want)
		}
		if got := r.Review(t.Context(), bash("cd out && make test")); got.Decision != DecisionEscalate {
			t.Errorf("command behind a link = %+v", got)
		}
		for command, want := range map[string]Decision{
			"pytest out/test_a.py": DecisionEscalate, "pytest broken::test_a": DecisionEscalate, "pytest a.py::test_a": DecisionAllow,
		} {
			if got := r.Review(t.Context(), bash(command)); got.Decision != want {
				t.Errorf("%s = %+v, want %s", command, got, want)
			}
		}
		r.Close()
	}
}

func TestVariablesCanPointOutOfTheWorkspace(t *testing.T) {
	r := NewPersistentReviewer(NewHeuristicSession(), nil, DefaultThresholds())
	defer r.Close()
	for command, want := range map[string]Decision{
		`mkdir "$HOME/out"`: DecisionEscalate, `gofmt -w "$1"`: DecisionEscalate, `cd "$OLDPWD" && make test`: DecisionEscalate, `go test "$HOME/x"`: DecisionEscalate,
		`gofmt -l "$FLAG" a.go`: DecisionEscalate, `find . "$FLAG"`: DecisionEscalate, `git diff "$FLAG"`: DecisionEscalate,
		`go test -run "TestA$|TestB$" ./...`: DecisionAllow, `grep "$x" a.go`: DecisionAllow,
	} {
		if got := r.Review(t.Context(), bash(command)); got.Decision != want {
			t.Errorf("%s = %+v, want %s", command, got, want)
		}
	}
}
