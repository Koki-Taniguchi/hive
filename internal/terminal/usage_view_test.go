package terminal

import (
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

func TestRefreshOutcomesExposeOnlyProfilePrefix(t *testing.T) {
	for state, message := range map[string]string{
		"updated":              "利用枠を取得しました",
		"unavailable":          "取得失敗。ログイン状態や接続を確認してください",
		"no_data":              "今回の応答に利用枠の値はありません",
		"unsupported":          "この CLI は利用枠の取得に未対応です",
		"busy":                 "CLI の更新中です",
		"not_installed":        "CLI が見つかりません",
		"unknown\nraw details": "利用枠の取得状況は不明です",
		"":                     "利用枠は未取得",
	} {
		t.Run(state, func(t *testing.T) {
			var out strings.Builder
			(Client{Out: &out}).render(host.Usage, host.Response{Usage: []usecase.Observation{
				{Target: policy.Target{Provider: "codex", Model: "selected", Profile: "12345678private"}, Check: state},
			}}, "")
			if out.String() != "codex/selected  [12345678]\n  "+message+"\n" {
				t.Fatal(out.String())
			}
		})
	}
}

func TestUsageWindowAtResetAndAtCapacity(t *testing.T) {
	var b strings.Builder
	now := time.Unix(10_000, 0).Local()
	future, past := now.Add(time.Second), now.Add(-time.Second)
	stamp := now.Format(time.RFC3339)
	v := usecase.Observation{Target: policy.Target{Provider: "pi", Model: "alias"}, Thread: "th", Ended: now, LimitsAt: now, AccountAt: now,
		Usage: agent.Usage{Model: "actual", Tokens: new(int64(0)), Context: new(int64(4)), Capacity: new(int64(100)),
			Limit: &agent.StopLimit{Kind: agent.SpendLimit, Windows: []agent.LimitWindow{{Name: "budget", ResetsAt: &past}}},
			Limits: []agent.Quota{{Name: "week", UsedPercent: 99, ResetsAt: &future}, {Name: "full", UsedPercent: 100},
				{Name: "expired", UsedPercent: 101, ResetsAt: &now}},
		}}
	renderUsage(&b, v, now)
	want := "pi/actual  [th]  " + stamp + "\n" +
		"  ターン 0  CLI累計 ?  文脈 4/100 tokens\n" +
		"  前回の実行  使用量の上限に達しました（支出上限）\n" +
		"  停止時の枠  budget  リセット " + past.Format(time.RFC3339) + "\n" +
		"  契約枠の情報 " + stamp + "\n" +
		"  week  使用 99.0%  残り 1.0%  リセット " + future.Format(time.RFC3339) + "\n" +
		"  full  使用 100.0%  残り 0.0%  リセット 不明（上限到達）\n" +
		"  expired  使用 101.0%  残り 0.0%  リセット " + stamp + "（リセット予定時刻を経過。再取得してください）\n"
	if b.String() != want {
		t.Fatalf("got %q want %q", b.String(), want)
	}
	b.Reset()
	v.Check = "unavailable"
	renderUsage(&b, v, now)
	includes(t, b.String(), "取得失敗", "利用枠の最終取得 "+stamp)
}

func TestLimitMessageSupersedesProviderFailure(t *testing.T) {
	var out strings.Builder
	turn := domain.Turn{Failure: "sensitive"}
	turn.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.RateLimit}
	renderFailure(&out, turn)
	if out.String() != "使用量の上限に達しました（リクエスト制限）\n  リセット時刻は不明です\n" {
		t.Fatal(out.String())
	}
}
