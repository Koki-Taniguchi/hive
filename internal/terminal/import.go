package terminal

import (
	"errors"
	"flag"
	"io"
)

const ImportHelp = `hive import --provider codex|claude|pi [--project <path>] [--list]
hive import --provider <name> [--project <path>] <id>...
hive import --provider <name> [--project <path>] --file <file.jsonl>
hive import --provider <name> [--project <path>] --recent

  Lists available sessions if no ID is given; --file imports a single file.
  --recent          Import recent sessions (up to 100)
  --fork-session    Import as a detached independent conversation
  --json            Output JSON
  Imported text is stored in plain text in HIVE_HOME; original CLI history is untouched.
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
