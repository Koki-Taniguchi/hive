package activity

// Summary omits tool names, paths, prompts, payloads, IDs and output. A
// command without an exit status clears the previous command's exit code.
type Summary struct {
	Calls       map[Kind]int  `json:"calls"`
	Problems    map[State]int `json:"problems,omitempty"`
	LastProblem Kind          `json:"last_problem_kind,omitempty"`
	LastState   State         `json:"last_problem_state,omitempty"`
	LastExit    *int          `json:"last_command_exit,omitempty"`
	Limited     bool          `json:"limited,omitempty"`
}

func (k Kind) valid() bool {
	switch k {
	case Command, Read, Edit, Search, MCP, Delegate, Other:
		return true
	}
	return false
}

func (l Log) Summary() *Summary {
	if len(l.Items) == 0 {
		return nil
	}
	s := &Summary{Calls: map[Kind]int{}, Problems: map[State]int{}, Limited: l.Limited}
	for _, item := range l.Items {
		if !item.Kind.valid() {
			continue
		}
		s.Calls[item.Kind]++
		if item.Kind == Command {
			s.LastExit = item.Clone().ExitCode
		}
		switch item.State {
		case Failed, Interrupted, Declined, Unknown:
			s.Problems[item.State]++
			s.LastProblem, s.LastState = item.Kind, item.State
		}
	}
	return s
}
