package terminal

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

func TestRecalledQueuePreservesBordersAndNonCommands(t *testing.T) {
	for name, tt := range map[string]struct {
		queued []string
		keys   string
		want   []string
	}{
		"unchanged multiline command keeps borders": {
			queued: []string{"/steer a\nb\n/clear\nc", "next"},
			keys:   "\x1b[A\r",
			want:   []string{"/steer a\nb\n/clear\nc", "next"},
		},
		"edited trailing message keeps multiline command intact": {
			queued: []string{"/steer a\nb\n/clear\nc", "next"},
			keys:   "\x1b[A!\r",
			want:   []string{"/steer a\nb\n/clear\nc", "next!"},
		},
		"edited non-command with slash line does not turn into command": {
			queued: []string{"/compact", "explain\n/clear\nmore"},
			keys:   "\x1b[A!\r",
			want:   []string{"/compact", "explain\n/clear\nmore!"},
		},
		"duplicate command text inside earlier message is not split": {
			queued: []string{"see\n/status", "/status"},
			keys:   "\x1b[A\x1b[A\x1b[A!\r",
			want:   []string{"see!\n/status", "/status"},
		},
		"unchanged plain messages keep borders": {
			queued: []string{"first", "second"},
			keys:   "\x1b[A\r",
			want:   []string{"first", "second"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := strings.NewReader(tt.keys)
			reader := lineinput.New(in, io.Discard)
			c := Client{
				ANSI:     true,
				Out:      io.Discard,
				Err:      io.Discard,
				Raw:      func() (func(), error) { return func() {}, nil },
				HasInput: func() bool { return in.Len() > 0 },
			}
			q := &busyQueue{wake: make(chan struct{}, 1), asides: newAsides()}
			ed := &lineinput.Editor{Reader: reader, Raw: c.Raw, Out: io.Discard, ANSI: true, Chrome: true}
			q.panel = c.withComposer(ed).composer()
			for _, text := range tt.queued {
				q.panel.queued = q.push(text)
			}
			for range 3 {
				q.panel.poll(c.HasInput, false, q)
			}
			if got := q.drain(); !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRecalledQueuePreservesEditedCommand(t *testing.T) {
	for name, tt := range map[string]struct {
		queued []string
		keys   string
		want   []string
	}{
		"edited trailing command keeps separate items": {
			queued: []string{"analyze", "/plan design"},
			keys:   "\x1b[A!\r",
			want:   []string{"analyze", "/plan design!"},
		},
		"edited leading command keeps following message separate": {
			queued: []string{"/plan design", "analyze"},
			keys:   "\x1b[A\x1b[A\x05!\r",
			want:   []string{"/plan design!", "analyze"},
		},
		"edited duplicate command does not split earlier message": {
			queued: []string{"see\n/status", "/status"},
			keys:   "\x1b[A --all\r",
			want:   []string{"see\n/status", "/status --all"},
		},
		"another command keeps the border": {
			queued: []string{"analyze", "/plan design"},
			keys:   "\x1b[A\x01\x1b[C\x1b[3~\x1b[3~\x1b[3~\x1b[3~steer\r",
			want:   []string{"analyze", "/steer design"},
		},
		"another command does not split an earlier message": {
			queued: []string{"see\n/clear", "/clear", "/status"},
			keys:   "\x1b[A\x1b[A\x01\x1b[C\x1b[3~\x1b[3~\x1b[3~\x1b[3~\x1b[3~plan\r",
			want:   []string{"see\n/clear", "/plan", "/status"},
		},
		"commands that change places do not split an earlier message": {
			queued: []string{"see\n/clear", "/clear", "/status"},
			keys:   "\x1b[A\x01\x1b[C\x1b[3~\x1b[3~\x1b[3~\x1b[3~\x1b[3~\x1b[3~clear\x1b[A\x01\x1b[C\x1b[3~\x1b[3~\x1b[3~\x1b[3~\x1b[3~status\r",
			want:   []string{"see\n/clear", "/status", "/clear"},
		},
		"a command that another item has, too, does not split an earlier message": {
			queued: []string{"see\n/clear", "/clear", "/status"},
			keys:   "\x1b[A\x1b[A\x01\x1b[C\x1b[3~\x1b[3~\x1b[3~\x1b[3~\x1b[3~status\r",
			want:   []string{"see\n/clear", "/status", "/status"},
		},
		"edited multiline command stays intact and separate": {
			queued: []string{"/steer a\nb\n/clear\nc", "next"},
			keys:   "\x1b[A\x1b[A\x1b[A\x1b[A\x1b[A\x05!\r",
			want:   []string{"/steer a!\nb\n/clear\nc", "next"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			in := strings.NewReader(tt.keys)
			reader := lineinput.New(in, io.Discard)
			c := Client{
				ANSI:     true,
				Out:      io.Discard,
				Err:      io.Discard,
				Raw:      func() (func(), error) { return func() {}, nil },
				HasInput: func() bool { return in.Len() > 0 },
			}
			q := &busyQueue{wake: make(chan struct{}, 1), asides: newAsides()}
			ed := &lineinput.Editor{Reader: reader, Raw: c.Raw, Out: io.Discard, ANSI: true, Chrome: true}
			q.panel = c.withComposer(ed).composer()
			for _, text := range tt.queued {
				q.panel.queued = q.push(text)
			}
			for range 3 {
				q.panel.poll(c.HasInput, false, q)
			}
			if got := q.drain(); !slices.Equal(got, tt.want) {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}
