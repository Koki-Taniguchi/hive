package terminal

import (
	"errors"
	"flag"
	"io"
)

const ImportHelp = `hive import --provider codex|claude|pi [--project パス] [--list]
hive import --provider 名前 [--project パス] ID...
hive import --provider 名前 [--project パス] --file ファイル.jsonl
hive import --provider 名前 [--project パス] --recent

  ID の指定がなければ候補の一覧だけを表示。--file は指定した1件だけを取り込み
  --recent          「最近」の候補を取り込み（最大100会話）
  --fork-session    元の履歴を独立した会話として取り込み
  --json            結果を JSON で出力
  取り込んだ本文は hive の保存先に平文で残ります。元の履歴は変更しません。
`

type ImportOptions struct {
	Provider, Project, File  string
	IDs                      []string
	List, Recent, Fork, JSON bool
}

func ParseImport(projects Projects, args []string) (ImportOptions, error) {
	var v ImportOptions
	f := flag.NewFlagSet("import", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	f.StringVar(&v.Provider, "provider", "", "")
	f.StringVar(&v.Project, "project", ".", "")
	f.StringVar(&v.File, "file", "", "")
	f.BoolVar(&v.List, "list", false, "")
	f.BoolVar(&v.Recent, "recent", false, "")
	f.BoolVar(&v.Fork, "fork-session", false, "")
	f.BoolVar(&v.JSON, "json", false, "")
	bad := errors.New(ImportHelp)
	if f.Parse(args) != nil || v.Provider == "" || f.NArg() > 100 {
		return v, bad
	}
	v.IDs = f.Args()
	selectors := 0
	for _, yes := range []bool{v.List, v.Recent, v.File != "", len(v.IDs) > 0} {
		if yes {
			selectors++
		}
	}
	if selectors == 0 {
		v.List = true
	}
	if selectors > 1 || v.List && v.Fork {
		return v, bad
	}
	seen := map[string]bool{}
	for _, id := range v.IDs {
		if id == "" || seen[id] {
			return v, bad
		}
		seen[id] = true
	}
	var err error
	v.Project, err = projects.Resolve(v.Project)
	return v, err
}
