package terminal

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
)

func languageOptions() []optionDoc {
	langs := domain.Languages()
	out := make([]optionDoc, 0, len(langs)+2)
	out = append(out, optionDoc{"none", "Disable reasoning translation", true})
	for _, l := range langs {
		out = append(out, optionDoc{l.Code, "Translate reasoning to " + l.Name, true})
	}
	return append(out, optionDoc{"local", "Translate on this computer: <model.gguf> | off", false})
}

func languageCandidates() []string {
	langs := domain.Languages()
	out := make([]string, 0, len(langs)+2)
	out = append(out, "none", "local")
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
	if name, model, _ := strings.Cut(strings.TrimSpace(arg), " "); strings.EqualFold(name, "local") {
		c.handleLocalModel(ctx, strings.TrimSpace(model))
		return
	}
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
		fmt.Fprintf(c.Out, "Reasoning language  %s\nTranslator  %s\nChoices: %s\n", field(current), c.translatorName(), languageChoiceLabels())
		return
	}
	var lang domain.Language
	if code != "none" {
		var ok bool
		lang, ok = domain.LanguageByCode(code)
		if !ok {
			fmt.Fprintf(c.Err, "/language [none|%s] | local [<model.gguf>|off]\n", languageCodeList())
			return
		}
		code = lang.Code
	}
	if c.SaveLanguage == nil {
		fmt.Fprintln(c.Err, "/language is unavailable in this session")
		return
	}
	if code != "none" && c.API != nil {
		if err := CanTranslate(ctx, c.API, host.Translate); err != nil {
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

// translatorName tells who translates, as one display field.
func (c Client) translatorName() string {
	if c.LocalModel != nil {
		switch model, err := c.LocalModel(); {
		case err != nil:
			return "local (invalid settings: " + Safe(err.Error()) + ")"
		case model != "":
			return "local " + field(model)
		}
	}
	return `"fast" role`
}

func (c Client) handleLocalModel(ctx context.Context, model string) {
	st := c.style()
	if model == "" {
		fmt.Fprintf(c.Out, "Translator  %s\n/language local <model.gguf> | off\n", c.translatorName())
		return
	}
	if c.SaveLocalModel == nil {
		fmt.Fprintln(c.Err, "/language local is unavailable in this session")
		return
	}
	if strings.EqualFold(model, "off") {
		model = ""
	} else {
		if c.API != nil {
			if err := CanTranslate(ctx, c.API, host.TranslateLocal); err != nil {
				fmt.Fprintln(c.Err, st.yellow("Local model not saved: "+Safe(err.Error())))
				return
			}
		}
		fmt.Fprintln(c.Err, st.dim("Testing the model…"))
	}
	saved, err := c.SaveLocalModel(ctx, model)
	switch {
	case err != nil:
		fmt.Fprintln(c.Err, st.yellow("Local model not saved: "+Safe(err.Error())))
	case saved == "":
		fmt.Fprintln(c.Out, st.dim(`Translations use the "fast" role from the next turn`))
	default:
		fmt.Fprintln(c.Out, st.green("Translations use "+field(saved)+" on this computer from the next turn"))
	}
}
