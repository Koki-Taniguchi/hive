package domain

import (
	_ "embed"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

//go:embed testdata/completion.txt
var completionCases string

func TestCompletionMatchesLean(t *testing.T) {
	bits := strings.ReplaceAll(completionCases, "\n", "")
	if len(bits) != 3*4096 || strings.Trim(bits, "01") != "" {
		t.Fatal("incomplete finish table")
	}
	for mask := range 4096 {
		row := bits[3*mask : 3*mask+3]
		th, v := reservation()
		if mask&1 == 0 {
			v.Key = ""
		}
		th.Active = v.Key
		if mask&2 == 0 {
			th.Active = "other"
		}
		if mask&4 == 0 {
			v.At.Thread = "other"
		}
		if mask&8 == 0 {
			v.At.Epoch++
		}
		if mask&16 == 0 {
			v.At.Head++
		}
		if mask&32 == 0 {
			v.At.Project = "/other"
		}
		if mask&64 == 0 {
			v.At.Directory = "/other"
		}
		if mask&128 == 0 {
			v.At.Target.Profile = "other"
		}
		if mask&256 == 0 {
			v.At.Permission = ""
		}
		th.Plan, v.Plan = true, mask&512 != 0
		if mask&1024 == 0 {
			v.At.Prefix = "other"
		}
		if mask&2048 == 0 {
			v.Status = Running
		}
		if th.OwnsTurn(v) != (row[0] == '1') {
			t.Fatalf("mask=%012b owns=%c", mask, row[0])
		}
		for _, want := range []bool{row[1] == '1', row[2] == '1'} {
			after, err := th.Finish(v, time.Unix(7, 0))
			if (err == nil) != want || err != nil && !errors.Is(err, ErrStale) {
				t.Fatalf("mask=%012b want=%v err=%v", mask, want, err)
			}
			if err == nil {
				th = after.Thread
			}
		}
	}
}

func TestNoLateCompletionForAnyRunProperty(t *testing.T) {
	prop := func(id, dir, run, late string, epoch, head uint64) bool {
		th, v := reservation()
		th.ID, v.At.Thread = id, id
		th.Workspace.Directory, v.At.Directory = dir, dir
		th.Epoch, v.At.Epoch = epoch, epoch
		v.At.Head = head >> 1
		th.Head = v.At.Head + 1
		th.Active, v.Key = "k"+run, "k"+run
		c, err := th.Finish(v, time.Unix(7, 0))
		if err != nil {
			return false
		}
		v.Key = late
		_, err = c.Thread.Finish(v, time.Unix(8, 0))
		return errors.Is(err, ErrStale)
	}
	testprop.Config{Cases: 256, Seed: 7}.Check(t, prop)
}
