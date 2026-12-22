package service

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

type Severity string

const (
	SeverityOK    Severity = "ok"
	SeverityWarn  Severity = "warn"
	SeverityError Severity = "error"
)

type Check struct {
	Name     string   `json:"name"`
	Severity Severity `json:"severity"`
	Summary  string   `json:"summary"`
	Hint     string   `json:"hint,omitempty"`
}

type Report struct {
	OK       bool    `json:"ok"`
	Warnings int     `json:"warnings"`
	Errors   int     `json:"errors"`
	Checks   []Check `json:"checks"`
}

// Snapshot holds observed host diagnostics evaluated by EvaluateDoctor (OPS-03).
type Snapshot struct {
	HomeDir              string
	HomeExists           bool
	HomePermOK           bool
	JournalExists        bool
	JournalBytes         int64
	JournalErr           string
	SettingsValid        bool
	SettingsErr          string
	DaemonRunning        bool
	DaemonPID            int
	ClientVersion        string
	ServerVersion        string
	InstalledCLIs        []string
	ServiceInstalled     bool
	ServiceRunning       bool
	WebhookSecretsPermOK bool
	RemoteSecretsPermOK  bool
}

// EvaluateDoctor converts observed system state into a structured health report.
func EvaluateDoctor(s Snapshot) Report {
	var checks []Check
	add := func(name string, sev Severity, summary, hint string) {
		checks = append(checks, Check{Name: name, Severity: sev, Summary: summary, Hint: hint})
	}

	switch {
	case !s.HomeExists:
		add("home_dir", SeverityWarn, "HIVE_HOME does not exist yet ("+s.HomeDir+")", "Run any hive command to initialize it.")
	case !s.HomePermOK:
		add("home_dir", SeverityError, "HIVE_HOME permissions are too broad ("+s.HomeDir+")", "Run chmod 0700 on HIVE_HOME.")
	default:
		add("home_dir", SeverityOK, "HIVE_HOME permissions are 0700 ("+s.HomeDir+")", "")
	}

	switch {
	case s.JournalErr != "":
		add("journal", SeverityError, "Journal verification failed: "+s.JournalErr, "Inspect transactions.jsonl before continuing.")
	case !s.JournalExists:
		add("journal", SeverityOK, "No journal yet (fresh store)", "")
	default:
		add("journal", SeverityOK, fmt.Sprintf("Journal healthy (%d bytes)", s.JournalBytes), "")
	}

	if !s.SettingsValid {
		msg := s.SettingsErr
		if msg == "" {
			msg = "invalid settings.json"
		}
		add("settings", SeverityError, "Settings file invalid: "+msg, "Fix or remove userdata/settings.json.")
	} else {
		add("settings", SeverityOK, "Settings file valid", "")
	}

	if !s.WebhookSecretsPermOK || !s.RemoteSecretsPermOK {
		add("secrets", SeverityError, "One or more secret files have permissions broader than 0600", "Run chmod 0600 on userdata/*_secrets.json.")
	} else {
		add("secrets", SeverityOK, "Secret file permissions are owner-only (0600)", "")
	}

	if len(s.InstalledCLIs) == 0 {
		add("providers", SeverityWarn, "No supported provider CLIs found on PATH", "Install at least one of: claude, codex, agy, pi.")
	} else {
		add("providers", SeverityOK, "Installed provider CLIs: "+strings.Join(s.InstalledCLIs, ", "), "")
	}

	if s.DaemonRunning {
		add("daemon", SeverityOK, fmt.Sprintf("Local daemon running (PID %d)", s.DaemonPID), "")
		if s.ServerVersion == "" {
			add("version_skew", SeverityWarn, "Server is too old to report its version (client "+s.ClientVersion+")", "Run 'hive serve stop' once it is idle; the current version starts on demand.")
		} else if skewed, advice := SkewAdvice(s.ClientVersion, s.ServerVersion); skewed {
			add("version_skew", SeverityWarn, advice, "Restart daemon via 'hive serve stop' or update the older binary.")
		} else {
			add("version_skew", SeverityOK, "Client and server versions match ("+s.ClientVersion+")", "")
		}
	} else {
		add("daemon", SeverityOK, "Local daemon is stopped (starts on demand)", "")
	}

	switch {
	case s.ServiceInstalled && s.ServiceRunning:
		add("service", SeverityOK, "Background OS service is installed and running", "")
	case s.ServiceInstalled:
		add("service", SeverityWarn, "Background OS service is installed but not running", "Run 'hive service restart' to start it.")
	default:
		add("service", SeverityOK, "Background OS service not installed (optional)", "")
	}

	rep := Report{OK: true, Checks: checks}
	for _, c := range checks {
		switch c.Severity {
		case SeverityWarn:
			rep.Warnings++
		case SeverityError:
			rep.Errors++
			rep.OK = false
		}
	}
	return rep
}

type Channel string

const (
	ChannelStable  Channel = "stable"
	ChannelNightly Channel = "nightly"
)

var ErrInvalidVersion = errors.New("invalid semantic version")

type Semver struct {
	Major      int
	Minor      int
	Patch      int
	Prerelease string
}

func (v Semver) String() string {
	base := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
	if v.Prerelease != "" {
		return base + "-" + v.Prerelease
	}
	return base
}

// ParseVersion parses a semantic version such as "0.1.0-dev" or "v1.2.3".
func ParseVersion(raw string) (Semver, error) {
	s := strings.TrimPrefix(strings.TrimSpace(raw), "v")
	if s == "" {
		return Semver{}, ErrInvalidVersion
	}
	core, pre, _ := strings.Cut(s, "-")
	parts := strings.Split(core, ".")
	if len(parts) != 3 {
		return Semver{}, fmt.Errorf("%w: %q", ErrInvalidVersion, raw)
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat, err3 := strconv.Atoi(parts[2])
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return Semver{}, fmt.Errorf("%w: %q", ErrInvalidVersion, raw)
	}
	return Semver{Major: maj, Minor: min, Patch: pat, Prerelease: pre}, nil
}

// CompareVersion compares a and b according to semver precedence (-1, 0, +1).
func CompareVersion(a, b Semver) int {
	for _, pair := range [][2]int{{a.Major, b.Major}, {a.Minor, b.Minor}, {a.Patch, b.Patch}} {
		if pair[0] < pair[1] {
			return -1
		}
		if pair[0] > pair[1] {
			return 1
		}
	}
	switch {
	case a.Prerelease == b.Prerelease:
		return 0
	case a.Prerelease == "":
		return 1 // release > prerelease
	case b.Prerelease == "":
		return -1
	case a.Prerelease < b.Prerelease:
		return -1
	default:
		return 1
	}
}

// SkewAdvice reports client/server version mismatches and advises which side
// to update (OPS-07).
func SkewAdvice(clientVer, serverVer string) (bool, string) {
	cv := strings.TrimSpace(clientVer)
	sv := strings.TrimSpace(serverVer)
	if cv == "" || sv == "" || cv == sv {
		return false, ""
	}
	a, errA := ParseVersion(cv)
	b, errB := ParseVersion(sv)
	if errA != nil || errB != nil {
		return true, fmt.Sprintf("Version mismatch: client %s != server %s (restart server or reinstall hive)", cv, sv)
	}
	switch CompareVersion(a, b) {
	case 1:
		return true, fmt.Sprintf("Server is older than client (server %s < client %s): update or restart the server", sv, cv)
	case -1:
		return true, fmt.Sprintf("Client is older than server (client %s < server %s): update the hive client binary", cv, sv)
	default:
		return false, ""
	}
}
