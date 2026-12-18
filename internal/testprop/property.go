// Package testprop supplies reproducible inputs to property tests.
// Each property owns its random stream, independent of test order.
package testprop

import (
	"flag"
	"math/rand"
	"strconv"
	"testing"
	"testing/quick"
)

var override = flag.String("hive.seed", "", "override property test seeds with a signed decimal integer")

type Config struct {
	Cases int
	Seed  int64
}

func (c Config) options(raw string) (*quick.Config, int64, error) {
	seed := c.Seed
	if raw != "" {
		var err error
		seed, err = strconv.ParseInt(raw, 10, 64)
		if err != nil {
			return nil, 0, err
		}
	}
	return &quick.Config{MaxCount: c.Cases, Rand: rand.New(rand.NewSource(seed))}, seed, nil
}

type reporter interface {
	Helper()
	Logf(string, ...any)
	Fatal(...any)
}

// Check logs the actual seed before the property runs so that fatal
// assertions inside a model or a test fixture are also reproducible.
func (c Config) Check(t *testing.T, property any) {
	t.Helper()
	c.check(t, *override, property)
}

func (c Config) check(t reporter, raw string, property any) {
	t.Helper()
	options, seed, err := c.options(raw)
	if err != nil {
		t.Fatal("invalid SEED", err)
		return
	}
	t.Logf("SEED=%d", seed)
	if err := quick.Check(property, options); err != nil {
		t.Fatal(err)
	}
}
