package memimport

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/infra/native"
	"github.com/Koki-Taniguchi/hive/internal/memimport"
	"github.com/Koki-Taniguchi/hive/internal/transcript"
)

const (
	maxMarkdownBytes   = 256 << 10 // 256 KiB per markdown file
	maxAgyTranscript   = 16 << 20  // 16 MiB per Antigravity transcript
	maxSessionsPerCLI  = 25
	maxAgyBrainFolders = 200
)

// CollectStats summarizes how many files and sessions were scanned per CLI.
type CollectStats struct {
	FilesRead       int                      `json:"files_read"`
	SessionsScanned int                      `json:"sessions_scanned"`
	PerSource       map[memimport.Source]int `json:"per_source"`
}

// Collect gathers folder-scoped memory candidates from the selected CLIs
// (claude, codex, agy, pi) and repository instruction docs.
func Collect(ctx context.Context, projectDir string, providers []string, getenv func(string) string) ([]memimport.Candidate, CollectStats, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	absProject, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, CollectStats{}, fmt.Errorf("resolve project path: %w", err)
	}
	absProject = filepath.Clean(absProject)
	aliases := []string{absProject}
	if resolved, err := filepath.EvalSymlinks(absProject); err == nil {
		resolved = filepath.Clean(resolved)
		if resolved != absProject {
			aliases = append(aliases, resolved)
		}
	}

	selected, err := normalizeProviders(providers)
	if err != nil {
		return nil, CollectStats{}, err
	}

	stats := CollectStats{PerSource: make(map[memimport.Source]int)}
	var all []memimport.Candidate
	appendCandidates := func(cands []memimport.Candidate) {
		for _, c := range cands {
			all = append(all, c)
			stats.PerSource[c.Source]++
		}
	}

	now := time.Now()
	if selected["claude"] {
		appendCandidates(collectClaude(ctx, absProject, aliases, getenv, now, &stats))
	}
	if selected["codex"] {
		appendCandidates(collectCodex(ctx, absProject, aliases, getenv, now, &stats))
	}
	if selected["agy"] {
		appendCandidates(collectAgy(ctx, absProject, aliases, getenv, &stats))
	}
	if selected["pi"] {
		appendCandidates(collectPi(ctx, absProject, aliases, getenv, now, &stats))
	}

	return all, stats, nil
}

func normalizeProviders(providers []string) (map[string]bool, error) {
	all := map[string]bool{"claude": true, "codex": true, "agy": true, "pi": true}
	if len(providers) == 0 {
		return all, nil
	}
	out := make(map[string]bool)
	for _, raw := range providers {
		for part := range strings.SplitSeq(raw, ",") {
			p := strings.ToLower(strings.TrimSpace(part))
			if p == "" {
				continue
			}
			if p == "all" {
				return all, nil
			}
			if !all[p] {
				return nil, fmt.Errorf("unknown provider %q (expected all, claude, codex, agy, or pi)", p)
			}
			out[p] = true
		}
	}
	if len(out) == 0 {
		return all, nil
	}
	return out, nil
}

func collectClaude(ctx context.Context, projectDir string, aliases []string, getenv func(string) string, now time.Time, stats *CollectStats) []memimport.Candidate {
	var out []memimport.Candidate
	base := getenv("CLAUDE_CONFIG_DIR")
	if base == "" {
		if home := getenv("HOME"); home != "" {
			base = filepath.Join(home, ".claude")
		}
	}
	seenFiles := make(map[string]bool)
	if base != "" {
		for _, alias := range aliases {
			memDir := filepath.Join(base, "projects", encodeClaudeProject(alias), "memory")
			out = append(out, collectMarkdownDir(memimport.SourceClaude, memimport.OriginMemoryFile, memDir, ".", seenFiles, stats)...)
		}
	}
	// Repo instruction docs for Claude.
	for _, rel := range []string{"CLAUDE.md", filepath.Join(".claude", "CLAUDE.md")} {
		out = append(out, collectMarkdownFile(memimport.SourceClaude, memimport.OriginRepoDoc, projectDir, rel, seenFiles, stats)...)
	}
	// Claude native sessions for this project.
	out = append(out, collectNativeSessions(ctx, "claude", memimport.SourceClaude, aliases, getenv, now, stats)...)
	return out
}

func encodeClaudeProject(projectDir string) string {
	r := strings.NewReplacer("/", "-", ".", "-")
	return r.Replace(filepath.Clean(projectDir))
}

func collectCodex(ctx context.Context, projectDir string, aliases []string, getenv func(string) string, now time.Time, stats *CollectStats) []memimport.Candidate {
	var out []memimport.Candidate
	base := getenv("CODEX_HOME")
	if base == "" {
		if home := getenv("HOME"); home != "" {
			base = filepath.Join(home, ".codex")
		}
	}
	seenFiles := make(map[string]bool)
	if base != "" {
		// Codex memories filtered strictly to notes referencing this project folder/name.
		memDir := filepath.Join(base, "memories")
		projBase := filepath.Base(projectDir)
		named := projectName(projBase)
		if entries, err := os.ReadDir(memDir); err == nil {
			for _, ent := range entries {
				if ent.IsDir() || strings.ToLower(filepath.Ext(ent.Name())) != ".md" {
					continue
				}
				p := filepath.Join(memDir, ent.Name())
				if seenFiles[p] {
					continue
				}
				data, err := readBoundedRegularFile(memDir, ent.Name(), maxMarkdownBytes)
				if err != nil {
					continue
				}
				text := string(data)
				if !containsProjectPath(text, aliases) && (len(projBase) < 3 || !named.MatchString(text)) {
					continue
				}
				seenFiles[p] = true
				stats.FilesRead++
				out = append(out, memimport.ParseMarkdownMemory(memimport.SourceCodex, memimport.OriginMemoryFile, p, text)...)
			}
		}
		// Archived Codex sessions matching this project.
		archDir := filepath.Join(base, "archived_sessions")
		if entries, err := os.ReadDir(archDir); err == nil {
			scanned := 0
			for _, ent := range entries {
				if scanned >= maxSessionsPerCLI || ctx.Err() != nil {
					break
				}
				if ent.IsDir() || filepath.Ext(ent.Name()) != ".jsonl" {
					continue
				}
				p := filepath.Join(archDir, ent.Name())
				for _, alias := range aliases {
					doc, err := native.ReadFile(ctx, "codex", alias, p)
					if err != nil {
						continue
					}
					scanned++
					stats.SessionsScanned++
					out = append(out, extractSessionDoc(memimport.SourceCodex, p, doc)...)
					break
				}
			}
		}
	}
	for _, rel := range []string{"AGENTS.md", filepath.Join(".codex", "AGENTS.md")} {
		out = append(out, collectMarkdownFile(memimport.SourceCodex, memimport.OriginRepoDoc, projectDir, rel, seenFiles, stats)...)
	}
	out = append(out, collectNativeSessions(ctx, "codex", memimport.SourceCodex, aliases, getenv, now, stats)...)
	return out
}

// projectName matches name as a whole word or path element. A word goes on after
// a hyphen, and after a dot unless the dot ends the sentence. Japanese does not
// separate words, so its characters may touch the name.
func projectName(name string) *regexp.Regexp {
	const japanese = `\p{Han}\p{Hiragana}\p{Katakana}`
	return regexp.MustCompile(`(?i)(?:^|[^\pL\pN_.-]|[` + japanese + `])` + regexp.QuoteMeta(name) +
		`(?:$|[^\pL\pN_.-]|[` + japanese + `]|\.(?:$|[^\pL\pN_-]))`)
}

func collectAgy(ctx context.Context, projectDir string, aliases []string, getenv func(string) string, stats *CollectStats) []memimport.Candidate {
	var out []memimport.Candidate
	seenFiles := make(map[string]bool)

	var brainRoots []string
	if custom := getenv("AGY_HOME"); custom != "" {
		brainRoots = append(brainRoots, filepath.Join(custom, "brain"))
	}
	if home := getenv("HOME"); home != "" {
		brainRoots = append(brainRoots,
			filepath.Join(home, ".gemini", "antigravity-cli", "brain"),
			filepath.Join(home, ".gemini", "antigravity", "brain"),
		)
	}

	seenBrains := make(map[string]bool)
	for _, root := range brainRoots {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		scannedDirs := 0
		for _, ent := range entries {
			if ctx.Err() != nil || scannedDirs >= maxAgyBrainFolders {
				break
			}
			if !ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
				continue
			}
			convDir := filepath.Join(root, ent.Name())
			if seenBrains[convDir] {
				continue
			}
			seenBrains[convDir] = true
			scannedDirs++

			txPath := filepath.Join(convDir, ".system_generated", "logs", "transcript.jsonl")
			prompts, matched := parseAgyTranscript(txPath, aliases)
			if !matched {
				continue
			}
			stats.SessionsScanned++
			if len(prompts) > 0 {
				out = append(out, memimport.ExtractFromSessionPrompts(memimport.SourceAgy, txPath, prompts)...)
			}
			// Also collect top-level markdown artifacts inside the matched brain folder.
			out = append(out, collectMarkdownDir(memimport.SourceAgy, memimport.OriginMemoryFile, convDir, ".", seenFiles, stats)...)
		}
	}

	for _, rel := range []string{"GEMINI.md", filepath.Join(".gemini", "GEMINI.md")} {
		out = append(out, collectMarkdownFile(memimport.SourceAgy, memimport.OriginRepoDoc, projectDir, rel, seenFiles, stats)...)
	}
	return out
}

type agyTranscriptLine struct {
	Type    string `json:"type"`
	Source  string `json:"source"`
	Content string `json:"content"`
}

func parseAgyTranscript(path string, aliases []string) (prompts []string, matched bool) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxAgyTranscript {
		return nil, false
	}
	if !ownedByCurrentUser(info) {
		return nil, false
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	sc := bufio.NewScanner(io.LimitReader(f, maxAgyTranscript))
	sc.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for sc.Scan() {
		line := sc.Text()
		if !matched && containsProjectPath(line, aliases) {
			matched = true
		}
		if !strings.Contains(line, `"USER_INPUT"`) {
			continue
		}
		var rec agyTranscriptLine
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			continue
		}
		if rec.Type != "USER_INPUT" {
			continue
		}
		prompt := stripUserRequestTags(rec.Content)
		if prompt != "" {
			prompts = append(prompts, prompt)
		}
	}
	if !matched {
		return nil, false
	}
	return prompts, true
}

func stripUserRequestTags(s string) string {
	s = strings.TrimSpace(s)
	if start := strings.Index(s, "<USER_REQUEST>"); start >= 0 {
		s = s[start+len("<USER_REQUEST>"):]
		if end := strings.Index(s, "</USER_REQUEST>"); end >= 0 {
			s = s[:end]
		}
	}
	return strings.TrimSpace(s)
}

func collectPi(ctx context.Context, projectDir string, aliases []string, getenv func(string) string, now time.Time, stats *CollectStats) []memimport.Candidate {
	var out []memimport.Candidate
	seenFiles := make(map[string]bool)
	out = append(out, collectMarkdownDir(memimport.SourcePi, memimport.OriginRepoDoc, projectDir, ".pi", seenFiles, stats)...)
	out = append(out, collectMarkdownFile(memimport.SourcePi, memimport.OriginRepoDoc, projectDir, "PI.md", seenFiles, stats)...)
	out = append(out, collectNativeSessions(ctx, "pi", memimport.SourcePi, aliases, getenv, now, stats)...)
	return out
}

func collectNativeSessions(ctx context.Context, provider string, src memimport.Source, aliases []string, getenv func(string) string, now time.Time, stats *CollectStats) []memimport.Candidate {
	store, err := native.For(provider, getenv)
	if err != nil {
		return nil
	}
	var out []memimport.Candidate
	seenIDs := make(map[string]bool)
	for _, alias := range aliases {
		preview, err := store.List(ctx, alias, now)
		if err != nil {
			continue
		}
		count := 0
		for _, entry := range preview.Entries {
			if ctx.Err() != nil || count >= maxSessionsPerCLI {
				break
			}
			if seenIDs[entry.ID] {
				continue
			}
			seenIDs[entry.ID] = true
			doc, err := store.Load(ctx, alias, entry)
			if err != nil {
				continue
			}
			count++
			stats.SessionsScanned++
			out = append(out, extractSessionDoc(src, provider+":session:"+entry.ID, doc)...)
		}
	}
	return out
}

func extractSessionDoc(src memimport.Source, origin string, doc transcript.Session) []memimport.Candidate {
	sel, err := doc.Select(transcript.Cursor{})
	if err != nil {
		return nil
	}
	var prompts []string
	for _, m := range sel.Messages {
		if m.User && strings.TrimSpace(m.Text) != "" {
			prompts = append(prompts, m.Text)
		}
	}
	return memimport.ExtractFromSessionPrompts(src, origin, prompts)
}

// collectMarkdownDir reads the folder rel of base. Links cannot lead out of base.
func collectMarkdownDir(src memimport.Source, kind memimport.OriginKind, base, rel string, seen map[string]bool, stats *CollectStats) []memimport.Candidate {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), rel)
	if err != nil {
		return nil
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})
	var out []memimport.Candidate
	for _, ent := range entries {
		if ent.IsDir() || strings.HasPrefix(ent.Name(), ".") {
			continue
		}
		if strings.ToLower(filepath.Ext(ent.Name())) != ".md" {
			continue
		}
		out = append(out, collectMarkdownFile(src, kind, base, filepath.Join(rel, ent.Name()), seen, stats)...)
	}
	return out
}

func collectMarkdownFile(src memimport.Source, kind memimport.OriginKind, base, rel string, seen map[string]bool, stats *CollectStats) []memimport.Candidate {
	clean := filepath.Join(base, rel)
	if seen[clean] {
		return nil
	}
	data, err := readBoundedRegularFile(base, rel, maxMarkdownBytes)
	if err != nil {
		return nil
	}
	seen[clean] = true
	stats.FilesRead++
	return memimport.ParseMarkdownMemory(src, kind, clean, string(data))
}

// readBoundedRegularFile reads the file rel of base. A linked folder must not
// lead to the instructions of another project, so os.Root keeps it inside base.
func readBoundedRegularFile(base, rel string, maxBytes int64) ([]byte, error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(rel)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > maxBytes {
		return nil, errors.New("unsupported file type or size")
	}
	if !ownedByCurrentUser(info) {
		return nil, errors.New("file not owned by current user")
	}
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, maxBytes))
}

func ownedByCurrentUser(info os.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return st.Uid == uint32(os.Geteuid())
}

func containsProjectPath(haystack string, aliases []string) bool {
	for _, alias := range aliases {
		if alias == "" {
			continue
		}
		offset := 0
		for {
			idx := strings.Index(haystack[offset:], alias)
			if idx < 0 {
				break
			}
			end := offset + idx + len(alias)
			if end == len(haystack) {
				return true
			}
			next := haystack[end]
			if next == '/' || next == '\\' || next == '"' || next == '\'' || next == ' ' || next == '\t' || next == '\n' || next == '\r' || next == ',' || next == ')' || next == ']' || next == ':' {
				return true
			}
			offset = offset + idx + 1
			if offset >= len(haystack) {
				break
			}
		}
	}
	return false
}
