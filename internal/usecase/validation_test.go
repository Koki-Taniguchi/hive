package usecase

import (
	"strings"
	"testing"
)

func TestSubmitBoundaries(t *testing.T) {
	for c := 0; c <= 255; c++ {
		want := strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_-", rune(c))
		if validKey("k"+string(rune(c))) != want {
			t.Errorf("key character %d", c)
		}
	}
	key := strings.Repeat("z", 128)
	model := strings.Repeat("é", 128)
	text := strings.Repeat("界", 120_000)
	for _, v := range []Submit{
		{Key: key, Project: "/案件", Model: model, Text: text},
		{Key: "0", Thread: key, Text: "x", HistoryBudget: 1024},
		{Key: "_", Project: "/", Text: "x", HistoryBudget: 64_000},
	} {
		if err := v.validate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []Submit{
		{Key: "../k"}, {Key: key + "x"}, {Thread: "../k"}, {Thread: key + "x"},
		{Project: "relative"}, {Project: "/invalid\xff"}, {Project: "/bad\x00dir"},
		{HistoryBudget: -1}, {HistoryBudget: 1023}, {HistoryBudget: 64001},
		{Text: "\t \n　"}, {Text: "\xff"}, {Text: text + "!"},
		{Model: "--bad"}, {Model: "bad\r"}, {Model: "bad\n"}, {Model: "bad\x00"}, {Model: "\xff"}, {Model: model + "x"},
	} {
		if invalid.Key == "" {
			invalid.Key = "k"
		}
		if invalid.Text == "" {
			invalid.Text = "ok"
		}
		if invalid.Thread == "" && invalid.Project == "" {
			invalid.Project = "/p"
		}
		if err := invalid.validate(); err == nil {
			t.Error("invalid submit accepted", invalid.Key, invalid.Thread, invalid.Model, len(invalid.Text), invalid.HistoryBudget)
		}
	}
	for _, v := range []Submit{
		{Key: "k", Text: "ok"},
		{Thread: "id", Text: "ok"},
		{Key: "k", Thread: "id", Project: "/p", Text: "ok"},
		{Key: "k", Project: "/p"},
	} {
		if v.validate() == nil {
			t.Fatal(v)
		}
	}
}

// Changing any field of a submission must invalidate an existing receipt,
// even if the visible prompt stays the same.
func TestReceiptCoversSubmission(t *testing.T) {
	base := Submit{Key: "key", Project: "/p", Text: "a"}
	first := base.receipt()
	if first.Key != base.Key || first.Thread != base.Key || len(first.Fingerprint) != 64 || first != base.receipt() {
		t.Fatal(first)
	}
	seen := map[string]bool{first.Fingerprint: true}
	for _, change := range []func(*Submit){
		func(c *Submit) { c.Key = "id" },
		func(c *Submit) { c.Project = "/q" },
		func(c *Submit) { c.Project = ""; c.Thread = "t" },
		func(c *Submit) { c.Project = ""; c.Thread = "u" },
		func(c *Submit) { c.Text = "b" },
		func(c *Submit) { c.Model = "m" },
		func(c *Submit) { c.Provider = "claude" },
		func(c *Submit) { c.HistoryBudget = 2048 },
		func(c *Submit) { c.ForceHandoff = true },
		func(c *Submit) { c.IncludeMemory = true },
	} {
		v := base
		change(&v)
		rec := v.receipt()
		if seen[rec.Fingerprint] || v.Thread != "" && rec.Thread != v.Thread || rec.Key != v.Key {
			t.Fatal(v, rec)
		}
		seen[rec.Fingerprint] = true
	}
}
