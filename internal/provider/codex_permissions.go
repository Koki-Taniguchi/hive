package provider

import (
	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

type codexAccess struct {
	sandbox, effective, approval, reviewer string
}

// The request and the effective response use different enum spellings.
func codexAccessFor(mode policy.Permission) codexAccess {
	switch mode {
	case policy.WorkspaceWrite:
		return codexAccess{"workspace-write", "workspaceWrite", "on-request", "user"}
	case policy.Auto:
		return codexAccess{"workspace-write", "workspaceWrite", "on-request", "auto_review"}
	case policy.Bypass:
		return codexAccess{"danger-full-access", "dangerFullAccess", "never", "user"}
	}
	return codexAccess{"read-only", "readOnly", "on-request", "user"}
}

// codexAccessOf keeps the questions of the user's own apps when the user skips
// all other prompts. The turn then answers the others itself.
func codexAccessOf(r agent.Request) codexAccess {
	access := codexAccessFor(r.Permission)
	if len(r.Connectors) > 0 && access.approval == "never" {
		access.approval = "on-request"
	}
	return access
}

type codexEffectiveAccess struct {
	ApprovalPolicy, ApprovalsReviewer string
	Sandbox                           struct {
		Type          string
		NetworkAccess *bool
		WritableRoots []string
	}
}

// A global profile may contain additional grant roots or enable network
// access. Refuse a mismatch before injecting even the conversation history.
func (a codexAccess) matches(r codexEffectiveAccess) bool {
	if a.approval != r.ApprovalPolicy || a.reviewer != r.ApprovalsReviewer || a.effective != r.Sandbox.Type {
		return false
	}
	return a.effective == "dangerFullAccess" || r.Sandbox.NetworkAccess != nil && !*r.Sandbox.NetworkAccess && len(r.Sandbox.WritableRoots) == 0
}
