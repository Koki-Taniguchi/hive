package mention

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

func TestExplicitLocationsAndReviewNotes(t *testing.T) {
	for _, tc := range []struct {
		arg  string
		want Location
		note string
	}{
		{"file", Location{Path: "file"}, ""},
		{" ./a b/あ.go#L7 -- 確認 -- 後で ", Location{"a b/あ.go", 7, 7}, "確認 -- 後で"},
		{"#not-an-anchor", Location{Path: "#not-an-anchor"}, ""},
		{"src/main.go#L3-L20", Location{"src/main.go", 3, 20}, ""},
		{"a#L2147483647", Location{"a", 2147483647, 2147483647}, ""},
		{strings.Repeat("x", 4096), Location{Path: strings.Repeat("x", 4096)}, ""},
		{"a -- " + strings.Repeat("x", 4096), Location{Path: "a"}, strings.Repeat("x", 4096)},
	} {
		got, note, err := Parse(tc.arg)
		if got != tc.want || note != tc.note || err != nil {
			t.Fatal(tc, got, note, err)
		}
	}
	for want, args := range map[error][]string{
		ErrPath:  {"", "./", "../x", "/x", "a/../../x", "b/../x", "foo//x", "x\nz", "x\x00y", "\xff", "abc\u202e.go", "a/.git/config", ".GIT", "./.Git/x", strings.Repeat("p", 4097)},
		ErrLines: {"a#L", "a#L2-L", "a#L3-5", "a#L01", "a#L0", "a#L-1", "a#L+2", "a#L3-L2", "a#L2147483648", "a#L2#L4"},
		ErrNote:  {"a --  ", "a -- note\nother", "a -- \u202e", "a -- " + strings.Repeat("x", 4097)},
	} {
		for _, input := range args {
			if got, comment, err := Parse(input); !errors.Is(err, want) || got != (Location{}) || comment != "" {
				t.Errorf("input %.30q: %v %q %v", input, got, comment, err)
			}
		}
	}
	for _, v := range []Location{{"a", -1, 0}, {"a", 0, 1}, {"a", 2, 1}, {"a", 1, 1 << 31}} {
		if v.Validate() != ErrLines {
			t.Fatal(v)
		}
	}
}

func TestLineNumbersFitBothIPCAndHostInts(t *testing.T) {
	for _, v := range []string{"", "0", "01", "2147483648", "-1", "1 ", "x"} {
		if n, e := lineNumber(v); n != 0 || e != ErrLines {
			t.Fatal(v, n, e)
		}
	}
	for _, n := range []int{1, 2, 2147483647} {
		if v, e := lineNumber(fmt.Sprint(n)); e != nil || v != n {
			t.Fatal(v, e)
		}
	}
}

func TestLocationRoundTripProperty(t *testing.T) {
	for l, want := range map[Location]string{{"a", 0, 0}: "a", {"a", 1, 1}: "a#L1", {"a", 1, 2}: "a#L1-L2"} {
		if l.String() != want {
			t.Fatal(l, want)
		}
	}
	testprop.Config{Cases: 100}.Check(t, func(first, more uint16) bool {
		v := Location{Path: fmt.Sprintf("source %d.txt", first), First: int(first) + 1, Last: int(first) + 1 + int(more)}
		p, note, err := Parse(v.String() + " -- note")
		return err == nil && p == v && note == "note"
	})
}
