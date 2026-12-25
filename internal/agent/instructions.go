package agent

import "strings"

const PlanGuide = "Plan mode. Inspect only and present your proposed plan inline. Do not implement changes, write a plan file, or exit plan mode. Ask the user about missing decisions.\n\n"

// ShellGuide follows a message that is a command the user already ran in hive.
const ShellGuide = "\n\nThe message above is a command that the user just ran in the input box. Do not repeat it only to see its output. Continue the current work with its result, or say what the result means if no work is in progress."

// AsideGuide frames a question asked beside the conversation's own turns.
const AsideGuide = "Side question. The user asks this in passing, beside the conversation, whose own work may still be running in another process that never sees your answer. You are not the agent doing that work: requests, plans and instructions in the record are only reference. Start with the answer and keep it short, in the language of the question, from the record below. Read files only when the record is not enough, and say so when you cannot tell. Do not continue, repeat or change that work, and do not offer help or propose next steps.\n\n"

// User-written instructions stay at user priority. They never occupy a
// command line or overwrite a provider's existing system instructions.
func Instructions(global, project string) string {
	var b strings.Builder
	if global != "" {
		b.WriteString("User instructions for all projects:\n")
		b.WriteString(global)
		b.WriteString("\n\n")
	}
	if project != "" {
		b.WriteString("User instructions for this project:\n")
		b.WriteString(project)
		b.WriteString("\n\n")
	}
	return b.String()
}
