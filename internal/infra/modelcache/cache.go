// Package modelcache stores the latest complete list per CLI profile.
// It contains no thread state and can be discarded independently.
package modelcache

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/models"
)

type Cache struct{ Dir string }

func name(k models.Scope) string {
	digest := sha256.Sum256([]byte(k.Provider + "\x00" + k.Profile))
	return fmt.Sprintf("%x.json", digest)
}

// Missing or malformed cache data is a miss. Refuse unsafe files even
// when refreshing so an unexpected link is never overwritten.
func checked(v models.Snapshot, err error) (models.Snapshot, error) {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, private.ErrInvalid) {
		return models.Snapshot{}, nil
	}
	if err != nil || !v.Valid() {
		return models.Snapshot{}, err
	}
	return v, nil
}

func (c Cache) Load(k models.Scope) (models.Snapshot, error) {
	var v models.Snapshot
	err := (private.Store{Dir: c.Dir}).Read(name(k), &v)
	return checked(v, err)
}

// WithCheck serializes discovery across servers and embedded clients without
// taking the snapshot lock. A normal picker can always read the last list.
func (c Cache) WithCheck(ctx context.Context, k models.Scope, run func(*models.Check) error) error {
	return (private.Store{Dir: c.Dir}).Locked(ctx, name(k)+".check", func(doc private.Document) error {
		var last models.Check
		if err := doc.Read(&last); err != nil {
			if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, private.ErrInvalid) {
				return err
			}
			last = models.Check{}
		}
		before := last
		if err := run(&last); err != nil {
			return err
		}
		if last == before {
			return nil
		}
		return doc.Write(last)
	})
}

// A slow refresh must not overwrite a newer one. Only hold the per-profile
// file lock for the comparison and atomic replacement.
func (c Cache) Store(ctx context.Context, k models.Scope, next models.Snapshot) (models.Snapshot, error) {
	if !next.Valid() {
		return models.Snapshot{}, private.ErrInvalid
	}
	err := (private.Store{Dir: c.Dir}).Locked(ctx, name(k), func(d private.Document) error {
		var previous models.Snapshot
		err := d.Read(&previous)
		current, err := checked(previous, err)
		if err != nil {
			return err
		}
		if current.At.After(next.At) {
			next = current
			return nil
		}
		return d.Write(next)
	})
	if err != nil {
		return models.Snapshot{}, err
	}
	return next, nil
}
