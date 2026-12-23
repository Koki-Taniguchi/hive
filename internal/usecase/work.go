package usecase

import (
	"regexp"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/history"
)

const (
	maxWorkRequest = 120
	maxWorkCommand = 400
	maxWorkNote    = 600
	maxWorkEdited  = 20
)

// Credentials that a command line passes without the "name=value" form that
// domain.ContainsSecret knows.
var secretArgument = regexp.MustCompile(`(?i)(?:^|[\s"'])--?[\w-]*(?:passw(?:or)?d|passphrase|token|secret|api-?key|access-?key|credentials?)[\s=]+["']?[^\s"'-]` +
	`|(?:^|\s)(?:-u|--user|--proxy-user)[\s=]*["']?[^\s"':]+:[^\s"']` +
	`|\bsshpass\s+-p|\b(?:mysql|mysqldump|mariadb)\b[^\n|;&]*\s-p[^\s]` +
	`|\b\w*(?:_PASS|_PWD|_KEY|_TOKEN|_SECRET)=["']?[^\s"'$]`)

func unsafeWork(text string) bool {
	return domain.ContainsSecret(text) || secretArgument.MatchString(text)
}

// recentWork describes the last turns for the next agent, which can belong to
// another provider. A command that seems to hold a credential is left out
// completely. Tool output is never stored, so it cannot be part of this.
func recentWork(turns []domain.Turn) []history.Work {
	var out []history.Work
	for _, t := range turns[max(0, len(turns)-history.WorkTurns):] {
		out = append(out, workOf(t))
	}
	return out
}

func workOf(t domain.Turn) history.Work {
	log := t.Reply.Activity
	var w history.Work
	if !unsafeWork(t.Prompt) {
		w.Request = workText(t.Prompt, maxWorkRequest)
	}
	for _, item := range log.Items {
		if item.Kind == activity.Edit {
			name := log.Headings[item.Number].Subject
			if name != "" && len(w.Edited) < maxWorkEdited && !slices.Contains(w.Edited, name) {
				w.Edited = append(w.Edited, name)
			}
		}
		script := log.Scripts[item.Number]
		if strings.TrimSpace(script) == "" {
			continue
		}
		if unsafeWork(script) {
			w.Withheld++
			continue
		}
		c := history.Command{Run: workText(script, maxWorkCommand)}
		if item.ExitCode != nil {
			c.Exit = *item.ExitCode
		}
		// Keep the last run of a repeated command.
		w.Commands = slices.DeleteFunc(w.Commands, func(old history.Command) bool { return old.Run == c.Run })
		w.Commands = append(w.Commands, c)
	}
	note := func(text string) {
		if text = strings.TrimSpace(text); text != "" && !unsafeWork(text) {
			w.Notes = append(w.Notes, workText(text, maxWorkNote))
		}
	}
	for _, v := range log.Thoughts {
		if v.Narration {
			note(v.Text)
		}
	}
	// Without a final answer, the last reasoning is all that tells how far
	// the turn came.
	if n := len(log.Thoughts); n > 0 && t.Status != domain.Completed && !log.Thoughts[n-1].Narration {
		note(textTail(strings.TrimSpace(log.Thoughts[n-1].Text), maxWorkNote-len("…")))
	}
	return w
}

func workText(text string, limit int) string {
	text = strings.TrimSpace(text)
	if len(text) <= limit {
		return text
	}
	return textPrefix(text, limit-len("…")) + "…"
}
