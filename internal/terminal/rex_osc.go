package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/activity"
	"github.com/Koki-Taniguchi/hive/internal/policy"
)

const (
	oscStatusApp = "hive"

	statusIdle    = "idle"
	statusWorking = "working"
	statusDone    = "done"
	statusBlocked = "blocked"
	statusError   = "error"
	statusClear   = "clear"

	blockKindPermission = "permission"
	blockKindQuestion   = "question"

	maxOSC7501MsgBytes   = 240
	maxOSC7501TitleBytes = 96
	maxOSC7577Bytes      = 2048
)

// oscSanitizeText strips control characters (C0, DEL, C1) and invalid UTF-8,
// collapses whitespace into single spaces, and truncates on a rune boundary.
func oscSanitizeText(s string, maxBytes int) string {
	s = strings.ToValidUTF8(s, "")
	var b strings.Builder
	b.Grow(min(len(s), maxBytes))
	space := false
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == ' ' {
			if b.Len() > 0 {
				space = true
			}
			continue
		}
		need := utf8.RuneLen(r)
		if space {
			need++
		}
		if maxBytes > 0 && b.Len()+need > maxBytes {
			break
		}
		if space {
			b.WriteByte(' ')
			space = false
		}
		b.WriteRune(r)
	}
	return b.String()
}

// oscValidID checks the OSC 7501 id grammar:
// segment ("/" segment)*, segment := [A-Za-z0-9_.+-]{1,32}, <= 128 bytes, <= 8 levels.
func oscValidID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	parts := strings.Split(id, "/")
	if len(parts) > 8 {
		return false
	}
	for _, seg := range parts {
		if seg == "" || len(seg) > 32 {
			return false
		}
		for i := range len(seg) {
			c := seg[i]
			ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
				(c >= '0' && c <= '9') || c == '_' || c == '.' || c == '+' || c == '-'
			if !ok {
				return false
			}
		}
	}
	return true
}

// formatProgramStatus formats an OSC 7501 Program Status Protocol report.
// Pass progress < 0 when progress is indeterminate.
func formatProgramStatus(state, id, kind, title, msg string, progress int) string {
	switch state {
	case statusIdle, statusWorking, statusDone, statusBlocked, statusError, statusClear:
	default:
		return ""
	}
	pairs := make([]string, 0, 6)
	pairs = append(pairs, "state="+state)
	if id != "" {
		if !oscValidID(id) {
			return ""
		}
		pairs = append(pairs, "id="+id)
	}
	if state != statusClear {
		if id == "" {
			pairs = append(pairs, "app="+oscStatusApp)
		}
		if state == statusBlocked && (kind == blockKindPermission || kind == blockKindQuestion || kind == "auth") {
			pairs = append(pairs, "kind="+kind)
		}
		if (state == statusWorking || state == statusBlocked) && progress >= 0 && progress <= 100 {
			pairs = append(pairs, fmt.Sprintf("progress=%d", progress))
		}
		if clean := oscSanitizeText(title, maxOSC7501TitleBytes); clean != "" {
			pairs = append(pairs, "title="+base64.StdEncoding.EncodeToString([]byte(clean)))
		}
		if clean := oscSanitizeText(msg, maxOSC7501MsgBytes); clean != "" {
			pairs = append(pairs, "msg="+base64.StdEncoding.EncodeToString([]byte(clean)))
		}
	}
	return "\x1b]7501;" + strings.Join(pairs, ":") + "\x1b\\"
}

func emitProgramStatus(w io.Writer, ansi bool, state, id, kind, title, msg string, progress int) {
	if !ansi || w == nil {
		return
	}
	if seq := formatProgramStatus(state, id, kind, title, msg, progress); seq != "" {
		_, _ = io.WriteString(w, seq)
	}
}

// syncWorkerProgramStatus emits deduplicated OSC 7501 child records for each
// delegated worker tracked during a turn (id=worker/<index>).
func syncWorkerProgramStatus(w io.Writer, ansi bool, tracker *workerTracker, last map[int]string) {
	if !ansi || w == nil || tracker == nil {
		return
	}
	for _, num := range tracker.order {
		ws := tracker.byID[num]
		state := statusWorking
		msg := ws.detail
		switch ws.state {
		case activity.Completed:
			state = statusDone
			if msg == "" {
				msg = "Done"
			}
		case activity.Failed:
			state = statusError
			if msg == "" {
				msg = "Failed"
			}
		default:
			if msg == "" {
				msg = "Running"
			}
		}
		id := fmt.Sprintf("worker/%d", ws.index)
		seq := formatProgramStatus(state, id, "", ws.label, msg, -1)
		if seq == "" || last[ws.index] == seq {
			continue
		}
		last[ws.index] = seq
		_, _ = io.WriteString(w, seq)
	}
}

func validOSC7577Text(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r <= 0x1f || r == 0x7f || (r >= 0x80 && r <= 0x9f) {
			return false
		}
	}
	return true
}

func validOSC7577Program(prog string) bool {
	if prog == "" || !validOSC7577Text(prog) {
		return false
	}
	if strings.HasPrefix(prog, "/") {
		return true
	}
	return !strings.HasPrefix(prog, "-") && !strings.ContainsAny(prog, `/\`)
}

func signOSC7577(body, token string) string {
	sum := sha256.Sum256([]byte(body + ":" + token))
	return "\x1b]7577;" + body + ":mac=" + hex.EncodeToString(sum[:]) + "\x1b\\"
}

// formatProgramResume builds an authenticated OSC 7577 Program Resume Protocol
// sequence. Returns "" when inputs are invalid or exceed the 2048-byte minimum
// parser budget.
func formatProgramResume(pid int, now time.Time, token string, argv []string, cwd string) string {
	if token == "" || pid <= 0 || len(argv) == 0 || !validOSC7577Program(argv[0]) {
		return ""
	}
	ts := now.Unix()
	if ts <= 0 {
		return ""
	}
	encoded := make([]string, len(argv))
	for i, arg := range argv {
		if !validOSC7577Text(arg) {
			return ""
		}
		encoded[i] = base64.StdEncoding.EncodeToString([]byte(arg))
	}
	body := fmt.Sprintf("pid=%d:time=%d:argv=%s", pid, ts, strings.Join(encoded, ","))
	if cwd != "" {
		if !strings.HasPrefix(cwd, "/") || !validOSC7577Text(cwd) {
			return ""
		}
		body += ":cwd=" + base64.StdEncoding.EncodeToString([]byte(cwd))
	}
	seq := signOSC7577(body, token)
	if len(seq) > maxOSC7577Bytes {
		return ""
	}
	return seq
}

// formatProgramResumeClear builds an authenticated OSC 7577 clear=1 sequence.
func formatProgramResumeClear(pid int, now time.Time, token string) string {
	if token == "" || pid <= 0 {
		return ""
	}
	ts := now.Unix()
	if ts <= 0 {
		return ""
	}
	body := fmt.Sprintf("pid=%d:time=%d:clear=1", pid, ts)
	return signOSC7577(body, token)
}

type resumeReporter struct {
	w            io.Writer
	ansi         bool
	token        string
	pid          int
	bin          string
	now          func() time.Time
	lastKey      string
	noPersistent bool
}

func newResumeReporter(w io.Writer, ansi bool, token string, pid int, bin string, now func() time.Time) *resumeReporter {
	if bin == "" {
		bin = oscStatusApp
	}
	if now == nil {
		now = time.Now
	}
	return &resumeReporter{
		w:     w,
		ansi:  ansi,
		token: token,
		pid:   pid,
		bin:   bin,
		now:   now,
	}
}

func (r *resumeReporter) active() bool {
	return r != nil && r.ansi && r.w != nil && r.token != "" && r.pid > 0
}

func (r *resumeReporter) buildCommand(d dialogue, orchOn bool) ([]string, string) {
	argv := []string{r.bin}
	if d.id != "" {
		argv = append(argv, "--resume", d.id)
	}
	if r.noPersistent {
		argv = append(argv, "--no-persistent")
	}
	if !orchOn {
		argv = append(argv, "--no-orch")
	}
	switch {
	case d.access.plan:
		argv = append(argv, "--permission-mode", "plan")
	case !d.access.dangerous && d.access.saved != "" && d.access.saved != policy.Default:
		argv = append(argv, "--permission-mode", string(d.access.saved))
	}
	cwd := d.workDir()
	if !strings.HasPrefix(cwd, "/") {
		cwd = ""
	}
	return argv, cwd
}

// report emits an OSC 7577 resume record whenever the effective command or cwd
// changes. Unassigned scratch workspaces clear any previous record instead.
func (r *resumeReporter) report(d dialogue, orchOn bool) {
	if !r.active() {
		return
	}
	if d.scratch && d.id == "" {
		r.clear()
		return
	}
	argv, cwd := r.buildCommand(d, orchOn)
	key := strings.Join(argv, "\x00") + "\x01" + cwd
	if key == r.lastKey {
		return
	}
	seq := formatProgramResume(r.pid, r.now(), r.token, argv, cwd)
	if seq == "" {
		r.clear()
		return
	}
	_, _ = io.WriteString(r.w, seq)
	r.lastKey = key
}

// clear removes the resume record on explicit user exit. Callers must NOT call
// clear when terminating due to SIGHUP, SIGTERM, or a binary hot-reload.
func (r *resumeReporter) clear() {
	if !r.active() || r.lastKey == "" {
		return
	}
	if seq := formatProgramResumeClear(r.pid, r.now(), r.token); seq != "" {
		_, _ = io.WriteString(r.w, seq)
	}
	r.lastKey = ""
}
