package mention

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"testing/iotest"

	"github.com/Koki-Taniguchi/hive/internal/testprop"
)

// io.Reader may be a slow pipe. The selector must stop requesting input
// when it sees EOF or an error, even if a partial line was returned.
type finiteSource struct {
	io.Reader
	done bool
}

func (r *finiteSource) Read(p []byte) (int, error) {
	if r.done {
		panic("read past terminal error")
	}
	n, e := r.Reader.Read(p)
	r.done = e != nil
	return n, e
}

func finite(r io.Reader) io.Reader { return &finiteSource{Reader: r} }

func TestSelectLocationBeforeInput(t *testing.T) {
	r := iotest.ErrReader(errors.New("do not read"))
	if s, e := SelectText(t.Context(), r, Location{Path: "../out"}); s != "" || e != ErrPath {
		t.Fatal(s, e)
	}
}

func TestSelectExactLines(t *testing.T) {
	large := strings.Repeat("z", 65537)
	aligned := strings.Repeat("v", 4096)
	for _, tc := range []struct {
		input       string
		first, last int
		want        string
		err         error
	}{
		{"", 0, 0, "", nil},
		{"", 1, 1, "", ErrLines},
		{"x", 1, 1, "x", nil},
		{"a\r\nb\n終", 0, 0, "a\r\nb\n終", nil},
		{"a\r\nb\n終", 1, 2, "a\r\nb\n", nil},
		{"a\r\nb\n終", 2, 3, "b\n終", nil},
		{"a\n\n", 2, 2, "\n", nil},
		{"a\n", 1, 2, "", ErrLines},
		{"a", 2, 2, "", ErrLines},
		{"a", 3, 2, "", ErrLines},
		{large, 0, 0, "", ErrSize},
		{large + "\nsmall\n" + large, 2, 2, "small\n", nil},
		{large + "\n", 2, 2, "", ErrLines},
		{aligned, 1, 1, aligned, nil},
		{aligned + "\nxx", 1, 1, aligned + "\n", nil},
		{aligned + aligned, 1, 1, aligned + aligned, nil},
		{large[:64000], 1, 1, large[:64000], nil},
		{large[:64001], 1, 1, "", ErrSize},
		{large[:63998] + "\nx", 1, 2, large[:63998] + "\nx", nil},
		{large[:63999] + "\nx", 1, 2, "", ErrSize},
	} {
		at := Location{"file", tc.first, tc.last}
		got, err := SelectText(t.Context(), finite(strings.NewReader(tc.input)), at)
		if err != tc.err || got != tc.want {
			t.Fatalf("%v input=%d got=%d %v", at, len(tc.input), len(got), err)
		}
	}
}

func TestSelectNoTruncatedResult(t *testing.T) {
	cause := errors.New("tail failed")
	r := func() io.Reader { return finite(io.MultiReader(strings.NewReader("a\nb"), iotest.ErrReader(cause))) }
	ctx := t.Context()
	for _, at := range []Location{{Path: "x"}, {"x", 2, 2}} {
		if s, e := SelectText(ctx, r(), at); s != "" || e != cause {
			t.Fatal(s, e)
		}
	}
	if s, e := SelectText(ctx, r(), Location{"x", 1, 1}); s != "a\n" || e != nil {
		t.Fatal(s, e)
	}
	cancelled, stop := context.WithCancel(ctx)
	stop()
	if s, e := SelectText(cancelled, r(), Location{Path: "x"}); s != "" || e != context.Canceled {
		t.Fatal(s, e)
	}
}

func TestRangeMatchesLineSliceProperty(t *testing.T) {
	testprop.Config{Cases: 100}.Check(t, func(count, a, b uint8, finalLF bool) bool {
		lines := make([]string, int(count)+1)
		for i := range lines {
			lines[i] = fmt.Sprintf("行 %d\r\n", i+1)
		}
		if !finalLF {
			lines[len(lines)-1] = strings.TrimSuffix(lines[len(lines)-1], "\r\n")
		}
		start, end := int(min(a, b))%len(lines), int(max(a, b))%len(lines)
		start, end = min(start, end), max(start, end)+1
		r := finite(iotest.OneByteReader(strings.NewReader(strings.Join(lines, ""))))
		got, e := SelectText(t.Context(), r, Location{"x", start + 1, end})
		return e == nil && got == strings.Join(lines[start:end], "")
	})
}
