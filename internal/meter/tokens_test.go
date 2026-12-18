package meter

import (
	"math"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestCounterConventionProperty(t *testing.T) {
	testprop.Config{Cases: 2000}.Check(t, func(i, o, r, w uint32) bool {
		v := Tokens{Input: int64(i), Output: int64(o), Read: int64(r), Write: int64(w)}
		total := v.Total()
		for _, n := range []int64{v.Input, v.Input + v.Read, v.Input + v.Read + v.Write} {
			got := Split(&n, &v.Output, total, v.Read, v.Write)
			if got == nil || *got != v {
				return false
			}
			if both := Add(got, &v); both == nil || *both.Total() != *total*2 {
				return false
			}
		}
		return true
	})
}

func TestNoFabricatedTotals(t *testing.T) {
	z, x, y, n, max := int64(0), int64(3), int64(2), int64(-1), int64(math.MaxInt64)
	for _, v := range []*Tokens{
		Split(nil, &x, &x, 0, 0), Split(&z, nil, &x, 0, 0), Split(&x, &y, nil, 0, 0), Split(&x, &y, &x, 0, 0),
		Split(&z, &x, &y, 0, 0), Split(&y, &x, &x, 0, 0), Split(&n, &y, &x, 0, 0), Split(&z, &n, &x, 0, 0),
		Split(&z, &z, &z, 1, 0), Split(&z, &z, &z, -1, 0), Split(&max, &x, &max, 0, 0),
		Add(nil, &Tokens{}), Add(&Tokens{}, nil), Add(&Tokens{Input: -1}, &Tokens{}),
		Add(&Tokens{}, &Tokens{Output: -1}), Add(&Tokens{Read: max}, &Tokens{Write: 1}),
	} {
		if v != nil {
			t.Fatal(v)
		}
	}
	if got := Split(&z, &z, &z, 0, 0); got == nil || *got.Total() != 0 {
		t.Fatal(got)
	}
}
func TestCounterBoundaries(t *testing.T) {
	min, max, one, zero, neg := int64(math.MinInt64), int64(math.MaxInt64), int64(1), int64(0), int64(-1)
	for _, in := range [][]int64{{-1}, {max, 1}, {2, -1}} {
		if n, ok := sum(in...); ok || n != 0 {
			t.Fatal(n, ok)
		}
	}
	if n, ok := sum(1, max-1); !ok || n != max {
		t.Fatal(n, ok)
	}
	both := Add(&Tokens{Read: max - 1}, &Tokens{Input: 1})
	if both == nil || *both.Total() != max {
		t.Fatal(both)
	}
	if got := Split(&one, &neg, &zero, 0, 0); got != nil {
		t.Fatal(got)
	}
	if got := Split(&zero, &one, &min, max, 0); got != nil {
		t.Fatal(got)
	}
}
