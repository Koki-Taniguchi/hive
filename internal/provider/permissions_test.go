package provider

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/agent"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

func TestCodexRequiresConfirmedAccessBeforeHistory(t *testing.T) {
	for _, tt := range []struct {
		mode                                   policy.Permission
		sandbox, effective, approval, reviewer string
	}{
		{"", "read-only", "readOnly", "on-request", "user"},
		{policy.Default, "read-only", "readOnly", "on-request", "user"},
		{policy.WorkspaceWrite, "workspace-write", "workspaceWrite", "on-request", "user"},
		{policy.Auto, "workspace-write", "workspaceWrite", "on-request", "auto_review"},
		{policy.Bypass, "danger-full-access", "dangerFullAccess", "never", "user"},
	} {
		for _, change := range []string{"", "scope", "reviewer", "approval", "network", "unknownNetwork", "roots"} {
			sb := object{"type": tt.effective}
			if tt.mode != policy.Bypass {
				sb["networkAccess"] = false
			}
			reply := object{"thread": object{"id": "t", "ephemeral": true}, "sandbox": sb, "approvalPolicy": tt.approval, "approvalsReviewer": tt.reviewer}
			switch change {
			case "scope":
				sb["type"] = "unknown"
			case "reviewer":
				reply["approvalsReviewer"] = "other"
			case "approval":
				reply["approvalPolicy"] = "other"
			case "network", "unknownNetwork", "roots":
				if tt.mode == policy.Bypass {
					continue
				}
				switch change {
				case "network":
					sb["networkAccess"] = true
				case "unknownNetwork":
					delete(sb, "networkAccess")
				case "roots":
					sb["writableRoots"] = []string{"/elsewhere"}
				}
			}
			data, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			f := script(fmt.Sprintf(`{"id":1,"result":{"userAgent":"test"}} {"id":2,"result":%s}
              {"id":3,"result":{}} {"id":4,"result":{"turn":{"id":"ok"}}}
              {"method":"turn/completed","params":{"threadId":"t","turn":{"id":"ok","status":"completed"}}}`, data))
			c, _ := New(f, nil).Resolve("codex", "")
			r := request()
			r.Context = "private"
			r.Permission = tt.mode
			got, err := c.Driver.Run(t.Context(), r, agent.Hooks{})
			if got.Session != "" || len(f.sent) < 3 {
				t.Fatal(tt, f.sent, got)
			}
			params := f.sent[2]["params"].(object)
			if params["approvalPolicy"] != tt.approval || params["sandbox"] != tt.sandbox || params["approvalsReviewer"] != tt.reviewer || params["ephemeral"] != true {
				t.Fatal(tt, params)
			}
			if change == "" {
				if err != nil || len(f.sent) != 5 || f.sent[3]["method"] != "thread/inject_items" || f.sent[4]["method"] != "turn/start" {
					t.Fatal(tt, err, f.sent)
				}
			} else if err == nil || !strings.Contains(err.Error(), "permission") || len(f.sent) != 3 {
				t.Fatal(tt, change, err, f.sent)
			}
		}
	}
}

func TestPermissionModesAtTransportBoundary(t *testing.T) {
	for _, name := range []string{"claude", "agy", "pi", "codex"} {
		for _, mode := range []policy.Permission{"", policy.Default, policy.AcceptEdits, policy.WorkspaceWrite, policy.Auto, policy.Bypass, "invalid", "--resume"} {
			f := script("")
			c, _ := New(f, nil).Resolve(name, "")
			r := request()
			r.Permission = mode
			_, err := c.Driver.Run(t.Context(), r, agent.Hooks{})
			if mode != "" && !slices.Contains(policy.Permissions(name), mode) {
				if err == nil || f.calls != 0 {
					t.Fatal(name, mode, f.calls)
				}
				continue
			}
			if err != io.EOF || f.calls != 1 {
				t.Fatal(name, mode, err)
			}
			args := f.launch.Args
			switch name {
			case "claude":
				n := slices.Index(args, "--permission-mode")
				if n < 0 || args[n+1] != mode.Name() || !slices.Contains(args, "--no-session-persistence") || !slices.Contains(args, "--permission-prompt-tool") {
					t.Fatal(args)
				}
			case "agy":
				if !f.launch.TemporaryAgy || args[0] != "acp" || slices.Contains(args, "--dangerously-skip-permissions") != (mode == policy.Bypass) {
					t.Fatal(args)
				}
			case "pi":
				if slices.Contains(args, "--no-tools") != (mode != policy.Bypass) || !slices.Contains(args, "--no-extensions") || !slices.Contains(args, "--no-session") {
					t.Fatal(args)
				}
				r.Ephemeral = true
				r.Servers = &agent.ToolSet{PiDir: "/private", Servers: map[string]agent.ToolCommand{"tools": {}}}
				args = piArgs(r)
				n := slices.Index(args, "--tools")
				want := "mcp__tools__*"
				if mode == policy.Bypass {
					want = "read,bash,edit,write,grep,find,ls," + want
				}
				if n < 0 || args[n+1] != want {
					t.Fatal(args)
				}
				if slices.Contains(args, "--no-builtin-tools") != (mode != policy.Bypass) || n < 0 || strings.Contains(args[n+1], "bash") != (mode == policy.Bypass) || !strings.HasSuffix(args[n+1], "mcp__tools__*") || !slices.Contains(args, "--no-session") {
					t.Fatal(args)
				}
			}
		}
	}
}
