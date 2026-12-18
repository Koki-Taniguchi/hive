package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
)

func TestPatchApprovalExactLimits(t *testing.T) {
	const dir = "/workspace"
	bad := strings.Replace(fileChangeJSON, "+first", "\xff", 1)
	if !json.Valid([]byte(bad)) || patchText(dir, []byte(bad)) != "" {
		t.Fatal("invalid UTF-8 in otherwise valid JSON")
	}
	if patchPath(dir, dir) || patchPath(dir, ".") || !patchPath(dir, "file.go") {
		t.Fatal("workspace boundary")
	}
	one := fileChangeJSON[1 : len(fileChangeJSON)-1]
	if v := patchText(dir, []byte("["+strings.Repeat(one+",", 63)+one+"]")); strings.Count(v, "+first") != 64 {
		t.Fatal("64 changes", len(v))
	}
	key := strings.Repeat("k", 256)
	var p patchPreviews
	p.start(key, dir, "inProgress", []byte(fileChangeJSON))
	if p.take(key) == "" {
		t.Fatal("256-byte id")
	}
	add := func(p *patchPreviews, id string, n int) {
		t.Helper()
		raw := []byte(strings.Replace(fileChangeJSON, "+first", strings.Repeat("x", n-len("add \"a.go\"\n\n")), 1))
		if len(patchText(dir, raw)) != n {
			t.Fatal(n)
		}
		p.start(id, dir, "inProgress", raw)
	}
	for i := range 16 {
		add(&p, fmt.Sprint(i), 62000)
	}
	left := (1 << 20) - 16*62000
	add(&p, "too big", left+1)
	if p.take("too big") != "" || p.bytes != 16*62000 {
		t.Fatal(p.bytes)
	}
	add(&p, "fits", left)
	if p.bytes != 1<<20 || len(p.take("fits")) != left {
		t.Fatal(p.bytes)
	}
}

func TestQuestionBatchExactLimits(t *testing.T) {
	count := 0
	hooks := agent.Hooks{Input: func(q agent.Question) []string { count++; return []string{"a"} }}
	var b questionBatch
	for n := range 4 {
		p := promptQuestion{ID: strings.Repeat("k", 511) + fmt.Sprint(n), Question: fmt.Sprintf("q%d", n)}
		for _, label := range []string{"a", "b", "c", "d"} {
			p.Options = append(p.Options, agent.Option{Label: label})
		}
		b.Questions = append(b.Questions, p)
	}
	for _, codex := range []bool{true, false} {
		count = 0
		if answers := b.collect(hooks, "key", codex); len(answers) != 4 || count != 4 {
			t.Fatal(answers, count)
		}
	}
	reject := func(codex bool) {
		t.Helper()
		count = 0
		if b.collect(hooks, "key", codex) != nil || count != 0 {
			t.Fatal("partly shown invalid batch")
		}
	}
	last := &b.Questions[3]
	last.ID += "x"
	reject(true)
	last.ID = "　"
	reject(true)
	last.ID = "valid"
	last.Options = append(last.Options, agent.Option{Label: "e"})
	reject(false)
	last.Options = last.Options[:1]
	reject(false)
	b.IsBlocking = true
	raw, _ := json.Marshal(b)
	broken := strings.Replace(string(raw), "q3", "q\xff", 1)
	count = 0
	s := codexTurn{req: request(), hooks: hooks}
	if v := s.questions([]byte(broken), true); count != 0 || len(v["answers"].(object)) != 0 {
		t.Fatal(v)
	}
}

func TestResetRequiresValidDate(t *testing.T) {
	if parseReset("1970-02-29T00:00:00Z") != nil || parseReset("") != nil {
		t.Fatal("invalid date")
	}
	if n := parseReset("1970-01-01T09:00:01+09:00"); n == nil || *n != 1 {
		t.Fatal(n)
	}
}
