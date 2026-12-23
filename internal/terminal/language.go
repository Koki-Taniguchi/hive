package terminal

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func languageOptions() []optionDoc {
	langs := domain.Languages()
	out := make([]optionDoc, 0, len(langs)+1)
	out = append(out, optionDoc{"none", "Disable reasoning translation", true})
	for _, l := range langs {
		out = append(out, optionDoc{l.Code, "Translate reasoning to " + l.Name, true})
	}
	return out
}

func languageCandidates() []string {
	langs := domain.Languages()
	out := make([]string, 0, len(langs)+1)
	out = append(out, "none")
	for _, l := range langs {
		out = append(out, l.Code)
	}
	slices.Sort(out)
	return out
}

func languageCodeList() string {
	langs := domain.Languages()
	codes := make([]string, 0, len(langs))
	for _, l := range langs {
		codes = append(codes, l.Code)
	}
	return strings.Join(codes, "|")
}

func languageChoiceLabels() string {
	langs := domain.Languages()
	labels := make([]string, 0, len(langs)+1)
	labels = append(labels, "none")
	for _, l := range langs {
		labels = append(labels, fmt.Sprintf("%s (%s)", l.Code, l.Name))
	}
	return strings.Join(labels, ", ")
}

func (c Client) handleLanguage(ctx context.Context, project, arg string) {
	st := c.style()
	code := strings.ToLower(strings.TrimSpace(arg))
	if code == "" {
		cfg := c.settings(true)
		current := "none"
		if lang, ok := cfg.Language(project); ok {
			current = fmt.Sprintf("%s (%s)", lang.Code, lang.Name)
		}
		if cfg.Projects[project].Language != "" {
			current += " (project setting)"
		}
		fmt.Fprintf(c.Out, "Reasoning language  %s\nChoices: %s\n", field(current), languageChoiceLabels())
		return
	}
	var lang domain.Language
	if code != "none" {
		var ok bool
		lang, ok = domain.LanguageByCode(code)
		if !ok {
			fmt.Fprintf(c.Err, "/language [none|%s]\n", languageCodeList())
			return
		}
		code = lang.Code
	}
	if c.SaveLanguage == nil {
		fmt.Fprintln(c.Err, "/language is unavailable in this session")
		return
	}
	// An older server rejects the whole settings file over an unknown field,
	// so save only after the server has shown that it can translate.
	if code != "none" && c.API != nil {
		if _, err := c.translate(project, lang)(ctx, ""); err != nil && err.Error() != usecase.ErrTranslateBlank.Error() {
			fmt.Fprintln(c.Err, st.yellow("Language not saved: "+Safe(err.Error())))
			return
		}
	}
	if err := c.SaveLanguage(ctx, code); err != nil {
		fmt.Fprintln(c.Err, st.yellow("Failed to save settings: "+Safe(err.Error())))
		return
	}
	override := ""
	if local := c.settings(false).Projects[project].Language; local != "" && local != code {
		override = fmt.Sprintf(" (overridden by project setting: %s)", field(local))
	}
	if code == "none" {
		fmt.Fprintln(c.Out, st.dim("Reasoning language set to none; applies from the next turn"+override))
		return
	}
	fmt.Fprintln(c.Out, st.green(fmt.Sprintf("Reasoning language set to %s (%s); applies from the next turn%s", lang.Code, lang.Name, override)))
}
