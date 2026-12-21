package terminal

import (
	"bytes"
	"context"
	"io"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

func TestModelRefreshUpdatesOpenPicker(t *testing.T) {
	for _, initial := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			r, w := io.Pipe()
			defer r.Close()
			defer w.Close()
			var out bytes.Buffer
			d := dialogue{dir: "/repo", provider: "codex"}
			release := make(chan struct{})
			var refreshed atomic.Bool
			var attempts atomic.Int32
			api := fakeAPI(func(ctx context.Context, q host.Request, _ host.Events) (host.Response, error) {
				if q.Project != "/repo" || (q.Op != host.Models && q.Op != host.CheckModels) {
					t.Error(q)
				}
				updated := false
				if q.Op == host.CheckModels && q.Refresh && q.Provider == "agy" {
					attempts.Add(1)
					select {
					case <-release:
					case <-ctx.Done():
						return host.Response{}, ctx.Err()
					}
					refreshed.Store(true)
					updated = true
				}
				var snapshot models.Snapshot
				if q.Provider == "agy" {
					snapshot.At = time.Now()
					if initial {
						snapshot.Options = []models.Option{{ID: "nova-a-low", Label: "Nova A"}, {ID: "nova-b-low", Label: "Nova B"}}
					}
					if refreshed.Load() {
						snapshot.Options = append([]models.Option{{ID: "nova-new-medium", Label: "Nova New"}}, snapshot.Options...)
					}
				}
				v := models.Build(q.Provider, snapshot, nil)
				if updated {
					v.Refresh = "updated"
				}
				return host.Response{Models: &v}, nil
			})
			c := Client{API: api, Out: &out, Err: &out, Raw: func() (func(), error) { return func() {}, nil }}
			c.modelWatch = host.WatchModels(t.Context(), api, d.dir)
			defer c.modelWatch.Close()
			synctest.Wait()
			c.catalog = c.catalogsForLine(t.Context(), d)
			chosen := make(chan bool, 1)
			go func() {
				ok, err := c.chooseModel(t.Context(), &d, "", lineinput.New(r, &out))
				chosen <- ok && err == nil
			}()
			synctest.Wait()
			if !strings.Contains(out.String(), "Select model") || attempts.Load() != 1 {
				t.Fatal(attempts.Load(), out.String())
			}
			io.WriteString(w, "nova")
			synctest.Wait()
			if initial {
				io.WriteString(w, "\x1b[B")
				synctest.Wait()
			} else if !strings.Contains(out.String(), "No matching items") {
				t.Fatal(out.String())
			}
			out.Reset()
			close(release)
			synctest.Wait()
			if !strings.Contains(out.String(), "Filter › nova") || !strings.Contains(out.String(), "agy/nova-new") {
				t.Fatal(out.String())
			}
			io.WriteString(w, "\r")
			if !<-chosen || d.provider != "agy" {
				t.Fatal(d)
			}
			want := "nova-new"
			if initial {
				want = "nova-b"
			}
			if d.model != want || attempts.Load() != 1 {
				t.Fatal("selection changed during refresh", d, attempts.Load())
			}
			orch := newOrchestratorState(domain.DefaultTeam(), true)
			c.handleTeam(t.Context(), &orch, &d, "list")
			synctest.Wait()
			if attempts.Load() != 2 {
				t.Fatal("team did not trigger new lookup", attempts.Load())
			}
		})
	}
}
