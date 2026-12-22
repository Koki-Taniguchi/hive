package terminal

import (
	"strconv"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/mention"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/shell"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// dialogue holds only the local choices for the next prompt. Changes to
// persisted threads take effect here only after a successful response.
type dialogue struct {
	id, dir, workdir    string
	files               mention.Batch
	shells              shell.Batch
	provider, model     string
	effort              policy.Effort
	effortOverride      policy.Effort // explicit user choice across automatic role changes
	access              permissionChoice
	busy                string
	share, global, skip bool

	// Creation options are consumed once, on admission.
	fork, worktree, scratch bool
	reuse, base             string
}

func newDialogue(l launch) dialogue {
	t := l.selected
	d := dialogue{files: l.files, id: t.ID, dir: l.dir, provider: t.Target.Provider, model: t.Target.Model, effort: l.effort, effortOverride: l.effort, busy: "reject", skip: l.skip, fork: l.fork}
	if wd := t.Dir(); wd != "" && wd != d.dir {
		d.workdir = wd
	}
	if d.provider == "" {
		d.provider = "codex"
	}
	if l.provider != "" && l.provider != d.provider {
		d.provider, d.model = l.provider, ""
	}
	if l.model != "" {
		d.model = l.model
	}
	d.model, d.effort = domain.ModelEffort(d.provider, d.model, d.effort)
	d.access = permissionChoice{saved: l.initialPermission, next: l.permission, plan: l.planning(), auto: l.permission == policy.Auto, dangerous: l.dangerous}
	if !l.fork && d.provider == t.Target.Provider {
		d.access.saved = t.Permission
	}
	return d
}

func (d dialogue) workDir() string {
	if d.workdir != "" {
		return d.workdir
	}
	return d.dir
}

func (d dialogue) label() string {
	if d.fork {
		return d.id + " fork"
	}
	if d.id != "" {
		return d.id
	}
	if d.worktree {
		return "new worktree"
	}
	if d.scratch {
		return "new scratch"
	}
	return "new"
}

func (d dialogue) choice() string {
	v := d.provider
	if d.model != "" {
		v += "/" + d.model
	}
	if d.effort != "" {
		v += " [" + string(d.effort) + "]"
	}
	if mode := d.access.display(); mode != "" {
		v += " " + mode
	}
	if d.share {
		v += " +memory"
	}
	if d.global {
		v += " +global"
	}
	if !d.files.Empty() {
		v += " +files:" + strconv.Itoa(d.files.Len())
	}
	if !d.shells.Empty() {
		v += " +shell:" + strconv.Itoa(d.shells.Len())
	}
	if d.busy != "reject" {
		v += " busy=" + d.busy
	}
	return v
}

func (d *dialogue) clear(skip bool) {
	reuse := d.reuse
	if d.id != "" {
		reuse = d.id
	}
	access := permissionChoice{next: policy.Default}
	if d.access.dangerous && (d.provider == "" || policy.Bypass.Validate(d.provider) == nil) {
		access = permissionChoice{dangerous: true, next: policy.Bypass}
	}
	*d = dialogue{dir: d.dir, workdir: d.workdir, provider: d.provider, model: d.model, effort: d.effort, effortOverride: d.effortOverride, busy: d.busy, skip: skip,
		reuse: reuse, scratch: d.scratch, access: access}
}

func (d *dialogue) start(cmd, arg string, skip bool, cfg domain.Settings) {
	wasDangerous := d.access.dangerous
	*d = dialogue{dir: d.dir, provider: d.provider, busy: d.busy, skip: skip, worktree: cmd == "/worktree", scratch: cmd == "/scratch"}
	if d.worktree {
		d.base = arg
	} else if arg != "" {
		d.provider = arg
	}
	if !d.scratch {
		v := cfg.Choose(d.dir, d.provider)
		d.provider, d.model, d.access.saved = v.Provider, v.Model, v.Permission
		d.model, d.effort = domain.ModelEffort(d.provider, d.model, "")
	}
	if wasDangerous && d.access.saved == "" && (d.provider == "" || policy.Bypass.Validate(d.provider) == nil) {
		d.access.dangerous = true
		d.access.next = policy.Bypass
	}
}

func (d *dialogue) resume(t domain.Thread, skip bool) {
	if t.ID == "" {
		return
	}
	wasDangerous := d.access.dangerous
	workdir := ""
	if wd := t.Dir(); wd != "" && wd != t.Project {
		workdir = wd
	}
	*d = dialogue{id: t.ID, dir: t.Project, workdir: workdir, provider: t.Target.Provider, model: t.Target.Model,
		access: permissionChoice{saved: t.Permission, plan: t.Plan}, busy: d.busy, skip: skip}
	d.model, d.effort = domain.ModelEffort(d.provider, d.model, "")
	if wasDangerous && !t.Plan && !hasExplicitPermission(t.Permission) && (d.provider == "" || policy.Bypass.Validate(d.provider) == nil) {
		d.access.dangerous = true
		d.access.next = policy.Bypass
	}
}

func (d *dialogue) observeWorkspace(v *usecase.ThreadStatus) {
	if !d.scratch {
		return
	}
	if project, ok := scratchProject(d.id, v); ok {
		d.dir, d.scratch = project, false
	}
}

// Creation choices and attachments are consumed even when the user stops
// a newly admitted turn before its final response reaches the client.
func (d *dialogue) admitted(thread string) {
	d.id = thread
	d.files = mention.Batch{}
	d.shells = shell.Batch{}
	d.fork, d.reuse, d.worktree, d.base = false, "", false, ""
	d.access.next = ""
}

func (d *dialogue) applied(op host.Op, r host.Response) {
	switch op {
	case host.AutoMemory:
		d.share, d.skip = false, false
	case host.Status:
		d.observeWorkspace(r.Status)
	case host.Rewind:
		d.resetPermission()
	case host.Send:
		if r.Accepted != nil {
			d.admitted(r.Accepted.Thread)
			d.resetPermission()
			return
		}
		t := r.Outcome.Turn
		d.admitted(t.At.Thread)
		dangerous := d.access.dangerous && !t.Plan && (t.At.Target.Provider == "" || policy.Bypass.Validate(t.At.Target.Provider) == nil)
		next := policy.Permission("")
		if dangerous {
			next = policy.Bypass
		}
		d.access = permissionChoice{saved: t.NextPermission(), next: next, plan: t.Plan, auto: d.access.auto, dangerous: dangerous}
		if t.At.Project != "" {
			d.dir, d.scratch = t.At.Project, false
		}
		if t.At.Directory != "" && t.At.Directory != d.dir {
			d.workdir = t.At.Directory
		} else if t.At.Directory != "" || t.At.Project != "" {
			d.workdir = ""
		}
		d.provider = t.At.Target.Provider
		d.model, d.effort = domain.ModelEffort(d.provider, t.At.Target.Model, d.effort)
	}
}

func (d *dialogue) resetPermission() {
	// An implicit override could switch a planning thread back to work mode.
	if d.access.dangerous && !d.access.plan && (d.provider == "" || policy.Bypass.Validate(d.provider) == nil) {
		d.access = permissionChoice{saved: policy.Default, dangerous: true, next: policy.Bypass}
		return
	}
	d.access = permissionChoice{plan: d.access.plan, saved: policy.Default}
}
