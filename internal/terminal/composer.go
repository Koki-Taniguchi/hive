package terminal

import (
	"fmt"
	"path"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/policy"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

type statusSummary struct {
	branch    string
	used      int64
	capacity  int64
	hasCtx    bool
	activeRun string
	canSteer  bool
	waiting   int
}

func (s *statusSummary) observeTurn(t domain.Turn) {
	u := t.Reply.Usage
	if u.Context != nil && u.Capacity != nil && *u.Capacity > 0 {
		s.used = *u.Context
		s.capacity = *u.Capacity
		s.hasCtx = true
	}
	s.activeRun = ""
	s.canSteer = false
}

func (s *statusSummary) observeThread(t domain.Thread) {
	if t.Workspace.Branch != "" {
		s.branch = t.Workspace.Branch
	}
	s.activeRun = t.Active
}

func (s *statusSummary) observeStatus(v *usecase.ThreadStatus) {
	if v == nil {
		return
	}
	s.observeThread(v.Thread)
	s.canSteer = v.CanSteer
	s.waiting = v.Waiting
}

func (c Client) composerPrompt(d dialogue, info statusSummary) string {
	st := c.style()
	if !st.on {
		if info.activeRun != "" {
			return "実行中 › "
		}
		return "› "
	}
	if info.activeRun != "" {
		if info.canSteer {
			return st.boldCyan("実行中(追加指示可) › ")
		}
		return st.boldCyan("実行中 › ")
	}
	if d.access.dangerous {
		return st.boldRed("DANGEROUS › ")
	}
	if d.access.plan {
		return st.boldYellow("plan › ")
	}
	if d.access.current() == policy.Auto {
		return st.green("auto › ")
	}
	return st.boldCyan("› ")
}

func (c Client) composerFooter(d dialogue, info statusSummary, drafts int, width int) string {
	st := c.style()
	var left []string

	prov := d.provider
	if d.model != "" {
		prov += "/" + d.model
	}
	left = append(left, st.provider(field(prov)))

	if mode := d.access.display(); mode != "" {
		switch {
		case d.access.dangerous:
			left = append(left, st.boldRed("⚠ "+mode))
		case d.access.current() == policy.Auto:
			left = append(left, st.green(mode))
		default:
			left = append(left, st.yellow(mode))
		}
	}
	if d.id != "" {
		left = append(left, st.dim(field(d.label())))
	} else if d.worktree {
		left = append(left, st.cyan("worktree"))
	} else if d.scratch {
		left = append(left, st.cyan("scratch"))
	} else if d.dir != "" {
		left = append(left, st.dim(field(path.Base(d.dir))))
	}
	if info.branch != "" {
		left = append(left, st.dim("⎇ "+field(info.branch)))
	}
	if info.hasCtx && info.capacity > 0 {
		pct := float64(info.used) * 100 / float64(info.capacity)
		ctxText := fmt.Sprintf("ctx %.0f%%", min(100, max(0, pct)))
		switch {
		case pct >= 85:
			left = append(left, st.red(ctxText))
		case pct >= 65:
			left = append(left, st.yellow(ctxText))
		default:
			left = append(left, st.dim(ctxText))
		}
	}
	if d.share {
		left = append(left, st.green("+メモ"))
	}
	if d.global {
		left = append(left, st.green("+全体メモ"))
	}
	if !d.files.Empty() {
		left = append(left, st.cyan(fmt.Sprintf("+添付%d", d.files.Len())))
	}
	if info.activeRun != "" {
		badge := "● 実行中"
		if info.canSteer {
			badge += "(steer可)"
		}
		left = append(left, st.cyan(badge))
	}
	if info.waiting > 0 {
		left = append(left, st.yellow(fmt.Sprintf("待機%d", info.waiting)))
	}
	if drafts > 0 {
		left = append(left, st.dim(fmt.Sprintf("下書き%d", drafts)))
	}
	if d.busy != "reject" {
		left = append(left, st.dim("busy="+d.busy))
	}

	leftText := strings.Join(left, st.dim(" · "))
	rightHint := st.dim("/ コマンド · @ 委任 · Ctrl+R 履歴")
	if info.activeRun != "" {
		if info.canSteer {
			rightHint = st.dim("/steer 本文 · /queue add · /follow · /stop")
		} else {
			rightHint = st.dim("/queue add 本文 · /follow · /stop")
		}
	}
	lw := lineinput.VisibleWidth(leftText)
	rw := lineinput.VisibleWidth(rightHint)
	if width >= lw+rw+2 {
		return leftText + strings.Repeat(" ", width-lw-rw) + rightHint
	}
	return truncateANSI(leftText, max(16, width))
}

func truncateANSI(s string, maxWidth int) string {
	var b strings.Builder
	w := 0
	inEsc := false
	hasANSI := false
	for _, r := range s {
		if inEsc {
			b.WriteRune(r)
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEsc = false
			}
			continue
		}
		if r == '\x1b' {
			inEsc = true
			hasANSI = true
			b.WriteRune(r)
			continue
		}
		rw := lineinput.RuneWidth(r)
		if w+rw > maxWidth {
			if hasANSI {
				b.WriteString(ansiReset)
			}
			return b.String()
		}
		b.WriteRune(r)
		w += rw
	}
	return s
}
