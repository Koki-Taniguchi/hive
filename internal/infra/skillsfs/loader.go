// Package skillsfs discovers AGENTS.md instruction files and Agent Skills
// (SKILL.md) across project and user directories following open OSS standards.
package skillsfs

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/Koki-Taniguchi/hive/internal/skills"
)

const (
	maxAgentsFileBytes = 32 << 10  // 32 KiB per AGENTS.md file
	maxSkillFileBytes  = 128 << 10 // 128 KiB per SKILL.md file
)

// Issue reports a malformed or skipped SKILL.md / AGENTS.md file during checks.
type Issue struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// Loader implements workspace AGENTS.md + Agent Skills discovery for hive turns.
type Loader struct {
	Getenv func(string) string
	// Home is the hive home that records which skills are off.
	Home string
}

// LoadWorkspace returns merged AGENTS.md instructions and the enabled skills for
// projectDir. Without a project, only the user's own skills apply. No skill is
// offered while the choices of the user cannot be read.
func (l Loader) LoadWorkspace(projectDir string) (string, []skills.Skill) {
	var docs []skills.InstructionDoc
	if projectDir != "" {
		docs = DiscoverInstructions(projectDir, l.Getenv)
	}
	var avail []skills.Skill
	if choices, err := LoadChoices(l.Home); err == nil {
		found, _ := DiscoverSkills(projectDir, l.Getenv)
		avail = choices.Filter(projectDir, found)
	}
	return skills.MergeInstructions(docs, skills.DefaultAgentsBudget), avail
}

// DiscoverInstructions finds user-level (~/.agents/AGENTS.md, ~/.hive/AGENTS.md)
// and project-level AGENTS.md / AGENTS.override.md files walking from the git
// repository root down to projectDir.
func DiscoverInstructions(projectDir string, getenv func(string) string) []skills.InstructionDoc {
	if getenv == nil {
		getenv = os.Getenv
	}
	var docs []skills.InstructionDoc
	seen := make(map[string]bool)

	addFile := func(path string, scope skills.Scope, kind string) bool {
		clean := filepath.Clean(path)
		if seen[clean] {
			return false
		}
		data, err := readOwnedFile(clean, maxAgentsFileBytes)
		if err != nil {
			return false
		}
		seen[clean] = true
		docs = append(docs, skills.InstructionDoc{
			Path:    clean,
			Scope:   scope,
			Kind:    kind,
			Content: string(data),
		})
		return true
	}

	// User-level global AGENTS.md files.
	if home := getenv("HOME"); home != "" {
		addFile(filepath.Join(home, ".agents", "AGENTS.md"), skills.ScopeUser, "AGENTS.md")
		addFile(filepath.Join(home, ".hive", "AGENTS.md"), skills.ScopeUser, "AGENTS.md")
	}

	// Project-level hierarchical discovery (git root -> projectDir).
	if absProj, err := filepath.Abs(projectDir); err == nil {
		absProj = filepath.Clean(absProj)
		chain := dirChainFromGitRoot(absProj)
		for _, dir := range chain {
			// Per AGENTS.md spec, AGENTS.override.md takes precedence over AGENTS.md in the same directory.
			if !addFile(filepath.Join(dir, "AGENTS.override.md"), skills.ScopeProject, "AGENTS.override.md") {
				addFile(filepath.Join(dir, "AGENTS.md"), skills.ScopeProject, "AGENTS.md")
			}
		}
	}
	return docs
}

func dirChainFromGitRoot(projectDir string) []string {
	var chain []string
	cur := projectDir
	for {
		chain = append(chain, cur)
		if _, err := os.Lstat(filepath.Join(cur, ".git")); err == nil {
			slices.Reverse(chain)
			return chain
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			// No git root found; only inspect projectDir itself.
			return []string{projectDir}
		}
		cur = parent
	}
}

type skillRoot struct {
	dir    string
	scope  skills.Scope
	source string
}

// DiscoverSkills scans open-standard Agent Skills directories in precedence order
// (project overrides user; .agents/skills has highest priority).
func DiscoverSkills(projectDir string, getenv func(string) string) ([]skills.Skill, []Issue) {
	if getenv == nil {
		getenv = os.Getenv
	}
	var roots []skillRoot
	if projectDir != "" {
		if absProj, err := filepath.Abs(projectDir); err == nil {
			absProj = filepath.Clean(absProj)
			roots = append(roots,
				skillRoot{dir: filepath.Join(absProj, ".agents", "skills"), scope: skills.ScopeProject, source: ".agents/skills"},
				skillRoot{dir: filepath.Join(absProj, ".hive", "skills"), scope: skills.ScopeProject, source: ".hive/skills"},
				skillRoot{dir: filepath.Join(absProj, ".claude", "skills"), scope: skills.ScopeProject, source: ".claude/skills"},
			)
		}
	}
	if home := getenv("HOME"); home != "" {
		roots = append(roots,
			skillRoot{dir: filepath.Join(home, ".agents", "skills"), scope: skills.ScopeUser, source: "~/.agents/skills"},
			skillRoot{dir: filepath.Join(home, ".hive", "skills"), scope: skills.ScopeUser, source: "~/.hive/skills"},
			skillRoot{dir: filepath.Join(home, ".claude", "skills"), scope: skills.ScopeUser, source: "~/.claude/skills"},
			skillRoot{dir: filepath.Join(home, ".codex", "skills"), scope: skills.ScopeUser, source: "~/.codex/skills"},
		)
	}

	var found []skills.Skill
	var issues []Issue
	seenNames := make(map[string]bool)
	seenDirs := make(map[string]bool)

	for _, root := range roots {
		cleanRoot := filepath.Clean(root.dir)
		if seenDirs[cleanRoot] {
			continue
		}
		seenDirs[cleanRoot] = true

		entries, err := os.ReadDir(cleanRoot)
		if err != nil {
			continue
		}
		slices.SortFunc(entries, func(a, b os.DirEntry) int {
			return strings.Compare(a.Name(), b.Name())
		})
		for _, ent := range entries {
			if strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			skillDir := filepath.Join(cleanRoot, ent.Name())
			info, err := os.Stat(skillDir)
			if err != nil || !info.IsDir() {
				continue
			}
			// Agents receive the real location: a CLI may refuse to follow a link.
			if ent.Type()&os.ModeSymlink != 0 {
				if skillDir, err = filepath.EvalSymlinks(skillDir); err != nil {
					continue
				}
			}
			skillFile := filepath.Join(skillDir, "SKILL.md")
			data, err := readOwnedFile(skillFile, maxSkillFileBytes)
			if err != nil {
				continue
			}
			sk, err := skills.ParseSkillMD(string(data), skills.Skill{
				Name:   ent.Name(),
				Scope:  root.scope,
				Source: root.source,
				Path:   skillFile,
				Dir:    skillDir,
			})
			if err != nil {
				issues = append(issues, Issue{Path: skillFile, Message: err.Error()})
				continue
			}
			if seenNames[sk.Name] {
				continue
			}
			seenNames[sk.Name] = true
			found = append(found, sk)
		}
	}
	return found, issues
}

func readOwnedFile(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, os.ErrNotExist
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != uint32(os.Geteuid()) {
		return nil, os.ErrPermission
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}
