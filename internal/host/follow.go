package host

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Each running turn keeps one append-only buffer. Readers copy a string
// header, never hold the lock during output, and do not queue deltas.
type stream struct {
	mu      sync.Mutex
	markers []marker
	body    strings.Builder
	changed chan struct{}
	full    bool
	notices map[int]*activity.Event // the latest one of each run, by parent
	steps   []activity.Step
	actions []action // the latest calls, oldest first
}

const maxStream = 1 << 20

func (s *stream) append(text string) {
	if text == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.full || len(text) > maxStream-s.body.Len() {
		s.full = true
		return // the final committed answer remains authoritative
	}
	s.body.WriteString(text)
	s.wake()
}

func (s *stream) notify(e activity.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.notices == nil {
		s.notices = make(map[int]*activity.Event)
	}
	s.notices[e.Parent] = &e
	s.wake()
}

func (s *stream) latestNotices() map[int]*activity.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return maps.Clone(s.notices)
}

type marker struct {
	offset int
	item   activity.Item
}

func (s *stream) record(v activity.Item) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.markers) >= activity.MaxCalls*2 {
		return
	}
	s.markers = append(s.markers, marker{s.body.Len(), v.Clone()})
	s.wake()
}

func (s *stream) counts() (running, finished int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var states [activity.MaxCalls + 1]activity.State
	for _, v := range s.markers {
		if n := v.item.Number; n > 0 && n <= activity.MaxCalls {
			states[n] = v.item.State
		}
	}
	for _, v := range states {
		if v == activity.Running {
			running++
		} else if v != "" {
			finished++
		}
	}
	return
}

func (s *stream) wake() {
	if s.changed != nil {
		close(s.changed)
		s.changed = nil
	}
}

func (s *stream) snapshot() (string, []marker, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.changed == nil {
		s.changed = make(chan struct{})
	}
	// Both buffers are append-only. Readers never see further entries until
	// their next snapshot. The observer receives a separate copy of the code.
	return s.body.String(), s.markers, s.changed
}

func (s *stream) read(ctx context.Context, done <-chan struct{}, h Events) error {
	offset, index := 0, 0
	var shown map[int]*activity.Event
	flush := func() <-chan struct{} {
		body, markers, changed := s.snapshot()
		write := func(end int) {
			if end > offset && h.Text != nil {
				h.Text(body[offset:end])
			}
			offset = end
		}
		for _, v := range markers[index:] {
			write(v.offset)
			h.Report(activity.Event{Item: v.item.Clone()})
		}
		index = len(markers)
		write(len(body))
		notices := s.latestNotices()
		for _, parent := range slices.Sorted(maps.Keys(notices)) {
			if v := notices[parent]; v != shown[parent] {
				h.Report(*v)
			}
		}
		shown = notices
		return changed
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		wake := flush()
		select {
		case <-wake:
			continue
		case <-ctx.Done():
		case <-done:
			flush()
		}
		return ctx.Err()
	}
}

func (l *Local) handle(e domain.Effect) runHandle {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running[e]
}

// Matching on both identities prevents an old attachment switching to a
// queued successor. Never wait in a read transaction or replay a submission.
func (l *Local) follow(ctx context.Context, e domain.Effect, emit Events) (Response, error) {
	if h := l.handle(e); h.stream != nil {
		if err := h.stream.read(ctx, h.done, emit); err != nil {
			return Response{}, err
		}
	}
	t, err := l.s.ObservedTurn(ctx, e)
	if err != nil {
		return Response{}, err
	}
	if t.Status == domain.Running {
		return Response{}, errors.New("cannot attach to the running response; check the originating terminal or run thread status")
	}
	if !t.Status.Finished() {
		return Response{}, domain.ErrStale
	}
	return Response{Outcome: &usecase.Outcome{Turn: t}}, nil
}
