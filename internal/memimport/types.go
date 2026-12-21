// Package memimport parses, deduplicates, and fact-checks per-project memory
// candidates collected from external coding CLIs (Claude Code, Codex,
// Antigravity, Pi) and repository instruction documents.
package memimport

// Source identifies which CLI or repository document produced a candidate.
type Source string

const (
	SourceClaude Source = "claude"
	SourceCodex  Source = "codex"
	SourceAgy    Source = "agy"
	SourcePi     Source = "pi"
	SourceRepo   Source = "repo"
)

// OriginKind distinguishes structured memory files, repo docs, and session prompts.
type OriginKind string

const (
	OriginMemoryFile    OriginKind = "memory_file"
	OriginRepoDoc       OriginKind = "repo_doc"
	OriginSessionPrompt OriginKind = "session_prompt"
)

// Candidate is a single factual or preference item extracted before verification.
type Candidate struct {
	Source        Source     `json:"source"`
	OriginKind    OriginKind `json:"origin_kind"`
	OriginPath    string     `json:"origin_path"`
	SuggestedName string     `json:"suggested_name"`
	Text          string     `json:"text"`
}

// Verdict records the outcome of deterministic local verification.
type Verdict string

const (
	VerdictVerified   Verdict = "verified"
	VerdictUnverified Verdict = "unverified"
	VerdictStale      Verdict = "stale"
	VerdictDuplicate  Verdict = "duplicate"
	VerdictSensitive  Verdict = "sensitive"
)

// Evidence captures a single workspace check performed on a candidate.
type Evidence struct {
	Kind   string `json:"kind"` // "path", "make_target", "symbol"
	Target string `json:"target"`
	Found  bool   `json:"found"`
}

// Result pairs a candidate with its deterministic verification verdict and evidence.
type Result struct {
	Candidate Candidate  `json:"candidate"`
	Verdict   Verdict    `json:"verdict"`
	Evidence  []Evidence `json:"evidence,omitempty"`
	Reason    string     `json:"reason,omitempty"`
}

// WorkspaceProbe checks deterministic facts against a project directory without
// importing OS I/O packages into this core package.
type WorkspaceProbe interface {
	PathExists(relPath string) bool
	HasMakeTarget(target string) bool
	HasSymbol(ident string) bool
}

// VerifiedNote is a single note returned by LLM deep verification.
type VerifiedNote struct {
	Name   string `json:"name"`
	Text   string `json:"text"`
	Status string `json:"status"`
	Reason string `json:"reason,omitempty"`
}
