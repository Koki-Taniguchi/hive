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

	// Option popup lists none and every known language with submit=true.
	p = c.popup(d, "/language ", nil)
	if p.Title != "/language options" || len(p.Items) != len(domain.Languages())+1 {
		t.Fatalf("/language options = %+v", p)
	}
	if p.Items[0].Label != "none" || !p.Items[0].Submit || p.Items[1].Label != "ja" || !p.Items[1].Submit {
		t.Fatalf("unexpected option items = %+v", p.Items[:2])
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
