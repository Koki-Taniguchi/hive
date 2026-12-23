package terminal

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestHandleLanguageShowSaveAndOverrides(t *testing.T) {
	ctx := context.Background()

	t.Run("show default none and choices", func(t *testing.T) {
		var out, errOut bytes.Buffer
		c := Client{Out: &out, Err: &errOut}
		c.handleLanguage(ctx, "/repo", "")
		got := out.String()
		if !strings.Contains(got, "Reasoning language  none") || !strings.Contains(got, "ja (Japanese)") || !strings.Contains(got, "none,") {
			t.Fatalf("unexpected output: %q", got)
		}
		if errOut.Len() != 0 {
			t.Fatalf("unexpected stderr: %q", errOut.String())
		}
	})

	t.Run("show active project setting", func(t *testing.T) {
		var out, errOut bytes.Buffer
		c := Client{
			Out: &out,
			Err: &errOut,
			Settings: func() (domain.Settings, error) {
				return domain.Settings{
					Defaults: domain.Preferences{Language: "ja"},
					Projects: map[string]domain.Preferences{"/repo": {Language: "en"}},
				}, nil
			},
		}
		c.handleLanguage(ctx, "/repo", "")
		if got := out.String(); !strings.Contains(got, "en (English) (project setting)") {
			t.Fatalf("unexpected output: %q", got)
		}
	})

	t.Run("save language and none", func(t *testing.T) {
		var saved []string
		var out, errOut bytes.Buffer
		c := Client{
			Out: &out,
			Err: &errOut,
			SaveLanguage: func(_ context.Context, code string) error {
				saved = append(saved, code)
				return nil
			},
		}
		c.handleLanguage(ctx, "/repo", "JA")
		if !slices.Equal(saved, []string{"ja"}) {
			t.Fatalf("saved = %v", saved)
		}
		if got := out.String(); !strings.Contains(got, "ja (Japanese)") || !strings.Contains(got, "next turn") || strings.Count(strings.TrimSpace(got), "\n") != 0 {
			t.Fatalf("unexpected confirmation: %q", got)
		}

		out.Reset()
		c.handleLanguage(ctx, "/repo", "none")
		if !slices.Equal(saved, []string{"ja", "none"}) {
			t.Fatalf("saved = %v", saved)
		}
		if got := out.String(); !strings.Contains(got, "none") || !strings.Contains(got, "next turn") || strings.Count(strings.TrimSpace(got), "\n") != 0 {
			t.Fatalf("unexpected none confirmation: %q", got)
		}
	})

	t.Run("project setting overrides saved default", func(t *testing.T) {
		var out, errOut bytes.Buffer
		c := Client{
			Out: &out,
			Err: &errOut,
			Settings: func() (domain.Settings, error) {
				return domain.Settings{
					Projects: map[string]domain.Preferences{"/repo": {Language: "en"}},
				}, nil
			},
			SaveLanguage: func(context.Context, string) error { return nil },
		}
		c.handleLanguage(ctx, "/repo", "ja")
		if got := out.String(); !strings.Contains(got, "overridden by project setting: en") {
			t.Fatalf("expected project override notice, got %q", got)
		}
	})

	t.Run("unknown value prints usage without saving", func(t *testing.T) {
		called := false
		var out, errOut bytes.Buffer
		c := Client{
			Out:          &out,
			Err:          &errOut,
			SaveLanguage: func(context.Context, string) error { called = true; return nil },
		}
		c.handleLanguage(ctx, "/repo", "jp")
		if called || out.Len() != 0 || !strings.Contains(errOut.String(), "/language [none|ja|") {
			t.Fatalf("called=%v out=%q err=%q", called, out.String(), errOut.String())
		}
	})

	t.Run("nil SaveLanguage", func(t *testing.T) {
		var out, errOut bytes.Buffer
		c := Client{Out: &out, Err: &errOut}
		c.handleLanguage(ctx, "/repo", "ja")
		if out.Len() != 0 || !strings.Contains(errOut.String(), "unavailable") {
			t.Fatalf("out=%q err=%q", out.String(), errOut.String())
		}
	})

	t.Run("save error", func(t *testing.T) {
		var out, errOut bytes.Buffer
		c := Client{
			Out:          &out,
			Err:          &errOut,
			SaveLanguage: func(context.Context, string) error { return errors.New("disk full") },
		}
		c.handleLanguage(ctx, "/repo", "ja")
		if out.Len() != 0 || !strings.Contains(errOut.String(), "Failed to save settings: disk full") {
			t.Fatalf("out=%q err=%q", out.String(), errOut.String())
		}
	})
}

func TestLanguagePopupAndCompletion(t *testing.T) {
	c := Client{}
	d := dialogue{dir: "/repo", provider: "codex"}

	// Slash command popup and completion.
	p := c.popup(d, "/lang", nil)
	if len(p.Items) != 1 || p.Items[0].Label != "/language" || !p.Items[0].Submit {
		t.Fatalf("/lang popup = %+v", p)
	}
	comp := c.complete(d, "/lang")
	if !slices.Equal(comp.Candidates, []string{"/language "}) {
		t.Fatalf("/lang complete = %+v", comp)
	}

	// Option popup lists none and every known language with submit=true, then
	// local, which needs a path.
	p = c.popup(d, "/language ", nil)
	if p.Title != "/language options" || len(p.Items) != len(domain.Languages())+2 {
		t.Fatalf("/language options = %+v", p)
	}
	if p.Items[0].Label != "none" || !p.Items[0].Submit || p.Items[1].Label != "ja" || !p.Items[1].Submit {
		t.Fatalf("unexpected option items = %+v", p.Items[:2])
	}
	if last := p.Items[len(p.Items)-1]; last.Label != "local" || last.Submit {
		t.Fatalf("unexpected last option = %+v", last)
	}

	// Option completion works for codes and none.
	comp = c.complete(d, "/language j")
	if !slices.Equal(comp.Candidates, []string{"ja"}) {
		t.Fatalf("/language j = %+v", comp)
	}
	comp = c.complete(d, "/language n")
	if !slices.Equal(comp.Candidates, []string{"none"}) {
		t.Fatalf("/language n = %+v", comp)
	}
}

func TestLanguageIsSavedOnlyForAServerThatTranslates(t *testing.T) {
	for reply, want := range map[string]string{"unknown operation": "", "server connection lost": "", "translation input is blank": "ja"} {
		var out, errs strings.Builder
		var saved string
		c := Client{Out: &out, Err: &errs, SaveLanguage: func(_ context.Context, code string) error { saved = code; return nil }}
		c.API = fakeAPI(func(context.Context, host.Request, host.Events) (host.Response, error) {
			return host.Response{}, errors.New(reply)
		})
		c.handleLanguage(t.Context(), "/repo", "ja")
		if saved != want || strings.Contains(errs.String(), "Language not saved") != (want == "") {
			t.Fatalf("%s: %q %q", reply, saved, errs.String())
		}
		saved = "ja"
		c.handleLanguage(t.Context(), "/repo", "none") // leaves the field out
		if saved != "none" {
			t.Fatal(saved)
		}
	}
}

func TestLocalModelChoice(t *testing.T) {
	var out, errOut bytes.Buffer
	var saved []string
	var ops []host.Op
	current, broken, refused := "", error(nil), error(nil)
	serverErr := usecase.ErrTranslateBlank
	c := Client{
		Out: &out, Err: &errOut,
		API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			ops = append(ops, q.Op)
			return host.Response{}, serverErr
		}),
		LocalModel: func() (string, error) { return current, broken },
		SaveLocalModel: func(_ context.Context, path string) (string, error) {
			saved = append(saved, path)
			return path, refused
		},
	}
	run := func(arg string) string {
		t.Helper()
		out.Reset()
		errOut.Reset()
		ops, saved = nil, nil
		c.handleLanguage(t.Context(), "/repo", arg)
		return out.String() + errOut.String()
	}
	if got := run("local"); !strings.Contains(got, `Translator  "fast" role`) || !strings.Contains(got, "/language local <model.gguf> | off") {
		t.Fatal(got)
	}
	// The path keeps its case and spaces.
	if got := run("LOCAL  ~/My Models/PLaMo.gguf "); !slices.Equal(saved, []string{"~/My Models/PLaMo.gguf"}) || !slices.Equal(ops, []host.Op{host.TranslateLocal}) || !strings.Contains(got, "Testing the model") || !strings.Contains(got, "PLaMo.gguf on this computer") {
		t.Fatal(got, saved, ops)
	}
	current = "/models/PLaMo.gguf"
	if got := run(""); !strings.Contains(got, "Translator  local /models/PLaMo.gguf") {
		t.Fatal(got)
	}
	if got := run("local OFF"); !slices.Equal(saved, []string{""}) || len(ops) != 0 || !strings.Contains(got, `use the "fast" role`) {
		t.Fatal(got, saved, ops)
	}
	refused = errors.New("not a model file")
	if got := run("local x"); !strings.Contains(got, "Local model not saved: not a model file") {
		t.Fatal(got)
	}
	serverErr = errors.New("unknown operation")
	if got := run("local x"); len(saved) != 0 || !strings.Contains(got, "too old") {
		t.Fatal(got, saved)
	}
	broken = errors.New("invalid file")
	if got := run(""); !strings.Contains(got, "Translator  local (invalid settings: invalid file)") {
		t.Fatal(got)
	}
	c.SaveLocalModel = nil
	if got := run("local x"); !strings.Contains(got, "unavailable") {
		t.Fatal(got)
	}
}

// An older server knows only the provider translation, so it must not be asked
// for that once a local model is chosen, even if the choice cannot be read.
func TestLocalChoiceUsesItsOwnOperation(t *testing.T) {
	english, _ := domain.LanguageByCode("en")
	for _, tc := range []struct {
		local func() (string, error)
		want  host.Op
	}{
		{nil, host.Translate},
		{func() (string, error) { return "", nil }, host.Translate},
		{func() (string, error) { return "/m.gguf", nil }, host.TranslateLocal},
		{func() (string, error) { return "", errors.New("unreadable") }, host.TranslateLocal},
	} {
		var got host.Op
		c := Client{LocalModel: tc.local, API: fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
			got = q.Op
			return host.Response{}, errors.New("unknown operation")
		})}
		if _, err := c.translate("t", "/p", english)(t.Context(), "why"); !errors.Is(err, errOldServer) || got != tc.want {
			t.Errorf("op %q, want %q, err %v", got, tc.want, err)
		}
	}
}
