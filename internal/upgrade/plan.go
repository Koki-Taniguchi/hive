package upgrade

import (
	"path/filepath"
	"strings"
)

// Installation contains only observations of the executable selected by PATH.
// No update commands, package names or flags are read from a project file.
type Installation struct {
	Name      string
	Path      string
	Resolved  string
	Home      string
	PiDir     string
	Native    bool
	Writable  bool
	ManagedPi bool
}

func (i Installation) Plan() (Plan, error) {
	p := Plan{Provider: i.Name, Path: i.Path}
	selectTool := func(method, program string, args ...string) (Plan, error) {
		p.Method, p.Program, p.Args = method, program, args
		return p, nil
	}
	if !filepath.IsAbs(i.Path) || !filepath.IsAbs(i.Resolved) || !filepath.IsAbs(i.Home) || filepath.Base(i.Path) != i.Name {
		return p, ErrUnknown
	}
	bin := filepath.Dir(i.Path)
	prefix := filepath.Dir(bin)
	if filepath.Base(bin) == "bin" {
		rel, _ := filepath.Rel(prefix, i.Resolved)
		// Rel normalizes path components, so an empty package name cannot match.
		// A same-named brew somewhere else on PATH may use another prefix.
		parts := strings.Split(filepath.ToSlash(rel), "/")
		cask := map[string]string{"codex": "codex", "claude": "claude-code"}[i.Name]
		if i.Native && len(parts) >= 4 && parts[0] == "Caskroom" && parts[1] == cask {
			return selectTool("homebrew", filepath.Join(bin, "brew"), "upgrade", "--cask", cask)
		}
		pkg := map[string]string{"codex": "@openai/codex", "claude": "@anthropic-ai/claude-code", "pi": "@earendil-works/pi-coding-agent"}[i.Name]
		if strings.HasPrefix(filepath.ToSlash(rel), "lib/node_modules/"+pkg+"/") {
			return selectTool("npm", filepath.Join(bin, "npm"), "install", "--global", "--prefix", prefix, pkg+"@latest")
		}
	}
	local := filepath.Join(i.Home, ".local")
	switch i.Name {
	case "claude":
		if i.Native && filepath.Dir(i.Resolved) == filepath.Join(local, "share", "claude", "versions") {
			return selectTool("native", i.Path, "update")
		}
	case "codex", "agy":
		if i.Native && i.Writable && i.Path == i.Resolved && i.Path == filepath.Join(local, "bin", i.Name) {
			return selectTool("native", i.Path, "update")
		}
	case "pi":
		if i.ManagedPi && i.Resolved == filepath.Join(i.PiDir, "bin", "pi") {
			return selectTool("pi-installer", i.Path, "update", "--self", "--no-approve")
		}
	}
	return p, ErrUnknown
}
