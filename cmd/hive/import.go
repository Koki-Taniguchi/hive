package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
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
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h") {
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
			fmt.Fprintf(stderr, "候補から除外したファイル %d 件（形式、重複、容量など）\n", preview.Skipped)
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
			fmt.Fprintf(out, "[%s] 追加 %d 件  省略 %d 件  再開は hive --resume %s\n", r.Thread, r.Added, r.Omitted, r.Thread)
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
			return nil, errors.New("最近の候補がありません。--list で一覧を確認してください")
		}
		if len(out) > 100 {
			return nil, errors.New("一度に取り込める会話は100件です。ID で選んでください")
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
			return nil, errors.New("指定した候補がありません。--list の ID を指定してください")
		}
		out = append(out, e)
	}
	return out, nil
}

func printPreview(q terminal.ImportOptions, v native.Preview, w io.Writer) error {
	if q.JSON {
		return json.NewEncoder(w).Encode(v)
	}
	fmt.Fprintf(w, "%s  %s  候補 %d 件  除外 %d 件\n", q.Provider, terminal.Safe(q.Project), len(v.Entries), v.Skipped)
	for _, e := range v.Entries {
		at := "時刻不明"
		if !e.Updated.IsZero() {
			at = e.Updated.Local().Format("2006-01-02 15:04")
		}
		label := ""
		if e.Recent {
			label = "  最近"
		}
		fmt.Fprintf(w, "%s  %s  %d 件%s  %s\n", e.ID, at, e.Messages, label, terminal.Safe(e.Title))
	}
	if len(v.Entries) > 0 {
		fmt.Fprintf(w, "取り込むには hive import --provider %s ID を実行してください。\n", q.Provider)
	}
	return nil
}
