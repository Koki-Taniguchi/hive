package domain

// Project identifies shared notes and preferences. A managed worktree may
// execute in a different directory without changing the project identity.
type Workspace struct {
	Directory   string `json:"directory,omitempty"`
	Branch      string `json:"branch,omitempty"`
	Base        string `json:"base,omitempty"`
	Scratch     bool   `json:"scratch,omitempty"`
	Checkpoints bool   `json:"checkpoints,omitempty"`
}

func (w Workspace) Captures() bool { return w.Checkpoints || w.Branch != "" }

func (t Thread) Dir() string {
	if t.Workspace.Directory != "" {
		return t.Workspace.Directory
	}
	return t.Project
}

type Snapshot struct {
	Tree string `json:"tree"`
	Head string `json:"head"`
}

type Inspection struct {
	Action      string `json:"action"`
	Source      string `json:"source,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Path        string `json:"path,omitempty"`
	Search      string `json:"search,omitempty"`
	IgnoreSpace bool   `json:"ignore_space,omitempty"`
}
