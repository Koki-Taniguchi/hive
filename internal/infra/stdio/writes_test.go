package stdio

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"
)

type stuckWriter struct{ bytes.Buffer }

func (*stuckWriter) SetWriteDeadline(time.Time) error { return io.ErrClosedPipe }

func TestWritesAreCompleteFrames(t *testing.T) {
	var out bytes.Buffer
	w := NewLines(strings.NewReader(""), &out)
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if err := w.Send([]int{i, i}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	frames := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte{'\n'})
	seen := map[int]bool{}
	for _, f := range frames {
		var pair []int
		if err := json.Unmarshal(f, &pair); err != nil || len(pair) != 2 || pair[0] != pair[1] || seen[pair[0]] {
			t.Fatal(string(f), err)
		}
		seen[pair[0]] = true
	}
	if len(seen) != 40 {
		t.Fatal(len(seen))
	}
	var broken stuckWriter
	if err := NewLines(nil, &broken).Send("no"); !errors.Is(err, io.ErrClosedPipe) || broken.Len() != 0 {
		t.Fatal(err)
	}
}
