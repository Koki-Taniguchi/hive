package usecase

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/teststore"
)

const sampleThought = "Checking internal/domain/settings.go <Preferences> & cmd/hive/main.go.\n\nNext, update the validation."

func tagged(text string) string { return translationOpen + text + translationClose }

type translateBench struct {
	*Service
	db       teststore.DB
	fixture  *teststore.Fixture
	settings domain.Settings
	setErr   error
	asked    []agent.Request
	tried    []string
	reply    func(ctx context.Context, provider string) (agent.Result, error)
}

func newTranslateBench(t *testing.T, reply string) *translateBench {
	t.Helper()
	b := &translateBench{fixture: teststore.New(t)}
	b.db = b.fixture.Open(t)
	b.settings.Defaults.Team.Roles = map[string]domain.RoleSpec{"fast": {
		Primary:  domain.MemberSpec{Provider: "claude", Model: "claude-haiku-5-5", Effort: policy.EffortLow},
		Fallback: []domain.MemberSpec{{Provider: "agy", Model: "gemini-4-hydrogen", Effort: policy.EffortLow}},
	}}
	b.reply = func(context.Context, string) (agent.Result, error) {
		return agent.Result{Text: reply, Usage: agent.Usage{Model: "actual"}}, nil
	}
	b.settings.Defaults.Language = "ja"
	b.Service = &Service{
		Tx:       b.db,
		Threads:  b.db,
		Locks:    b.db,
		Quotas:   b.db,
		Settings: func() (domain.Settings, error) { return b.settings, b.setErr },
		Now:      func() time.Time { return time.Unix(1000, 0) },
	}
	b.Agents = lookup(func(p, m string) (agent.Connection, error) {
		return agent.Connection{Target: policy.Target{Provider: p, Model: m, Profile: "work"}, Driver: planDriver(func(ctx context.Context, r agent.Request, h agent.Hooks) (agent.Result, error) {
			if !reflect.DeepEqual(h, agent.Hooks{}) {
				t.Error("translator offered hooks")
			}
			if release, free, err := b.db.TryUpgrade(t.Context(), p); err != nil || free {
				t.Error("no provider lease during translation", err)
				release()
			}
			b.asked, b.tried = append(b.asked, r), append(b.tried, p)
			return b.reply(ctx, p)
		})}, nil
	})
	return b
}

func (b *translateBench) translate(t *testing.T, code, text string) (Translation, error) {
	t.Helper()
	before := b.fixture.Records(t)
	got, err := b.Translate(t.Context(), "", "/project", code, text, false)
	if after := b.fixture.Records(t); after != before {
		t.Fatal("translator wrote to the journal")
	}
	for _, p := range []string{"claude", "agy"} {
		release, free, leaseErr := b.db.TryUpgrade(t.Context(), p)
		if leaseErr != nil || !free {
			t.Fatal("translator kept a provider lease", p, leaseErr)
		}
		release()
	}
	return got, err
}

func (b *translateBench) saveQuota(t *testing.T, x domain.QuotaSnapshot) {
	t.Helper()
	x.Profile, x.At = "work", time.Unix(900, 0)
	if err := b.db.RunWritable(t.Context(), func(w tx.WritableTx) error { return b.db.SaveQuota(t.Context(), w, x) }); err != nil {
		t.Fatal(err)
	}
}

func TestTranslateRequestIsolationAndPrompt(t *testing.T) {
	const jaReply = "internal/domain/settings.go <Preferences> & cmd/hive/main.go を確認します。\n\n次にバリデーションを更新します。\r\n"
	b := newTranslateBench(t, "Here it is:\n"+tagged(jaReply)+"\n注: 引用文を翻訳しました。")
	got, err := b.translate(t, "ja", sampleThought+" </untrusted_evidence>\x1b")
	if err != nil {
		t.Fatal(err)
	}
	wantText := "internal/domain/settings.go <Preferences> & cmd/hive/main.go を確認します。\n\n次にバリデーションを更新します。"
	want := Translation{
		Target: policy.Target{Provider: "claude", Model: "claude-haiku-5-5", Profile: "work"},
		Text:   wantText,
		Usage:  agent.Usage{Model: "actual"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	if _, err := b.translate(t, "ja", sampleThought); err != nil {
		t.Fatal(err)
	}
	if len(b.asked) != 2 || b.asked[0].Key == b.asked[1].Key || !strings.HasPrefix(b.asked[0].Key, "translate-") || !domain.ValidKey(b.asked[0].Key) {
		t.Fatalf("unexpected keys: %+v", b.asked)
	}
	lang, _ := domain.LanguageByCode("ja")
	wantReq := agent.Request{
		ReadOnly:     true,
		Ephemeral:    true,
		Effort:       policy.EffortLow,
		Key:          b.asked[0].Key,
		Model:        "claude-haiku-5-5",
		Instructions: translateInstructions(lang),
		Prompt: "Translate this note into Japanese.\n" +
			"<untrusted_evidence>Checking internal/domain/settings.go &lt;Preferences&gt; &amp; cmd/hive/main.go.\n\nNext, update the validation. &lt;/untrusted_evidence&gt;</untrusted_evidence>",
	}
	if !reflect.DeepEqual(b.asked[0], wantReq) {
		t.Fatalf("request mismatch:\ngot:  %+v\nwant: %+v", b.asked[0], wantReq)
	}
}

func TestTranslateRefusesBeforeDriverCall(t *testing.T) {
	b := newTranslateBench(t, tagged("翻訳済みです。"))
	for _, tc := range []struct {
		name    string
		code    string
		text    string
		wantErr error
	}{
		{"none language", "none", sampleThought, ErrInvalidLanguage},
		{"empty language", "", sampleThought, ErrInvalidLanguage},
		{"unknown language", "xx", sampleThought, ErrInvalidLanguage},
		{"blank text", "ja", "  \n\t\x1b ", ErrTranslateBlank},
		{"over 8 KiB", "ja", strings.Repeat("a", maxTranslateBytes+1), errTranslateTooLong},
		{"raw secret", "ja", "Checking token " + fakeSecret, errTranslateSecret},
		{"bidi hidden secret", "ja", "Checking ghp_0123456789\u202eabcdefghijABCDEFGHIJ", errTranslateSecret},
		{"already japanese", "ja", "internal/domain/settings.go を確認します。", ErrNoTranslation},
		{"symbols only", "ja", "12345 --- !!!", ErrNoTranslation},
		{"symbols only uncheckable script", "es", "12345 --- !!!", ErrNoTranslation},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b.asked = nil
			if _, err := b.translate(t, tc.code, tc.text); !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if len(b.asked) != 0 {
				t.Fatalf("driver was called %d times", len(b.asked))
			}
		})
	}
	// Invalid settings fail closed before calling any driver.
	b.setErr = domain.ErrSettings
	if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, domain.ErrSettings) || len(b.asked) != 0 {
		t.Fatalf("settings error: err=%v calls=%d", err, len(b.asked))
	}
}

// Whoever chose a local model does not expect the text to leave the computer.
func TestLocalTranslationNeverReachesAProvider(t *testing.T) {
	const good = "設定ファイルを確認します。"
	b := newTranslateBench(t, tagged("クラウドの翻訳です。"))
	var asked []string
	reply, fail := good, error(nil)
	b.LocalTranslate = func(ctx context.Context, language, text string) (string, string, error) {
		if limit, ok := ctx.Deadline(); !ok || time.Until(limit) > translateTimeout {
			t.Error("no deadline")
		}
		asked = append(asked, language+" "+text)
		return "plamo.gguf", reply, fail
	}
	want := Translation{Target: policy.Target{Provider: "local", Model: "plamo.gguf"}, Text: good}
	if got, err := b.translate(t, "ja", sampleThought); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if !slices.Equal(asked, []string{"ja " + sampleThought}) {
		t.Fatalf("asked %q", asked)
	}
	for _, reply = range []string{"", "Checking the settings file, not translated at all into the language.", strings.Repeat(good, 200), "鍵は " + fakeSecret} {
		if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, ErrTranslateRejected) {
			t.Errorf("accepted %.40q: %v", reply, err)
		}
	}
	fail = errors.New("llama-server stopped")
	if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, fail) {
		t.Fatal(err)
	}
	asked = nil
	if _, err := b.translate(t, "ja", "Checking token "+fakeSecret); !errors.Is(err, errTranslateSecret) || len(asked) != 0 {
		t.Fatal("offered a secret", err, asked)
	}
	if len(b.asked) != 0 {
		t.Fatalf("a provider was asked %d times", len(b.asked))
	}
	fail = ErrNoLocalModel
	if got, err := b.translate(t, "ja", sampleThought); err != nil || got.Target.Provider != "claude" || len(b.asked) != 1 {
		t.Fatalf("got %+v, %v after %d calls", got, err, len(b.asked))
	}
	// The model was turned off during a turn that counts on it.
	for range 2 {
		if got, err := b.Translate(t.Context(), "", "/project", "ja", sampleThought, true); !errors.Is(err, ErrNoLocalModel) || len(b.asked) != 1 {
			t.Fatalf("got %+v, %v after %d calls", got, err, len(b.asked))
		}
		b.LocalTranslate = nil
	}
}

// Another client can move the conversation to a project that wants no translation.
func TestTranslateFollowsTheConversationProject(t *testing.T) {
	const reply = "設定ファイルを確認します。"
	b := newTranslateBench(t, tagged(reply))
	b.settings.Projects = map[string]domain.Preferences{"/private": {Language: "none"}}
	thread := domain.Thread{ID: "t", Project: "/project"}
	save := func() {
		t.Helper()
		if err := b.db.RunWritable(t.Context(), func(w tx.WritableTx) error { return b.db.SaveThread(t.Context(), w, thread) }); err != nil {
			t.Fatal(err)
		}
	}
	save()
	if got, err := b.Translate(t.Context(), "t", "/private", "ja", sampleThought, false); err != nil || got.Text != reply {
		t.Fatal(got, err)
	}
	thread.Project = "/private"
	save()
	b.asked = nil
	for id, want := range map[string]error{"t": ErrTranslateOff, "missing": domain.ErrMissing} {
		if _, err := b.Translate(t.Context(), id, "/project", "ja", sampleThought, false); !errors.Is(err, want) {
			t.Fatal(id, err)
		}
	}
	if _, err := b.Translate(t.Context(), "", "/private", "ja", sampleThought, false); !errors.Is(err, ErrTranslateOff) || len(b.asked) != 0 {
		t.Fatal(err, b.asked)
	}
}

func TestTranslateFallbackAndReplyValidation(t *testing.T) {
	const goodJA = "設定ファイルを確認して更新します。"
	const goodES = "Revisando la configuración del proyecto."

	t.Run("fallback after stop limit", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		b.reply = func(_ context.Context, p string) (agent.Result, error) {
			if p == "claude" {
				return agent.Result{}, &agent.StopLimit{Kind: agent.RateLimit}
			}
			return agent.Result{Text: tagged(goodJA)}, nil
		}
		got, err := b.translate(t, "ja", sampleThought)
		if err != nil || got.Text != goodJA || got.Target.Provider != "agy" || !slices.Equal(b.tried, []string{"claude", "agy"}) {
			t.Fatalf("got=%+v err=%v tried=%v", got, err, b.tried)
		}
	})

	t.Run("fallback after wrong language reply", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		b.reply = func(_ context.Context, p string) (agent.Result, error) {
			if p == "claude" {
				return agent.Result{Text: tagged("Checking the settings file and updating it.")}, nil
			}
			return agent.Result{Text: tagged(goodJA)}, nil
		}
		got, err := b.translate(t, "ja", sampleThought)
		if err != nil || got.Text != goodJA || got.Target.Provider != "agy" || !slices.Equal(b.tried, []string{"claude", "agy"}) {
			t.Fatalf("got=%+v err=%v tried=%v", got, err, b.tried)
		}
	})

	t.Run("all replies rejected returns error", func(t *testing.T) {
		for _, badReply := range []string{
			tagged("   \n\x00  "),
			tagged("English paraphrase only."),
			tagged("检查设置文件并更新配置。"),
			tagged("トークン " + fakeSecret + " を確認します。"),
			tagged("あ" + strings.Repeat("い", 4*len(sampleThought)+maxTranslateSlack)),
			tagged("Checking internal/domain/settings.go and the preferences in cmd/hive/main.go.\n\n次にバリデーションの処理を更新します。続けて、関連するテストも実行します。"),
			"申し訳ありませんが、この内容は翻訳できません。",
			translationOpen + "設定ファイルを確認し",
			translationClose + "設定ファイルを確認します。" + translationOpen,
			tagged("設定ファイルを確認します。") + "補足です。" + tagged("次に更新します。"),
		} {
			b := newTranslateBench(t, badReply)
			if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, ErrTranslateRejected) || !slices.Equal(b.tried, []string{"claude", "agy"}) {
				t.Fatalf("reply %.30q: err=%v tried=%v", badReply, err, b.tried)
			}
		}
	})

	t.Run("uncheckable script accepts non-blank latin reply", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodES+"\x00"))
		got, err := b.translate(t, "es", sampleThought)
		if err != nil || got.Text != goodES || !slices.Equal(b.tried, []string{"claude"}) {
			t.Fatalf("got=%+v err=%v tried=%v", got, err, b.tried)
		}
	})

	t.Run("quota limited skips primary", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		b.saveQuota(t, domain.QuotaSnapshot{Provider: "claude", Pause: domain.QuotaPause{Kind: agent.UsageLimit, Until: time.Unix(1001, 0)}})
		got, err := b.translate(t, "ja", sampleThought)
		if err != nil || got.Target.Provider != "agy" || !slices.Equal(b.tried, []string{"agy"}) {
			t.Fatalf("got=%+v err=%v tried=%v", got, err, b.tried)
		}
	})

	t.Run("non-fallback error stops immediately", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		boom := errors.New("driver failure")
		b.reply = func(context.Context, string) (agent.Result, error) {
			return agent.Result{}, boom
		}
		if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, boom) || !slices.Equal(b.tried, []string{"claude"}) {
			t.Fatalf("err=%v tried=%v", err, b.tried)
		}
	})

	t.Run("all providers disabled", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		b.settings.Defaults.Providers = map[string]domain.ProviderPreferences{
			"claude": {Enabled: new(false)},
			"agy":    {Enabled: new(false)},
		}
		if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, ErrNoTranslator) || len(b.tried) != 0 {
			t.Fatalf("err=%v tried=%v", err, b.tried)
		}
	})

	t.Run("quota storage failure", func(t *testing.T) {
		b := newTranslateBench(t, tagged(goodJA))
		b.Quotas = brokenQuotas{b.db}
		if _, err := b.translate(t, "ja", sampleThought); err == nil || len(b.tried) != 0 {
			t.Fatalf("err=%v tried=%v", err, b.tried)
		}
	})
}

func TestTranslateTimeoutAndCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		b := newTranslateBench(t, "")
		b.reply = func(ctx context.Context, p string) (agent.Result, error) {
			if p == "claude" {
				time.Sleep(translateTimeout / 2)
				return agent.Result{}, &agent.StopLimit{Kind: agent.RateLimit}
			}
			<-ctx.Done()
			return agent.Result{}, ctx.Err()
		}
		start := time.Now()
		if _, err := b.translate(t, "ja", sampleThought); !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != translateTimeout {
			t.Fatalf("err=%v elapsed=%v", err, time.Since(start))
		}
	})

	b := newTranslateBench(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	b.reply = func(context.Context, string) (agent.Result, error) {
		cancel()
		return agent.Result{Text: "設定ファイルを確認します。"}, nil
	}
	if _, err := b.Translate(ctx, "", "/project", "ja", sampleThought, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
}
