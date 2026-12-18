package usecase

import (
	"errors"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

// Enumerate transitions independently of model support and memory access.
// Rows are indexed by an existing plan and queue membership, respectively.
func TestPlanningTransitions(t *testing.T) {
	const (
		work = iota
		plan
		reject
	)
	for _, tc := range []struct {
		request bool
		mode    policy.Permission
		state   [2][2]int
	}{
		{false, "", [2][2]int{{work, work}, {plan, plan}}},
		{true, "", [2][2]int{{plan, plan}, {plan, plan}}},
		{false, policy.Default, [2][2]int{{work, work}, {work, reject}}},
		{false, policy.Bypass, [2][2]int{{work, work}, {work, reject}}},
		{true, policy.Auto, [2][2]int{{reject, reject}, {reject, reject}}},
	} {
		for mask := range 16 {
			active, queued := mask&1, (mask>>1)&1
			supported, write := mask&4 != 0, mask&8 != 0
			c := Submit{Plan: tc.request, Permission: tc.mode, WriteMemory: write}
			got, err := c.planning(domain.Thread{Plan: active == 1}, agent.Capabilities{Plan: supported}, queued == 1)
			state := tc.state[active][queued]
			want := state == plan && supported && !write
			failure := state != work && !want
			if got != want || (err != nil) != failure || errors.Is(err, ErrPlanUnavailable) != (state == plan && !supported) {
				t.Fatalf("request=%v permission=%q mask=%04b: got %v %v", tc.request, tc.mode, mask, got, err)
			}
		}
	}
}
