package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/native"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/transcript"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// Keep filesystem selection at the local terminal. An RPC peer cannot
// request that the server open an arbitrary path in a CLI's profile.
func importCLI(ctx context.Context, args []string, out, stderr io.Writer) error {
	if len(args) == 1 && args[0] == "help" || slices.ContainsFunc(args, helpFlag) {
		fmt.Fprint(out, terminal.ImportHelp)
		return nil
	}
	q, err := terminal.ParseImport(localProjects{}, args)
	if err != nil {
		return err
	}
	if !transcript.Supported(q.Provider) {
		return transcript.ErrProvider
	}
	var store native.Store
	var entries []native.Entry
	var file transcript.Session
	if q.File != "" {
		file, err = native.ReadFile(ctx, q.Provider, q.Project, q.File)
		if err != nil {
			return err
		}
	} else {
		store, err = native.For(q.Provider, os.Getenv)
		if err != nil {
			return err
		}
		preview, err := store.List(ctx, q.Project, time.Now())
		if err != nil {
			return err
		}
		if q.List {
			return printPreview(q, preview, out)
		}
		entries, err = selectEntries(q, preview.Entries)
		if err != nil {
			return err
		}
		if preview.Skipped != 0 {
			fmt.Fprintf(stderr, "Skipped %d candidate files (format, duplicate, size, etc.)\n", preview.Skipped)
		}
	}
	dir, err := home()
	if err != nil {
		return err
	}
	db, err := journal.Open(dir)
	if err != nil {
		return err
	}
	defer db.Close()
	svc := localService(db, dir, "")
	results := make([]usecase.ImportResult, 0, len(entries))
	record := func(doc transcript.Session) error {
		r, err := svc.Import(ctx, q.Project, doc, q.Fork)
		if err != nil {
			return err
		}
		results = append(results, r)
		if !q.JSON {
			fmt.Fprintf(out, "[%s] added %d  omitted %d  resume with: hive --resume %s\n", r.Thread, r.Added, r.Omitted, r.Thread)
		}
		return nil
	}
	if q.File != "" {
		err = record(file)
	}
	for _, entry := range entries {
		var doc transcript.Session
		doc, err = store.Load(ctx, q.Project, entry)
		if err == nil {
			err = record(doc)
		}
		if err != nil {
			err = fmt.Errorf("%s: %w", entry.ID, err)
			break
		}
	}
	if q.JSON && (err == nil || len(results) > 0) {
		return errors.Join(err, json.NewEncoder(out).Encode(results))
	}
	return err
}

func selectEntries(q terminal.ImportOptions, entries []native.Entry) ([]native.Entry, error) {
	var out []native.Entry
	if q.Recent {
		for _, e := range entries {
			if e.Recent {
				out = append(out, e)
			}
		}
		if len(out) == 0 {
			return nil, errors.New("no recent candidates; use --list to view available sessions")
		}
		if len(out) > 100 {
			return nil, errors.New("at most 100 conversations can be imported at once; select by ID")
		}
		return out, nil
	}
	index := make(map[string]native.Entry)
	for _, e := range entries {
		index[e.ID] = e
	}
	for _, id := range q.IDs {
		e, ok := index[id]
		if !ok {
			return nil, errors.New("specified candidate not found; pass an ID from --list")
		}
		out = append(out, e)
	}
	return out, nil
}

func printPreview(q terminal.ImportOptions, v native.Preview, w io.Writer) error {
	if q.JSON {
		return json.NewEncoder(w).Encode(v)
	}
	fmt.Fprintf(w, "%s  %s  candidates %d  skipped %d\n", q.Provider, terminal.Safe(q.Project), len(v.Entries), v.Skipped)
	for _, e := range v.Entries {
		at := "unknown time"
		if !e.Updated.IsZero() {
			at = e.Updated.Local().Format("2006-01-02 15:04")
		}
		label := ""
		if e.Recent {
			label = "  recent"
		}
		fmt.Fprintf(w, "%s  %s  %d msgs%s  %s\n", e.ID, at, e.Messages, label, terminal.Safe(e.Title))
	}
	if len(v.Entries) > 0 {
		fmt.Fprintf(w, "To import, run: hive import --provider %s <id>\n", q.Provider)
	}
	return nil
}
