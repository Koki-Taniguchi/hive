package queue

import (
	_ "embed"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

//go:embed testdata/queue.txt
var queueCases string

func TestClaimsAgainstLean(t *testing.T) {
	rows := strings.Split(strings.TrimSpace(queueCases), "\n")
	if len(rows) != 24 {
		t.Fatal("missing cases")
	}
	for _, row := range rows {
		var online, same, once, active bool
		var count, left int
		if _, err := fmt.Sscan(row, &online, &same, &once, &count, &left, &active); err != nil {
			t.Fatal(row, err)
		}
		server := ""
		if online {
			server = "new"
		}
		s := State{Keys: []string{"a", "b"}[:count], Owner: "old", Once: once}
		if same {
			s.Owner = server
		}
		if key := s.Next(server); key != "" {
			if key != "a" {
				t.Fatal(row, key)
			}
			var err error
			s, err = s.Remove(key)
			if err != nil {
				t.Fatal(row, err)
			}
		}
		if len(s.Keys) != left || (s.Next(server) != "") != active {
			t.Fatal(row, s)
		}
	}
}

func TestInvalidTransitionsAreNoOps(t *testing.T) {
	s := State{Keys: []string{"a", "b", "c"}, Owner: "S"}
	check := func(want State, wantErr error) func(State, error) {
		return func(got State, err error) {
			t.Helper()
			if err != wantErr || !reflect.DeepEqual(got, want) {
				t.Fatalf("state %+v, %v; want %+v, %v", got, err, want, wantErr)
			}
		}
	}
	check(s, ErrKey)(s.Add("", "S"))
	check(s, ErrKey)(s.Add("b", "S"))
	check(s, ErrOwner)(s.Now("a", ""))
	check(s, ErrMissing)(s.Now("d", "S"))
	check(s, ErrMissing)(s.Remove("d"))
	check(s, ErrOwner)(s.Resume(""))
	check(State{}, ErrEmpty)(State{}.Resume("S"))
	check(State{Keys: []string{"b", "a", "c"}, Owner: "S"}, nil)(s.Now("b", "S"))
	check(State{Keys: []string{"a", "c"}, Owner: "S"}, nil)(s.Remove("b"))
	check(State{Keys: []string{"a", "b", "c"}}, nil)(s.Pause(), nil)
	for _, n := range []int{100, 101} {
		full := State{Keys: make([]string, n)}
		check(full, ErrFull)(full.Add("x", "S"))
	}
	almost := State{Keys: make([]string, 99)}
	if got, err := almost.Add("z", "S"); err != nil || len(got.Keys) != 100 {
		t.Fatal(got, err)
	}
}

func TestOneShotCannotAccidentallyResume(t *testing.T) {
	s := State{Keys: []string{"one", "two", "three"}, Owner: "old"}
	s, _ = s.Add("four", "S")
	if s.Next("S") != "" {
		t.Fatal("appending restarted an old queue")
	}
	s, _ = s.Now("three", "S")
	s, _ = s.Now("two", "S")
	s, _ = s.Remove("one")
	if !s.Once || s.Next("S") != "two" || !slices.Equal(s.Keys, []string{"two", "three", "four"}) {
		t.Fatal(s)
	}
	resumed, err := s.Resume("X")
	if err != nil || resumed.Owner != "X" || resumed.Once || resumed.Next("X") != "two" {
		t.Fatal(resumed, err)
	}
	if paused := s.Pause(); paused.Once || paused.Owner != "" || !slices.Equal(s.Keys, paused.Keys) {
		t.Fatal(paused)
	}
	s, _ = s.Remove("two")
	if s.Once || s.Owner != "" || s.Next("S") != "" {
		t.Fatal(s)
	}
	s, _ = s.Remove("four")
	s, _ = s.Remove("three")
	if !reflect.DeepEqual(s, State{}) {
		t.Fatal(s)
	}
}

// Arbitrary promotions/cancellations preserve every other key in order.
// Keep the old snapshot live to detect aliasing even when slices have capacity.
func TestOrderProperty(t *testing.T) {
	property := func(ops []uint8) bool {
		var s State
		var model []string
		for i, op := range ops {
			old := s
			before := slices.Clone(old.Keys)
			key := strconv.Itoa(i)
			var err error
			if len(model) == 0 || op%3 == 0 {
				s, err = s.Add(key, "S")
				model = append(model, key)
			} else {
				j := int(op) % len(model)
				key = model[j]
				model = append(model[:j], model[j+1:]...)
				if op%3 == 1 {
					s, err = s.Now(key, "S")
					model = append([]string{key}, model...)
				} else {
					s, err = s.Remove(key)
				}
			}
			if err != nil || !slices.Equal(before, old.Keys) || !slices.Equal(s.Keys, model) {
				return false
			}
			if len(model) > 0 && (s.Next("S") != model[0] || s.Once) {
				return false
			}
		}
		return true
	}
	testprop.Config{Cases: 400, Seed: 4}.Check(t, property)
}
