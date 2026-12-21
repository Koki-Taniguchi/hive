package modelcache

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

func TestRevisionDetectsReplacementsAndPiLauncher(t *testing.T) {
	root := t.TempDir()
	bin := filepath.Join(root, "bin")
	if err := os.Mkdir(bin, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	if v, err := Revision("missing"); v != "" || err != nil {
		t.Fatal(v, err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0700); err != nil {
			t.Fatal(err)
		}
	}
	build := func(name string) string {
		t.Helper()
		v, err := Revision(name)
		if err != nil || len(v) != 64 || strings.Contains(v, root) {
			t.Fatal(v, err)
		}
		return v
	}
	exe := filepath.Join(bin, "agy")
	write(exe, "#!/bin/sh\nexit 2\n")
	a := build("agy")
	if build("agy") != a {
		t.Fatal("revision unstable")
	}
	write(exe, "#!/bin/sh\nexit 100\n")
	if build("agy") == a {
		t.Fatal("missed in-place change")
	}
	alias := filepath.Join(bin, "codex")
	if err := os.Symlink(exe, alias); err != nil {
		t.Fatal(err)
	}
	a = build("codex")
	target := filepath.Join(root, "next")
	write(target, "#!/bin/sh\nexit 100\n")
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	if build("codex") == a {
		t.Fatal("missed retargeted symlink")
	}
	write(filepath.Join(bin, "pi"), "#!/bin/sh\nexit 0\n")
	a = build("pi")
	install := filepath.Join(root, "install")
	if err := os.Mkdir(install, 0700); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(install, "current-version")
	write(marker, "v1")
	if build("pi") == a {
		t.Fatal("missing managed Pi switch")
	}
	a = build("pi")
	write(marker, "v22")
	if build("pi") == a {
		t.Fatal("managed Pi launcher did not change")
	}
}

func TestCheckIsIndependentOfSnapshotAndOtherProfiles(t *testing.T) {
	c := newCache(t)
	ctx := t.Context()
	first := snapshot(1)
	if _, err := c.Store(ctx, scope, first); err != nil {
		t.Fatal(err)
	}
	record := models.Check{Finished: time.Now().UTC(), Revision: "x", Result: "updated"}
	if err := c.WithCheck(ctx, scope, func(last *models.Check) error {
		if *last != (models.Check{}) {
			t.Fatal(last)
		}
		*last = record
		if v, err := c.Load(scope); err != nil || !v.At.Equal(first.At) {
			t.Fatal(v, err)
		}
		other := scope
		other.Profile = "new"
		return c.WithCheck(ctx, other, func(last *models.Check) error {
			if *last != (models.Check{}) {
				t.Fatal(last)
			}
			return nil
		})
	}); err != nil {
		t.Fatal(err)
	}
	if err := c.WithCheck(ctx, scope, func(last *models.Check) error {
		if *last != record {
			t.Fatal(last)
		}
		last.Result = "failed"
		return context.Canceled
	}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := c.WithCheck(ctx, scope, func(last *models.Check) error {
		if *last != record {
			t.Fatal("committed a failed attempt", last)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.Dir, name(scope)+".check")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := c.WithCheck(ctx, scope, func(last *models.Check) error {
		if *last != (models.Check{}) {
			t.Fatal("malformed check suppressed discovery")
		}
		*last = record
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := c.WithCheck(ctx, scope, func(*models.Check) error { t.Fatal("unsafe metadata was used"); return nil }); !errors.Is(err, private.ErrUnsafe) {
		t.Fatal(err)
	}
}
