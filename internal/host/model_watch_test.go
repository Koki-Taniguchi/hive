package host

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/models"
)

type watchAPI func(context.Context, Request) (Response, error)

func (f watchAPI) Call(ctx context.Context, q Request, _ Events) (Response, error) { return f(ctx, q) }

func TestModelWatchCoalescesRequestsAndStops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var probes, requests, cancelled atomic.Int32
		ready := make(chan struct{})
		api := watchAPI(func(ctx context.Context, q Request) (Response, error) {
			if q.Op != CheckModels || q.Project != "/work" {
				t.Error(q)
			}
			v := models.Catalog{Provider: q.Provider}
			if q.Refresh {
				requests.Add(1)
				v.Refresh = "updated"
			} else {
				probes.Add(1)
			}
			switch q.Provider {
			case "claude":
				<-ctx.Done()
				cancelled.Add(1)
				return Response{}, ctx.Err()
			case "agy":
				<-ready
				v.Refresh = "updated"
			}
			return Response{Models: &v}, nil
		})
		w := WatchModels(t.Context(), api, "/work")
		synctest.Wait()
		if probes.Load() != 4 || w.Generation("agy") != 0 {
			t.Fatal(probes.Load(), w.Generation("agy"))
		}
		for range 100 {
			w.Request("agy")
		}
		w.Request("codex")
		synctest.Wait()
		if requests.Load() != 1 || w.Generation("codex") != 1 || len(w.Changed()) != 1 {
			t.Fatal(requests.Load(), w.Generation("codex"))
		}
		close(ready)
		synctest.Wait()
		if requests.Load() != 1 || w.Generation("agy") != 1 || len(w.Changed()) != 1 {
			t.Fatal("duplicate request", requests.Load(), w.Generation("agy"))
		}
		<-w.Changed()
		time.Sleep(time.Minute - time.Nanosecond)
		if probes.Load() != 4 || cancelled.Load() != 1 {
			t.Fatal(probes.Load(), cancelled.Load())
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if probes.Load() != 8 {
			t.Fatal(probes.Load())
		}
		w.Request("")
		synctest.Wait()
		if requests.Load() != 4 {
			t.Fatal(requests.Load())
		}
		w.Close()
		if cancelled.Load() != 2 {
			t.Fatal("worker leaked")
		}
		time.Sleep(time.Hour)
		if probes.Load() != 8 {
			t.Fatal(probes.Load())
		}
	})
}

func TestModelWatchNoticesOtherClientsWithoutAnotherProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first := time.Now()
		replaced := first.Add(90 * time.Second)
		api := watchAPI(func(_ context.Context, q Request) (Response, error) {
			if q.Refresh {
				t.Error("unexpected forced refresh")
			}
			v := &models.Catalog{Provider: q.Provider}
			if q.Provider == "agy" {
				v.At = first
				if time.Now().After(replaced) {
					v.At = replaced
				}
			}
			return Response{Models: v}, nil
		})
		w := WatchModels(t.Context(), api, "/project")
		defer w.Close()
		synctest.Wait()
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(w.Changed()) != 0 {
			t.Fatal("unchanged snapshot triggered reload")
		}
		time.Sleep(time.Minute)
		synctest.Wait()
		if len(w.Changed()) != 1 || w.Generation("agy") != 1 || w.Generation("codex") != 0 || w.Generation("other") != 0 {
			t.Fatal("failed to invalidate only the changed provider")
		}
	})
}

func TestModelWatchKeepsARequestMadeDuringAFreshnessCheck(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ready := make(chan struct{})
		var requests atomic.Int32
		api := watchAPI(func(_ context.Context, q Request) (Response, error) {
			if q.Refresh {
				requests.Add(1)
			} else {
				<-ready
			}
			return Response{Models: &models.Catalog{Provider: q.Provider}}, nil
		})
		w := WatchModels(t.Context(), api, "/work")
		defer w.Close()
		synctest.Wait()
		w.Request("agy")
		close(ready)
		synctest.Wait()
		if requests.Load() != 1 {
			t.Fatal(requests.Load())
		}
	})
}

func TestModelWatchIgnoresFailedAndForeignResults(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		api := watchAPI(func(_ context.Context, q Request) (Response, error) {
			v := &models.Catalog{Provider: q.Provider, Refresh: "updated"}
			switch q.Provider {
			case "codex":
				return Response{Models: v}, context.DeadlineExceeded
			case "claude":
				return Response{}, nil
			case "agy":
				v.Provider = "pi"
			}
			return Response{Models: v}, nil
		})
		w := WatchModels(t.Context(), api, "/work")
		defer w.Close()
		synctest.Wait()
		for p, want := range map[string]uint64{"codex": 0, "claude": 0, "agy": 0, "pi": 1} {
			if got := w.Generation(p); got != want {
				t.Errorf("%s: %d, want %d", p, got, want)
			}
		}
	})
}
