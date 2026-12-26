package guardian

import (
	"regexp"
	"slices"
	"strings"
)

// LintGoal compares a goal with active and pending step titles. It returns
// advisory text only, never an authorization decision or input-derived text.
func LintGoal(goal string, steps []string) []string {
	goal = strings.TrimSpace(SanitizeText(goal))
	if goal == "" || len(steps) == 0 {
		return nil
	}

	titles := make([]string, len(steps))
	var actions []string
	for i, step := range steps {
		titles[i] = SanitizeSingleLine(step, 0)
		for _, action := range actionSeparator.Split(normalizePlan(titles[i]), -1) {
			action = strings.TrimSpace(action)
			if !negatedAction.MatchString(action) {
				actions = append(actions, action)
			}
		}
	}

	var hints []string
	plan := normalizePlan(goal)
	for _, rule := range goalRules {
		if rule.constraint.MatchString(plan) && slices.ContainsFunc(actions, rule.action.MatchString) &&
			(rule.unless == nil || !rule.unless(plan)) {
			hints = append(hints, rule.hint)
		}
	}
	if len(hints) == 0 && topicChanged(goal, titles) {
		hints = append(hints, "The steps may have drifted. Check how they relate to the goal.")
	}
	return hints
}

var planPunctuation = strings.NewReplacer("`", "", "’", "'", "‘", "'")

func normalizePlan(s string) string {
	return strings.ToLower(planPunctuation.Replace(strings.Join(strings.Fields(s), " ")))
}

// Unlike the authorization checks, require evidence of an intended action.
// A title like "review git push behavior" or "削除処理を確認" is not a plan
// to perform that operation.
const (
	// Carry the negation across lists such as "no commit or push".
	negative   = `\b(?:no|never|do not|don't|avoid|without) (?:any )?(?:(?:git )?(?:push|delete|remove|network|commit|edit)(?:/|, | or | and ))*`
	prohibited = ` *(?:は|を|の)? *(?:禁止|不可|なし|しない|せず|しません|行わない|使わない|使わず|使用しない|利用しない)`

	pushAction   = `(?:git )?(?:force[- ]?)?push`
	deleteAction = `delete|remove|(?:git )?rm|rmdir|unlink|git clean|drop table`
	commitAction = `(?:git )?commit`
	writeAction  = `edit|write|modify|change|update|create|add|implement|fix|refactor|rename|replace|patch|save|overwrite|` +
		`mkdir|touch|apply (?:a |the )?patch|apply_patch|write_file|edit_file|create_file|gofmt -w|git add`
	remoteAction = `curl|wget|ssh|scp|download|upload|git (?:fetch|pull|clone)|fetch|(?:access|use) (?:the )?network|` +
		`make (?:an? )?https? request|call (?:the |an? )?(?:external |remote )?api|(?:open|visit|request) https?://\S+`
)

func plannedAction(english, japanese string) *regexp.Regexp {
	return regexp.MustCompile(`^(?:(?:run|execute|then|will|use) )?(?:` + english + `)(?:[.!]?$| |を実行|する|します|で)` +
		`|(?:` + japanese + `) *(?:する|します|して|を実行|を行う)?$`)
}

var (
	actionSeparator = regexp.MustCompile(`[,;。、]|&&|\band then\b|\bthen\b|\band\b`)
	negatedAction   = regexp.MustCompile(prohibited + `(?:で|こと)?$`)

	readOnlyGoal = regexp.MustCompile(`(?:^|[^\w-])read[- ]?only\b|読み?取り?(?:専用|のみ)|閲覧のみ|調査のみ|` +
		negative + `(?:edit(?:s|ing)?|modify|changes?|writes?|writing|modifications?)\b|` +
		// "破壊的変更はしない" and "大きな変更はしない" still allow other changes.
		`(?:^|[^的な])(?:編集|変更|修正|書き込み)` + prohibited + `|書き込まない`)

	// A goal that asks for a change only mentions read-only things, as in
	// "Fix the read-only sandbox". "修正します" says who does it and asks for
	// nothing.
	requestedChange = regexp.MustCompile(`(?:^|[.;:] |\band )(?:please |now )?(?:implement|fix|add|update|refactor|edit|modify|rename|replace|improve) +[a-z]|` +
		`(?:(?:編集|変更|修正|更新|追加|実装|改善)(?:する|し|しよう)|(?:^|[をはも、。 ])直(?:す|し))(?:て(?:ください|ほしい|欲しい)?)?(?:$|[。、.,!！ ])`)
)

func asksForChange(plan string) bool {
	// Keep a word in place of each match, as in "Rename read-only.go".
	return requestedChange.MatchString(readOnlyGoal.ReplaceAllString(plan, " x "))
}

var goalRules = []struct {
	constraint, action *regexp.Regexp
	hint               string
	unless             func(plan string) bool
}{
	{
		regexp.MustCompile(negative + pushAction + `(?:es|ing)?\b|(?:push|プッシュ)` + prohibited),
		plannedAction(pushAction, `プッシュ|[にへを] *(?:git )?push`),
		"The goal rules out pushes. Keep changes local.",
		nil,
	},
	{
		regexp.MustCompile(negative + `(?:delet(?:e|es|ing|ions?)|remov(?:e|ing|als?)|rm)\b|(?:削除|消去|delete)` + prohibited + `|消さない`),
		plannedAction(deleteAction, `削除|消去|消す`),
		"The goal rules out deletion. Revise steps that remove files or data.",
		nil,
	},
	{
		regexp.MustCompile(negative + `(?:(?:use |using |access )?(?:the )?(?:network|internet|web)|curl|wget)\b|\boffline only\b|` +
			`(?:ネット(?:ワーク)?(?:アクセス|接続)?|インターネット|通信)` + prohibited + `|オフライン(?:のみ|で)`),
		plannedAction(remoteAction+"|"+pushAction, `ダウンロード|アップロード|外部通信|ネットワークに接続|プッシュ`),
		"The goal requires offline work. Replace network steps with local alternatives.",
		nil,
	},
	{
		regexp.MustCompile(negative + `(?:git )?(?:commits?|committing)\b|(?:commit|コミット)` + prohibited),
		plannedAction(commitAction, `コミット`),
		"The goal rules out commits. Leave changes uncommitted.",
		nil,
	},
	{
		readOnlyGoal,
		plannedAction(strings.Join([]string{writeAction, deleteAction, pushAction, commitAction}, "|"),
			`編集|変更|修正|更新|追加|実装|作成|書き込む|書き込み|削除|消去|コミット|プッシュ|パッチを適用`),
		"The goal is read-only. Replace planned changes with inspection.",
		asksForChange,
	},
}

var (
	technicalToken = regexp.MustCompile(`(?:--|/)?[a-zA-Z][a-zA-Z0-9_]*(?:[./-][a-zA-Z0-9_]+)*`)
	camelCase      = regexp.MustCompile(`[a-z][A-Z]|[A-Z]{2}[a-z]`)
	verification   = regexp.MustCompile(`^(?:run )?(?:(?:(?:unit|focused|targeted|integration|regression|full) )?(?:tests?|checks?)|` +
		`verify|validate|lint|build|go (?:test|vet|fix|build)|make|gofmt|pytest|npm test|cargo test|git (?:diff|status|log))\b|テスト|検証|確認|ビルド`)
)

// A missing keyword alone is weak evidence. Require a competing technical
// subject, and count overlap anywhere in the plan, even in verification.
func topicChanged(goal string, titles []string) bool {
	if technicalToken.FindString(goal) == goal {
		return false
	}
	subjects := goalSubjects(goal)
	if len(subjects) == 0 {
		return false
	}
	competing := false
	for _, title := range titles {
		for _, token := range technicalToken.FindAllString(title, -1) {
			for _, part := range subjectParts(token) {
				if subjects[part] {
					return false
				}
			}
		}
		if !competing && !verification.MatchString(normalizePlan(title)) && len(goalSubjects(title)) > 0 {
			competing = true
		}
	}
	return competing
}

func goalSubjects(s string) map[string]bool {
	subjects := make(map[string]bool)
	for _, span := range technicalToken.FindAllStringIndex(s, -1) {
		token := s[span[0]:span[1]]
		before, after := s[:span[0]], s[span[1]:]
		quoted := strings.HasSuffix(before, "`") && strings.HasPrefix(after, "`")
		command := strings.HasSuffix(before, "hive ") || strings.HasSuffix(before, "git ")
		if !(quoted || command || strings.ContainsAny(token, "/._") ||
			strings.HasPrefix(token, "--") || camelCase.MatchString(token)) {
			continue
		}
		for _, part := range subjectParts(token) {
			subjects[part] = true
		}
	}
	return subjects
}

func subjectParts(token string) []string {
	token = strings.ToLower(strings.TrimPrefix(token, "--"))
	var parts []string
	for part := range strings.SplitSeq(token, "/") {
		stem, _, _ := strings.Cut(part, ".")
		switch stem {
		case "", "push", "delete", "network", "commit", "cmd", "internal", "src", "pkg", "lib", "test", "tests", "main", "index":
			continue
		}
		parts = append(parts, stem)
	}
	return parts
}
