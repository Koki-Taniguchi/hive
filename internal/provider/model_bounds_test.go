package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestModelListBoundIsInclusiveAcrossAllProtocols(t *testing.T) {
	for _, n := range []int{1024, 1025} {
		var codex, claude, pi, agy strings.Builder
		list := func(s *strings.Builder, item string) {
			if s.Len() > 0 {
				s.WriteByte(',')
			}
			s.WriteString(item)
		}
		for i := range n {
			list(&codex, fmt.Sprintf(`{"model":"m-%d","displayName":"M"}`, i))
			list(&claude, fmt.Sprintf(`{"value":"m-%d","displayName":"M"}`, i))
			list(&pi, fmt.Sprintf(`{"id":"m-%d","provider":"p","name":"M"}`, i))
			fmt.Fprintf(&agy, "m-%d M\n", i)
		}
		plain, _ := json.Marshal(agy.String())
		for name, raw := range map[string]string{
			"codex":  codexReady + `{"id":2,"result":{"data":[` + codex.String() + `]}}`,
			"claude": modelInit + `{"models":[` + claude.String() + `]}}}`,
			"pi":     `{"type":"response","id":"models","command":"get_available_models","success":true,"data":{"models":[` + pi.String() + `]}}`,
			"agy":    string(plain),
		} {
			t.Run(fmt.Sprintf("%s/%d", name, n), func(t *testing.T) {
				a := New(script(raw), []string{"HOME=/h"}).adapters[name]
				v, err := a.readModels(t.Context())
				if n == 1024 {
					if err != nil || len(v) != n || !strings.HasSuffix(v[n-1].ID, "m-1023") {
						t.Fatal(len(v), err)
					}
				} else if err == nil || v != nil {
					t.Fatal("partial list", len(v), err)
				}
			})
		}
	}
}

func TestModelRowsRejectOverflowBeforeReplacingDestination(t *testing.T) {
	maximum := `[` + strings.Repeat(`"entry",`, 1023) + `"last"]`
	var accepted modelRows[string]
	if err := json.Unmarshal([]byte(maximum), &accepted); err != nil || len(accepted) != 1024 || accepted[1023] != "last" {
		t.Fatal(len(accepted), err)
	}
	list := modelRows[string]{"original"}
	overflow := strings.TrimSuffix(maximum, "]") + `,"more"]`
	if err := json.Unmarshal([]byte(overflow), &list); !errors.Is(err, errModelList) || len(list) != 1 || list[0] != "original" {
		t.Fatal("overflow replaced model list", len(list), err)
	}
}

func TestRegistryExposesOnlySupportedProbes(t *testing.T) {
	r := New(nil, nil)
	r.adapters["custom"] = adapter{binary: "custom"}
	c, err := r.Resolve("custom", "")
	if err != nil || c.ReadModels != nil || c.ReadLimits != nil {
		t.Fatal(c, err)
	}
}

func TestRowsRejectMalformedItemsWithoutPartialReplacement(t *testing.T) {
	for _, raw := range []string{`null`, `{}`, `false`, `["a",3]`, `["a",{}]`} {
		list := modelRows[string]{"original"}
		if err := json.Unmarshal([]byte(raw), &list); !errors.Is(err, errModelList) || len(list) != 1 || list[0] != "original" {
			t.Fatal(raw, list, err)
		}
	}
}

func TestCodexModelLimitAcrossPages(t *testing.T) {
	for _, hidden := range []bool{true, false} {
		one := codexReady + `{"id":2,"result":{"data":[` + strings.Repeat("{},", 1023) + `{}],"nextCursor":"a"}}`
		next := fmt.Sprintf(`{"id":3,"result":{"data":[{"model":"overflow","hidden":%t}]}}`, hidden)
		v, err := codexModels(script(one + next))
		if hidden && (len(v) != 1024 || err != nil) || !hidden && (v != nil || !errors.Is(err, errModelList)) {
			t.Fatal(hidden, len(v), err)
		}
	}
}

type cancelledModelRead struct{ cancel context.CancelFunc }

func (c cancelledModelRead) Exchange(_ context.Context, _ Launch, read func(Wire) error) error {
	defer c.cancel()
	return read(script(piList))
}

func TestCompletedModelProbeStillHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a := New(cancelledModelRead{cancel}, []string{"HOME=/p"}).adapters["pi"]
	if v, err := a.readModels(ctx); v != nil || !errors.Is(err, context.Canceled) {
		t.Fatal(v, err)
	}
}
