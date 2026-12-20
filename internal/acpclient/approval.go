package acpclient

import (
	"path"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type ApprovalKind string

const (
	ApprovalRead    ApprovalKind = "read"
	ApprovalSearch  ApprovalKind = "search"
	ApprovalEdit    ApprovalKind = "edit"
	ApprovalCommand ApprovalKind = "command"
	ApprovalNetwork ApprovalKind = "network"
)

// ApprovalRequest is a permission request from an agent. Path is the file an
// edit targets; ACP requires absolute paths.
type ApprovalRequest struct {
	Kind    ApprovalKind `json:"kind"`
	Path    string       `json:"path,omitempty"`
	Command string       `json:"command,omitempty"`
}

type ApprovalDecision string

const (
	DecideAllow ApprovalDecision = "allow"
	DecideAsk   ApprovalDecision = "ask"
	DecideDeny  ApprovalDecision = "deny"
)

// DecideApproval answers an agent's request from the thread's permission mode
// (ACP-07). Reads and searches never wait. Auto and Full access allow
// everything. Auto-accept edits allows only edits inside workspaceDir. Any
// other mode asks the user in the conversation. The path check is lexical:
// it resolves ".." but cannot see symlinks.
func DecideApproval(mode policy.Permission, workspaceDir string, req ApprovalRequest) ApprovalDecision {
	switch {
	case req.Kind == ApprovalRead || req.Kind == ApprovalSearch:
		return DecideAllow
	case mode == policy.Auto || mode == policy.Bypass:
		return DecideAllow
	case mode == policy.AcceptEdits && req.Kind == ApprovalEdit && inside(workspaceDir, req.Path):
		return DecideAllow
	}
	return DecideAsk
}

// inside reports whether p is dir or below it. Relative paths are never
// inside, because the directory they resolve against is unknown.
func inside(dir, p string) bool {
	if !path.IsAbs(dir) || !path.IsAbs(p) {
		return false
	}
	dir, p = path.Clean(dir), path.Clean(p)
	return p == dir || strings.HasPrefix(p, strings.TrimSuffix(dir, "/")+"/")
}
