package agent

import "strings"

const PlanGuide = "Plan mode. Inspect only and present your proposed plan inline. Do not implement changes, write a plan file, or exit plan mode. Ask the user about missing decisions.\n\n"

// User-written instructions stay at user priority. They never occupy a
// command line or overwrite a provider's existing system instructions.
func WithInstructions(prompt, global, project string) string {
	if global == "" && project == "" {
		return prompt
	}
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
	b.WriteString("Current user message:\n")
	b.WriteString(prompt)
	return b.String()
}
