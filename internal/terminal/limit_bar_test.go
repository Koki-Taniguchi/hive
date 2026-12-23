package terminal

import (
	"bytes"
	"context"
	"errors"
	"math"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestSummarizeProviderLimitStates(t *testing.T) {
	now := time.Unix(100_000, 0).UTC()
	in30m := now.Add(30 * time.Minute)
	in2h := now.Add(2 * time.Hour)
	in4d := now.Add(96 * time.Hour)
	past := now.Add(-2 * time.Minute)
	old := now.Add(-10 * time.Minute)

	// Unfetched when missing or empty observation.
	if got := summarizeProviderLimit("agy", usecase.Observation{}, false, now); got.state != limitUnknown {
		t.Fatalf("missing obs = %+v", got)
	}
	if got := summarizeProviderLimit("agy", usecase.Observation{Ended: now}, true, now); got.state != limitUnknown {
		t.Fatalf("empty obs = %+v", got)
	}

	// Active windows: picks tightest unexpired window, ignores expired and invalid values.
	obs := usecase.Observation{
		Target:   policy.Target{Provider: "claude"},
		LimitsAt: now,
		Usage: agent.Usage{Limits: []agent.Quota{
			{Name: "bad_neg", UsedPercent: -5},
			{Name: "bad_nan", UsedPercent: math.NaN()},
			{Name: "five_hour", UsedPercent: 95, ResetsAt: &past},
			{Name: "seven_day_opus", UsedPercent: 36, ResetsAt: &in4d},
			{Name: "seven_day", UsedPercent: 20, ResetsAt: &in4d},
		}},
	}
	got := summarizeProviderLimit("claude", obs, true, now)
	if got.state != limitActive || got.leftPct != 64 || got.windowTag != "7d" {
		t.Fatalf("active fallback over expired = %+v", got)
	}

	// Tie-breaking on equal UsedPercent: earlier ResetsAt wins, then alphabetical Name.
	tied := usecase.Observation{
		Target: policy.Target{Provider: "codex"},
		Usage: agent.Usage{Limits: []agent.Quota{
			{Name: "z_window", UsedPercent: 50},
			{Name: "codex/weekly", UsedPercent: 50, ResetsAt: &in4d},
			{Name: "codex/5h", UsedPercent: 50, ResetsAt: &in2h},
		}},
	}
	if got := summarizeProviderLimit("codex", tied, true, now); got.state != limitActive || got.windowTag != "5h" {
		t.Fatalf("earlier reset tie-break = %+v", got)
	}
	tiedName := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Usage: agent.Usage{Limits: []agent.Quota{
			{Name: "b", UsedPercent: 40, ResetsAt: &in2h},
			{Name: "a", UsedPercent: 40, ResetsAt: &in2h},
		}},
	}
	if got := summarizeProviderLimit("agy", tiedName, true, now); got.state != limitActive || got.leftPct != 60 {
		t.Fatalf("same reset tie-break = %+v", got)
	}

	// All windows past reset -> stale.
	expiredOnly := usecase.Observation{
		Target: policy.Target{Provider: "claude"},
		Usage:  agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 80, ResetsAt: &past}}},
	}
	if got := summarizeProviderLimit("claude", expiredOnly, true, now); got.state != limitStale {
		t.Fatalf("expired windows = %+v", got)
	}

	// Exhausted window without reset: limited while fresh, stale after 5m.
	noResetFresh := usecase.Observation{
		Target:   policy.Target{Provider: "codex"},
		LimitsAt: now.Add(-time.Minute),
		Usage:    agent.Usage{Limits: []agent.Quota{{Name: "codex/primary", UsedPercent: 100}}},
	}
	if got := summarizeProviderLimit("codex", noResetFresh, true, now); got.state != limitReached || got.resetsIn != 0 {
		t.Fatalf("fresh no-reset 100%% = %+v", got)
	}
	noResetOld := noResetFresh
	noResetOld.LimitsAt = old
	if got := summarizeProviderLimit("codex", noResetOld, true, now); got.state != limitStale {
		t.Fatalf("stale no-reset 100%% = %+v", got)
	}

	// Exhausted window with future reset -> limitReached with reset duration; multiple exhausted windows use latest.
	exhausted := usecase.Observation{
		Target: policy.Target{Provider: "codex"},
		Usage: agent.Usage{Limits: []agent.Quota{
			{Name: "codex/5h", UsedPercent: 100, ResetsAt: &in30m},
			{Name: "codex/weekly", UsedPercent: 100, ResetsAt: &in2h},
		}},
	}
	if got := summarizeProviderLimit("codex", exhausted, true, now); got.state != limitReached || got.resetsIn != 2*time.Hour {
		t.Fatalf("exhausted with resets = %+v", got)
	}

	// Account denial (Allowed=false): limited while fresh, stale after 5m.
	denied := usecase.Observation{
		Target:    policy.Target{Provider: "codex"},
		AccountAt: now.Add(-time.Minute),
		Allowed:   new(false),
	}
	if got := summarizeProviderLimit("codex", denied, true, now); got.state != limitReached {
		t.Fatalf("fresh denied = %+v", got)
	}
	denied.AccountAt = old
	if got := summarizeProviderLimit("codex", denied, true, now); got.state != limitStale {
		t.Fatalf("stale denied = %+v", got)
	}

	// Newer Allowed=true supersedes older 100% window -> limitOK.
	recoveredAccount := usecase.Observation{
		Target:    policy.Target{Provider: "codex"},
		LimitsAt:  old,
		AccountAt: now,
		Allowed:   new(true),
		Usage:     agent.Usage{Limits: []agent.Quota{{Name: "codex/5h", UsedPercent: 100, ResetsAt: &in30m}}},
	}
	if got := summarizeProviderLimit("codex", recoveredAccount, true, now); got.state != limitOK {
		t.Fatalf("account recovered = %+v", got)
	}

	// StopLimit: active RateLimit uses 1m fallback or later exhausted window; SessionBudget is ignored;
	// expired StopLimit becomes stale; newer healthy LimitsAt recovers StopLimit.
	rateStopped := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Ended:  now.Add(-20 * time.Second),
		Usage:  agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}},
	}
	if got := summarizeProviderLimit("agy", rateStopped, true, now); got.state != limitReached || got.resetsIn != 40*time.Second {
		t.Fatalf("active rate stop = %+v", got)
	}
	rateStoppedNoEnd := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Usage:  agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}},
	}
	if got := summarizeProviderLimit("agy", rateStoppedNoEnd, true, now); got.state != limitReached || got.resetsIn != 0 {
		t.Fatalf("zero-ended stop = %+v", got)
	}
	windowStopped := usecase.Observation{
		Target: policy.Target{Provider: "claude"},
		Ended:  now.Add(-time.Minute),
		Usage: agent.Usage{Limit: &agent.StopLimit{
			Kind:    agent.UsageLimit,
			Windows: []agent.LimitWindow{{Name: "five_hour", ResetsAt: &in30m}},
		}},
	}
	if got := summarizeProviderLimit("claude", windowStopped, true, now); got.state != limitReached || got.resetsIn != 30*time.Minute {
		t.Fatalf("windowed stop = %+v", got)
	}
	expiredStop := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Ended:  old,
		Usage:  agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit}},
	}
	if got := summarizeProviderLimit("agy", expiredStop, true, now); got.state != limitStale {
		t.Fatalf("expired stop = %+v", got)
	}
	recoveredStop := usecase.Observation{
		Target:   policy.Target{Provider: "claude"},
		Ended:    old,
		LimitsAt: now,
		Usage: agent.Usage{
			Limit:  &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{Name: "five_hour", ResetsAt: &in2h}}},
			Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 10, ResetsAt: &in2h}},
		},
	}
	if got := summarizeProviderLimit("claude", recoveredStop, true, now); got.state != limitActive || got.leftPct != 90 {
		t.Fatalf("recovered stop = %+v", got)
	}
	recoveredStopByAccount := usecase.Observation{
		Target:    policy.Target{Provider: "codex"},
		Ended:     old,
		AccountAt: now,
		Allowed:   new(true),
		Usage:     agent.Usage{Limit: &agent.StopLimit{Kind: agent.UsageLimit, Windows: []agent.LimitWindow{{Name: "5h", ResetsAt: &in2h}}}},
	}
	if got := summarizeProviderLimit("codex", recoveredStopByAccount, true, now); got.state != limitOK {
		t.Fatalf("account recovered stop = %+v", got)
	}
	sessionBudget := usecase.Observation{
		Target: policy.Target{Provider: "claude"},
		Ended:  now,
		Usage: agent.Usage{
			Limit:  &agent.StopLimit{Kind: agent.SessionBudget},
			Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 25, ResetsAt: &in2h}},
		},
	}
	if got := summarizeProviderLimit("claude", sessionBudget, true, now); got.state != limitActive || got.leftPct != 75 {
		t.Fatalf("session budget should not mark provider limited: %+v", got)
	}

	// Pauses: provider-wide pause vs model-scoped inferred pause (with and without active windows).
	provPause := usecase.Observation{
		Target: policy.Target{Provider: "codex"},
		Pauses: []domain.QuotaPause{
			{Kind: agent.UsageLimit, Until: past},
			{Kind: agent.UsageLimit, Until: in30m},
			{Kind: agent.RateLimit, Until: in2h},
		},
	}
	if got := summarizeProviderLimit("codex", provPause, true, now); got.state != limitReached || got.resetsIn != 2*time.Hour {
		t.Fatalf("provider pause = %+v", got)
	}
	modelPauseOnly := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Pauses: []domain.QuotaPause{
			{Kind: agent.UsageLimit, Inferred: true, Model: "gemini-4-neon-high", Until: in30m},
		},
	}
	if got := summarizeProviderLimit("agy", modelPauseOnly, true, now); got.state != limitPaused || got.resetsIn != 30*time.Minute {
		t.Fatalf("model pause only = %+v", got)
	}
	modelPauseWithWindow := usecase.Observation{
		Target: policy.Target{Provider: "agy"},
		Usage:  agent.Usage{Limits: []agent.Quota{{Name: "gemini-weekly", UsedPercent: 20, ResetsAt: &in4d}}},
		Pauses: []domain.QuotaPause{{Kind: agent.UsageLimit, Inferred: true, Model: "gemini-4-neon-high", Until: in30m}},
	}
	if got := summarizeProviderLimit("agy", modelPauseWithWindow, true, now); got.state != limitActive || !got.hasPaused || got.leftPct != 80 {
		t.Fatalf("model pause with window = %+v", got)
	}
}

func TestLimitFormattingAndWidthAdaptation(t *testing.T) {
	// Helper coverage: window tags, percent formatting, duration formatting.
	for in, want := range map[string]string{
		"five_hour":     "5h",
		"codex/5h":      "5h",
		"300min":        "5h",
		"seven_day":     "7d",
		"seven_day_pro": "7d",
		"codex/weekly":  "7d",
		"10080min":      "7d",
		"gemini-weekly": "7d",
		"custom_bucket": "",
	} {
		if got := shortWindowTag(in); got != want {
			t.Errorf("shortWindowTag(%q) = %q, want %q", in, got, want)
		}
	}
	if formatLeftPercent(0) != "0%" || formatLeftPercent(0.3) != "<1%" || formatLeftPercent(64.4) != "64%" || formatLeftPercent(100) != "100%" {
		t.Fatalf("unexpected formatLeftPercent")
	}
	for _, tc := range []struct {
		d    time.Duration
		want string
	}{
		{0, ""},
		{25 * time.Second, "<1m"},
		{12 * time.Minute, "12m"},
		{75 * time.Minute, "1h15m"},
		{2 * time.Hour, "2h00m"},
		{12*time.Hour + 30*time.Minute, "12h30m"},
		{23*time.Hour + 59*time.Minute, "23h59m"},
		{23*time.Hour + 59*time.Minute + time.Second, "1d00h00m"},
		{24 * time.Hour, "1d00h00m"},
		{24*time.Hour + time.Second, "1d00h01m"},
		{24*time.Hour + 5*time.Minute, "1d00h05m"},
		{26 * time.Hour, "1d02h00m"},
		{48 * time.Hour, "2d00h00m"},
		{127*time.Hour + 2*time.Minute, "5d07h02m"},
		{136*time.Hour + 44*time.Minute, "5d16h44m"},
	} {
		if got := formatLimitDuration(tc.d); got != tc.want {
			t.Errorf("formatLimitDuration(%v) = %q, want %q", tc.d, got, tc.want)
		}
	}

	items := [3]providerLimitSummary{
		{provider: "claude", state: limitActive, usedPct: 36, leftPct: 64, win5h: &windowRemain{usedPct: 36, leftPct: 64}, win7d: &windowRemain{usedPct: 10, leftPct: 90}},
		{provider: "codex", state: limitReached, resetsIn: 12 * time.Minute},
		{provider: "agy", state: limitActive, usedPct: 92, leftPct: 8},
	}
	st := style{on: true}
	wide := formatLimitsRow(st, items, 100)
	if plain := withoutSGR(wide); plain != "limits  claude 5h 64% 7d 90% · codex limit (12m) · agy 8% left" {
		t.Fatalf("wide row = %q", plain)
	}
	if !strings.Contains(wide, "\033[32m64%") || !strings.Contains(wide, "\033[31mlimit") || !strings.Contains(wide, "\033[31m8% left") {
		t.Fatalf("missing ANSI tones in %q", wide)
	}

	// Narrower tiers progressively shorten without overflowing width.
	for _, w := range []int{56, 48, 34, 24, 16, 8} {
		row := formatLimitsRow(st, items, w)
		if vw := lineinput.VisibleWidth(row); vw > w {
			t.Fatalf("width %d overflowed (%d): %q", w, vw, withoutSGR(row))
		}
	}
	if plain := withoutSGR(formatLimitsRow(style{}, items, 58)); plain != "claude 5h 64% 7d 90% · codex limit (12m) · agy 8% left" {
		t.Fatalf("countdown row = %q", plain)
	}
	if plain := withoutSGR(formatLimitsRow(style{}, items, 48)); plain != "claude 64%/90% · codex limit (12m) · agy 8% left" {
		t.Fatalf("brief row = %q", plain)
	}
	if plain := withoutSGR(formatLimitsRow(style{}, items, 38)); plain != "claude 64%/90% · codex limit · agy 8%" {
		t.Fatalf("compact row = %q", plain)
	}
	if plain := withoutSGR(formatLimitsRow(style{}, items, 26)); plain != "cl:64/90 cx:limit agy:8%" {
		t.Fatalf("tiny row = %q", plain)
	}

	// Render paused, stale, ok, unknown, yellow 70..89%, and active+paused tones.
	mixed := [3]providerLimitSummary{
		{provider: "claude", state: limitActive, usedPct: 75, leftPct: 25, hasPaused: true},
		{provider: "codex", state: limitOK},
		{provider: "agy", state: limitPaused, resetsIn: 5 * time.Minute},
	}
	mixedRow := formatLimitsRow(st, mixed, 120)
	if plain := withoutSGR(mixedRow); plain != "limits  claude 25% left (paused) · codex ok · agy paused (5m)" {
		t.Fatalf("mixed row = %q", plain)
	}
	if !strings.Contains(mixedRow, "\033[33m25% left") || !strings.Contains(mixedRow, "\033[32mok") || !strings.Contains(mixedRow, "\033[33mpaused") {
		t.Fatalf("mixed ANSI = %q", mixedRow)
	}
	staleUnknown := [3]providerLimitSummary{
		{provider: "claude", state: limitStale},
		{provider: "codex", state: limitUnknown},
		{provider: "agy", state: limitUnknown},
	}
	if plain := withoutSGR(formatLimitsRow(st, staleUnknown, 80)); plain != "limits  claude stale · codex -- · agy --" {
		t.Fatalf("stale/unknown row = %q", plain)
	}
}

func TestComposerFooterIncludesLimitsRowWhenEnabled(t *testing.T) {
	now := time.Unix(200_000, 0).UTC()
	in1h := now.Add(time.Hour)
	c := Client{ANSI: true, now: func() time.Time { return now }}
	var info statusSummary
	info.showLimits = true
	info.observeUsage([]usecase.Observation{
		{Target: policy.Target{Provider: "claude"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 20, ResetsAt: &in1h}}}},
		{Target: policy.Target{Provider: "codex"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "codex/weekly", UsedPercent: 80, ResetsAt: &in1h}}}},
		{Target: policy.Target{Provider: "antigravity"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "gemini-weekly", UsedPercent: 50, ResetsAt: &in1h}}}},
		{Target: policy.Target{Provider: "pi"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "ignored", UsedPercent: 99}}}},
	}, true)
	// Duplicate provider observation keeps the newer timestamp.
	info.observeUsage([]usecase.Observation{
		{Target: policy.Target{Provider: "claude"}, LimitsAt: now.Add(time.Minute), Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 30, ResetsAt: &in1h}}}},
		{Target: policy.Target{Provider: "claude"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 90, ResetsAt: &in1h}}}},
	}, false)

	d := dialogue{provider: "claude", model: "opus", busy: "reject"}
	footer := withoutSGR(c.composerFooter(d, info, orchestratorState{}, 0, 100))
	rows := strings.Split(footer, "\n")
	if len(rows) != 3 {
		t.Fatalf("expected 3 footer rows, got %d:\n%s", len(rows), footer)
	}
	if rows[0] != "claude/opus" || rows[1] != "limits  claude 5h 70%(1h00m) · codex 7d 20%(1h00m) · agy 7d 50%(1h00m)" || !strings.Contains(rows[2], "default mode") {
		t.Fatalf("unexpected rows:\n%q", rows)
	}

	// Narrow footer must never exceed width on any row.
	narrow := c.composerFooter(d, info, orchestratorState{}, 0, 20)
	for row := range strings.SplitSeq(narrow, "\n") {
		if vw := lineinput.VisibleWidth(row); vw > 20 {
			t.Fatalf("narrow row exceeded 20 (%d): %q", vw, withoutSGR(row))
		}
	}

	// observeTurn updates provider limits in memory and resetThread preserves account limits.
	info.observeTurn(domain.Turn{
		Ended: now.Add(2 * time.Minute),
		At:    policy.Anchor{Target: policy.Target{Provider: "claude"}},
		Reply: agent.Result{Usage: agent.Usage{
			Context:  new(int64(50)),
			Capacity: new(int64(100)),
			Limits:   []agent.Quota{{Name: "five_hour", UsedPercent: 45, ResetsAt: &in1h}},
		}},
	})
	info.observeTurn(domain.Turn{
		Ended: now.Add(2 * time.Minute),
		At:    policy.Anchor{Target: policy.Target{Provider: "pi"}},
		Reply: agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "x", UsedPercent: 99}}}},
	})
	info.resetThread()
	if info.hasCtx || !info.showLimits {
		t.Fatalf("resetThread broke state: %+v", info)
	}
	afterReset := withoutSGR(c.composerFooter(d, info, orchestratorState{}, 0, 100))
	if !strings.Contains(afterReset, "claude 5h 55%") {
		t.Fatalf("turn limit lost after resetThread:\n%s", afterReset)
	}
}

func TestREPLStatusBarLimitsCacheFirstAndUpdates(t *testing.T) {
	now := time.Unix(300_000, 0).UTC()
	in2h := now.Add(2 * time.Hour)
	in10m := now.Add(10 * time.Minute)
	var out, errOut bytes.Buffer

	var cacheReads, refreshCalls int
	claudeUsed := 25.0
	agyHasData := false
	failCache := false

	api := fakeAPI(func(_ context.Context, q host.Request, _ host.Events) (host.Response, error) {
		switch q.Op {
		case host.Usage:
			if q.Refresh {
				refreshCalls++
				if q.Provider == "agy" {
					agyHasData = true
					return host.Response{Usage: []usecase.Observation{
						{Target: policy.Target{Provider: "agy"}, LimitsAt: now, Check: "updated", Usage: agent.Usage{Limits: []agent.Quota{{Name: "bucket", UsedPercent: 40, ResetsAt: &in2h}}}},
					}}, nil
				}
				return host.Response{Usage: []usecase.Observation{
					{Target: policy.Target{Provider: "claude"}, LimitsAt: now, Check: "updated", Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: claudeUsed, ResetsAt: &in2h}}}},
					{Target: policy.Target{Provider: "codex"}, LimitsAt: now, Check: "updated", Usage: agent.Usage{Limits: []agent.Quota{{Name: "codex/5h", UsedPercent: 100, ResetsAt: &in10m}}}},
					{Target: policy.Target{Provider: "agy"}, LimitsAt: now, Check: "updated", Usage: agent.Usage{Limits: []agent.Quota{{Name: "bucket", UsedPercent: 40, ResetsAt: &in2h}}}},
				}}, nil
			}
			if !q.CurrentProfiles {
				t.Errorf("unexpected non-current-profile usage request: %+v", q)
			}
			cacheReads++
			if failCache {
				return host.Response{}, errors.New("temporary journal error")
			}
			rows := []usecase.Observation{
				{Target: policy.Target{Provider: "claude"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: claudeUsed, ResetsAt: &in2h}}}},
				{Target: policy.Target{Provider: "codex"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "codex/5h", UsedPercent: 100, ResetsAt: &in10m}}}},
			}
			if agyHasData {
				rows = append(rows, usecase.Observation{Target: policy.Target{Provider: "agy"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{{Name: "bucket", UsedPercent: 40, ResetsAt: &in2h}}}})
			}
			return host.Response{Usage: rows}, nil
		case host.Send:
			claudeUsed = 55.0
			return host.Response{Outcome: &usecase.Outcome{
				Turn: domain.Turn{
					Key:    q.Submit.Key,
					Status: domain.Completed,
					Route:  policy.Fresh,
					At:     policy.Anchor{Thread: "t1", Target: policy.Target{Provider: "claude"}},
					Reply: agent.Result{
						Text: "ok",
						Usage: agent.Usage{
							Limits: []agent.Quota{{Name: "five_hour", UsedPercent: claudeUsed, ResetsAt: &in2h}},
						},
					},
				},
			}}, nil
		}
		return host.Response{}, nil
	})

	// 1) Initial prompt loads cache once (no Refresh);
	// 2) Local commands (/help, /clear) do NOT re-read cache within TTL;
	// 3) /usage --refresh --provider agy merges agy while preserving claude & codex without an extra cache read;
	// 4) Sending a prompt updates claude via cache reload on the next line;
	// 5) /exit.
	script := strings.Join([]string{
		"/help",
		"/clear",
		"/usage --refresh --provider agy",
		"hello",
		"/exit",
	}, "\r") + "\r"

	c := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		now:         func() time.Time { return now },
		In:          strings.NewReader(script),
		Out:         &out,
		Err:         &errOut,
		Raw:         func() (func(), error) { return func() {}, nil },
		Width:       func() int { return 100 },
	}
	in := lineinput.New(c.In, c.Err)
	if err := c.repl(context.Background(), launch{dir: "/repo", provider: "claude"}, in); err != nil {
		t.Fatal(err)
	}
	// Cache reads: 1 at startup + 1 after "hello" turn = 2 total (NOT on /help, /clear, or /usage --refresh).
	if cacheReads != 2 || refreshCalls != 1 {
		t.Fatalf("cacheReads=%d refreshCalls=%d, want 2 and 1", cacheReads, refreshCalls)
	}
	plain := withoutSGR(out.String())
	for _, want := range []string{
		"limits  claude 5h 75%(2h00m) · codex 5h 0%(10m) · agy --",
		"limits  claude 5h 75%(2h00m) · codex 5h 0%(10m) · agy 60% left (2h00m)",
		"limits  claude 5h 45%(2h00m) · codex 5h 0%(10m) · agy 60% left (2h00m)",
	} {
		if !strings.Contains(plain, want) {
			t.Errorf("missing expected status bar update %q in output", want)
		}
	}

	// Verify transient cache error does not wipe last known limits and TTL triggers refresh after expiry.
	out.Reset()
	errOut.Reset()
	cacheReads = 0
	step := 0
	clock := now
	c2 := Client{
		Projects:    fixtureProjects{},
		API:         api,
		ANSI:        true,
		Interactive: true,
		now: func() time.Time {
			step++
			if step >= 3 {
				failCache = true
				clock = now.Add(limitsCacheTTL + time.Second)
			}
			return clock
		},
		In:    strings.NewReader("/help\r/help\r/exit\r"),
		Out:   &out,
		Err:   &errOut,
		Raw:   func() (func(), error) { return func() {}, nil },
		Width: func() int { return 100 },
	}
	if err := c2.repl(context.Background(), launch{dir: "/repo", provider: "claude"}, lineinput.New(c2.In, c2.Err)); err != nil {
		t.Fatal(err)
	}
	if cacheReads != 2 {
		t.Fatalf("expected initial read + 1 TTL retry after expiry, got %d", cacheReads)
	}
	if !strings.Contains(withoutSGR(out.String()), "limits  claude 5h 45%(2h00m) · codex 5h 0%(10m) · agy 60% left (2h00m)") {
		t.Fatalf("transient error wiped prior limits: %q", withoutSGR(out.String()))
	}
}

func TestExpiredCodexLimitsWithSameSnapshotAllowedShowsStale(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	past := now.Add(-time.Minute)
	snap := now.Add(-time.Hour)
	obs := usecase.Observation{
		Target:    policy.Target{Provider: "codex"},
		Allowed:   new(true),
		AccountAt: snap,
		LimitsAt:  snap,
		Usage: agent.Usage{
			Limits: []agent.Quota{{Name: "codex/5h", UsedPercent: 30, ResetsAt: &past}},
		},
	}
	got := summarizeProviderLimit("codex", obs, true, now)
	if got.state != limitStale {
		t.Fatalf("same-snapshot expired windows got state=%v, want limitStale", got.state)
	}

	// Older turn must not overwrite newer Ended, and newer healthy turn clears stale pauses.
	s := statusSummary{}
	s.observeUsage([]usecase.Observation{{
		Target:   policy.Target{Provider: "claude"},
		Ended:    now,
		LimitsAt: now.Add(-time.Minute),
		Pauses:   []domain.QuotaPause{{Kind: agent.UsageLimit, Until: now.Add(5 * time.Minute)}},
	}}, true)
	s.observeTurnLimit(domain.Turn{
		At:    policy.Anchor{Target: policy.Target{Provider: "claude", Model: "old"}},
		Ended: now.Add(-10 * time.Minute),
		Reply: agent.Result{Usage: agent.Usage{Limit: &agent.StopLimit{Kind: agent.RateLimit}}},
	})
	if s.limits["claude"].Ended != now || s.limits["claude"].Usage.Limit != nil {
		t.Fatalf("older turn overwrote newer observation: %+v", s.limits["claude"])
	}
	future := now.Add(time.Hour)
	s.observeTurnLimit(domain.Turn{
		At:    policy.Anchor{Target: policy.Target{Provider: "claude", Model: "opus"}},
		Ended: now.Add(time.Minute),
		Reply: agent.Result{Usage: agent.Usage{Limits: []agent.Quota{{Name: "five_hour", UsedPercent: 20, ResetsAt: &future}}}},
	})
	if len(s.limits["claude"].Pauses) != 0 {
		t.Fatalf("healthy turn did not clear stale pauses: %+v", s.limits["claude"].Pauses)
	}
}

func TestCountdownsAdaptToWidth(t *testing.T) {
	now := time.Unix(100_000, 0).UTC()
	quota := func(name string, used float64, reset time.Duration) agent.Quota {
		q := agent.Quota{Name: name, UsedPercent: used}
		if reset != 0 {
			q.ResetsAt = new(now.Add(reset))
		}
		return q
	}
	s := statusSummary{}
	s.observeUsage([]usecase.Observation{
		{Target: policy.Target{Provider: "claude"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{quota("five_hour", 36, 125*time.Minute), quota("seven_day", 10, 96*time.Hour)}}},
		{Target: policy.Target{Provider: "codex"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{quota("codex/weekly", 36, 120*time.Hour)}}},
		{Target: policy.Target{Provider: "agy"}, LimitsAt: now, Usage: agent.Usage{Limits: []agent.Quota{
			quota("gemini-weekly", 75, 18*time.Hour), quota("gemini-5h", 2, 289*time.Minute), quota("3p-weekly", 0, 0), quota("3p-5h", 0, 0),
		}}},
	}, true)
	items := s.limitSummaries(now)
	for width, want := range map[int]string{
		110: "limits  claude 5h 64%(2h05m) 7d 90%(4d00h00m) · codex 7d 64%(5d00h00m) · agy 5h 98%(4h49m) 7d 25%(18h00m)",
		104: "claude 5h 64%(2h05m) 7d 90%(4d00h00m) · codex 7d 64%(5d00h00m) · agy 5h 98%(4h49m) 7d 25%(18h00m)",
		89:  "claude 5h 64%(2h05m) 7d 90% · codex 7d 64%(5d00h00m) · agy 5h 98% 7d 25%(18h00m)",
		69:  "claude 64%(2h05m)/90% · codex 64%(5d00h00m) · agy 98%/25%(18h00m)",
		55:  "claude 5h 64% 7d 90% · codex 7d 64% · agy 5h 98% 7d 25%",
		45:  "claude 64%/90% · codex 64% · agy 98%/25%",
		30:  "cl:64/90 cx:64 agy:98/25",
	} {
		if got := formatLimitsRow(style{}, items, width); got != want {
			t.Errorf("width %d = %q, want %q", width, got, want)
		}
	}

	// Past and unknown resets have no countdown. Exhausted windows that
	// share a provider wait for the later one.
	mixed := func(limits ...agent.Quota) string {
		item := summarizeProviderLimit("agy", usecase.Observation{LimitsAt: now, Usage: agent.Usage{Limits: limits}}, true, now)
		return renderLimitItem(style{}, item, limitNearest)
	}
	for _, tc := range []struct{ got, want string }{
		{mixed(quota("gemini-5h", 50, -time.Minute), quota("gemini-weekly", 20, 0)), "agy 7d 80%"},
		{mixed(quota("gemini-5h", 50, -time.Minute)), "agy stale"},
		{mixed(quota("gemini-5h", 100, time.Hour), quota("gemini-weekly", 100, 48*time.Hour)), "agy 5h 0% 7d 0%(2d00h00m)"},
		{mixed(quota("gemini-5h", 100, time.Hour), quota("gemini-weekly", 20, 48*time.Hour)), "agy 5h 0%(1h00m) 7d 80%"},
		{mixed(quota("other", 40, 30*time.Minute)), "agy 60% left (30m)"},
		{mixed(quota("other", 40, 0)), "agy 60% left"},
		{mixed(quota("other", 100, time.Hour), quota("more", 40, 30*time.Minute)), "agy limit (1h00m)"},
	} {
		if tc.got != tc.want {
			t.Errorf("got %q, want %q", tc.got, tc.want)
		}
	}
}

func TestAgyProbeFillsMissingQuotaWithoutBlocking(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var calls, notified int
		api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
			calls++
			if q.Op != host.Usage || q.Provider != "agy" || !q.Refresh || q.Thread != "" {
				t.Errorf("unexpected request: %+v", q)
			}
			time.Sleep(6 * time.Second)
			return host.Response{Usage: []usecase.Observation{
				{Target: policy.Target{Provider: "claude"}, LimitsAt: time.Now()},
				{Target: policy.Target{Provider: "antigravity"}, LimitsAt: time.Now(), Usage: agent.Usage{Limits: []agent.Quota{
					{Name: "gemini-5h", UsedPercent: 2, ResetsAt: new(time.Now().Add(2 * time.Minute))},
				}}},
			}}, ctx.Err()
		})
		var p agyProbe
		defer p.close()
		var s statusSummary
		start := func() bool { return p.start(t.Context(), api, s, time.Now(), func() { notified++ }) }

		began := time.Now()
		if p.collect(&s) || !start() || start() || p.collect(&s) || time.Since(began) != 0 {
			t.Fatal("probe blocked or ran twice")
		}
		time.Sleep(7 * time.Second)
		synctest.Wait()
		if notified != 1 || !p.collect(&s) || p.collect(&s) || len(s.limits) != 1 || len(s.limits["agy"].Usage.Limits) != 1 {
			t.Fatalf("notified=%d limits=%+v", notified, s.limits)
		}
		// Neither fresh quota nor a reset inside the interval starts another.
		if start() {
			t.Fatal("fresh quota probed")
		}
		time.Sleep(3 * time.Minute)
		if !agyQuotaOutdated(s.limits["agy"], time.Now()) || start() {
			t.Fatal("interval ignored")
		}
		time.Sleep(2 * time.Minute)
		if !start() {
			t.Fatal("outdated quota not probed")
		}
		// A newer limit from a turn wins over the running probe.
		newer := usecase.Observation{Target: policy.Target{Provider: "agy"}, Ended: time.Now().Add(time.Minute)}
		s.observeUsage([]usecase.Observation{newer}, true)
		time.Sleep(7 * time.Second)
		synctest.Wait()
		if p.collect(&s) || !s.limits["agy"].Ended.Equal(newer.Ended) || calls != 2 {
			t.Fatalf("calls=%d limits=%+v", calls, s.limits)
		}
	})
}

func TestAgyProbeFailureKeepsLimitsAndBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		calls := 0
		api := fakeAPI(func(ctx context.Context, _ host.Request, _ host.Events) (host.Response, error) {
			calls++
			<-ctx.Done()
			return host.Response{Usage: []usecase.Observation{{Target: policy.Target{Provider: "agy"}, LimitsAt: time.Now()}}}, ctx.Err()
		})
		s := statusSummary{}
		old := time.Now().Add(-time.Hour)
		s.observeUsage([]usecase.Observation{{Target: policy.Target{Provider: "agy"}, LimitsAt: old}}, true)
		var p agyProbe
		p.close() // before any probe
		if !p.start(t.Context(), api, s, time.Now(), nil) {
			t.Fatal("not started")
		}
		time.Sleep(agyProbeTimeout)
		synctest.Wait()
		if p.collect(&s) || !s.limits["agy"].LimitsAt.Equal(old) || p.start(t.Context(), api, s, time.Now(), nil) {
			t.Fatal("failure changed limits or retried at once")
		}
		time.Sleep(agyProbeInterval)
		if !p.start(t.Context(), api, s, time.Now(), nil) {
			t.Fatal("no retry after the interval")
		}
		synctest.Wait()
		began := time.Now()
		p.close()
		if time.Since(began) != 0 || calls != 2 {
			t.Fatalf("close waited %v, calls=%d", time.Since(began), calls)
		}
	})
}
