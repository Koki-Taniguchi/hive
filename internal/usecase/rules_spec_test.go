package usecase

import (
	_ "embed"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
)

var (
	//go:embed testdata/reconnect.txt
	reconnectCases string
	//go:embed testdata/grants.txt
	grantCases string
	//go:embed testdata/fallback.txt
	fallbackCases string
	//go:embed testdata/quota.txt
	quotaCases string
)

func TestReconnectWaitsMatchLean(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var waits []string
		var last time.Time
		d := &countingDriver{run: func(n int, _ agent.Request, _ agent.Hooks) (agent.Result, error) {
			if n > 1 {
				waits = append(waits, fmt.Sprint(int(time.Since(last).Seconds())))
			}
			last = time.Now()
			return agent.Result{}, errLost
		}}
		if _, err := runConnected(t.Context(), d, agent.Request{}, agent.Hooks{}, noSteers); !errors.Is(err, agent.ErrConnectionLost) {
			t.Fatal(err)
		}
		if got := strings.Join(waits, "\n") + "\n"; got != reconnectCases {
			t.Fatal(got)
		}
	})
}

func TestGrantsMatchLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(grantCases), "\n")
	if len(rows) != 32 {
		t.Fatal(rows)
	}
	for _, row := range rows {
		g := agent.Grant{Run: "run"}
		if row[1] == '1' {
			g.Secret = "secret"
		}
		turn := domain.Turn{Key: "other", Status: domain.Completed, GrantHash: grantHash(agent.Grant{Run: "run", Secret: "old"})}
		if row[0] == '1' {
			turn.Key = "run"
		}
		if row[2] == '1' {
			turn.Status = domain.Running
		}
		turn.At.Tools.Enabled = row[3] == '1'
		if row[4] == '1' {
			turn.GrantHash = grantHash(g)
		}
		if got := matchesGrant(g, turn); got != (row[6] == '1') {
			t.Error(row, got)
		}
	}
}

func TestFallbackMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(fallbackCases), "\n")
	if len(rows) != 16 {
		t.Fatal(rows)
	}
	failures := map[string][]error{
		"none":        {nil},
		"unavailable": {agent.ErrNotInstalled, ErrProviderDisabled},
		"limit":       {&agent.StopLimit{Kind: agent.UsageLimit}},
		"other":       {errors.New("exit status 1"), errLost},
	}
	for _, row := range rows {
		f := strings.Fields(row)
		var result Outcome
		result.Turn.Status = domain.Failed
		if f[1][0] == '1' {
			result.Turn.Status = domain.Completed
		}
		if f[1][1] == '1' {
			result.Turn.Reply.Usage.Limit = &agent.StopLimit{Kind: agent.UsageLimit}
		}
		if len(failures[f[0]]) == 0 {
			t.Fatal(row)
		}
		for _, err := range failures[f[0]] {
			if got := shouldFallbackChild(result, err); got != (f[2] == "1") {
				t.Error(row, err, got)
			}
		}
	}
}

func TestQuotaRecoveryMatchesLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(quotaCases), "\n")
	if len(rows) != 144 {
		t.Fatal(len(rows))
	}
	at := func(n int) time.Time { return time.Unix(1000+int64(n), 0) }
	for _, row := range rows {
		var account, windows int
		var allowed, low, want string
		if _, err := fmt.Sscan(row, &account, &windows, &allowed, &low, &want); err != nil {
			t.Fatal(row, err)
		}
		v := Observation{AccountAt: at(account), LimitsAt: at(windows)}
		if allowed != "-" {
			v.Allowed = new(allowed == "1")
		}
		switch low {
		case "0":
			v.Usage.Limits = []agent.Quota{{UsedPercent: 10}, {UsedPercent: 95}}
		case "1":
			v.Usage.Limits = []agent.Quota{{UsedPercent: 10}, {UsedPercent: 94}}
		}
		if got := recovered(v, at(1)); got != (want == "1") {
			t.Error(row, got)
		}
	}
}
