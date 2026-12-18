package modelcache

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

var scope = models.Scope{Provider: "codex", Profile: "private/profile"}

func snapshot(at int64) models.Snapshot {
	return models.Snapshot{At: time.Unix(at, 0).UTC(), Options: []models.Option{{ID: fmt.Sprint(at), Label: "Model"}}}
}
func newCache(t *testing.T) Cache { return Cache{filepath.Join(t.TempDir(), "models")} }

func TestCachedModelsArePrivateAndScoped(t *testing.T) {
	c := newCache(t)
	first := snapshot(2)
	if v, e := c.Store(t.Context(), scope, first); e != nil || !reflect.DeepEqual(v, first) {
		t.Fatal(v, e)
	}
	if v, e := c.Store(t.Context(), scope, snapshot(1)); e != nil || !reflect.DeepEqual(v, first) {
		t.Fatal(v, e)
	}
	info, e := os.Stat(filepath.Join(c.Dir, name(scope)))
	if e != nil || info.Mode().Perm() != 0600 || len(info.Name()) != 69 {
		t.Fatal(info, e)
	}
	if v, e := c.Load(scope); e != nil || !reflect.DeepEqual(v, first) {
		t.Fatal(v, e)
	}
	for _, other := range []models.Scope{{Provider: "pi", Profile: scope.Profile}, {Provider: "codex", Profile: "different"}} {
		if v, e := c.Load(other); e != nil || v.Valid() {
			t.Fatal(other, v, e)
		}
	}
}

func TestConcurrentRefreshKeepsMostRecentStart(t *testing.T) {
	c := newCache(t)
	var wg sync.WaitGroup
	for i := range int64(12) {
		wg.Go(func() {
			got, err := c.Store(t.Context(), scope, snapshot(i))
			if err != nil || got.At.Before(snapshot(i).At) {
				t.Error(i, got, err)
			}
		})
	}
	wg.Wait()
	if v, e := c.Load(scope); e != nil || !reflect.DeepEqual(v, snapshot(11)) {
		t.Fatal(v, e)
	}
}

func TestUnsafeCacheAndCancelledUpdate(t *testing.T) {
	c := newCache(t)
	if v, e := c.Store(t.Context(), scope, models.Snapshot{}); !errors.Is(e, private.ErrInvalid) || v.Valid() {
		t.Fatal(v, e)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if v, e := c.Store(ctx, scope, snapshot(1)); !errors.Is(e, context.Canceled) || v.Valid() {
		t.Fatal(v, e)
	}
	path := filepath.Join(c.Dir, name(scope))
	target := filepath.Join(c.Dir, "unrelated")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if v, e := c.Load(scope); !errors.Is(e, private.ErrUnsafe) || v.Valid() {
		t.Fatal(v, e)
	}
	if v, e := c.Store(t.Context(), scope, snapshot(3)); !errors.Is(e, private.ErrUnsafe) || v.Valid() {
		t.Fatal(v, e)
	}
	if _, err := os.Stat(target); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

func TestDamagedModelCacheCanBeRefreshed(t *testing.T) {
	for _, raw := range []string{"{", `{"at":"2026-08-01T00:00:00Z","options":[]}`} {
		c := newCache(t)
		if _, err := c.Load(scope); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(c.Dir, name(scope)), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if v, e := c.Load(scope); e != nil || !v.At.IsZero() {
			t.Fatal(v, e)
		}
		if v, e := c.Store(t.Context(), scope, snapshot(1)); e != nil || !reflect.DeepEqual(v, snapshot(1)) {
			t.Fatal(v, e)
		}
	}
}
