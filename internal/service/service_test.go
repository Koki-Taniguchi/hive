package service

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestRenderLaunchdAndSystemdUnits(t *testing.T) {
	cfg := Config{
		Executable:    "/usr/local/bin/hive",
		HomeDir:       "/Users/tani/.hive",
		EnvFile:       "/Users/tani/.hive/service.env",
		RemoteListen:  "127.0.0.1:8788",
		WebhookListen: "127.0.0.1:8787",
		MemoryHighMB:  1024,
		MemoryMaxMB:   2048,
		ExtraEnv:      map[string]string{"HIVE_LOG": "info"},
	}
	plist, err := RenderLaunchdPlist(cfg)
	if err != nil {
		t.Fatalf("RenderLaunchdPlist: %v", err)
	}
	for _, want := range []string{
		"<string>com.hive.daemon</string>",
		"<string>/usr/local/bin/hive</string>",
		"<string>--remote-listen</string>",
		"<string>127.0.0.1:8788</string>",
		"<string>--webhook-listen</string>",
		"<key>HIVE_HOME</key>",
		"<key>HIVE_LOG</key>",
		"<key>KeepAlive</key>",
	} {
		if !strings.Contains(plist, want) {
			t.Errorf("plist missing %q:\n%s", want, plist)
		}
	}

	unit, err := RenderSystemdUnit(cfg)
	if err != nil {
		t.Fatalf("RenderSystemdUnit: %v", err)
	}
	for _, want := range []string{
		"ExecStart=/usr/local/bin/hive serve --remote-listen 127.0.0.1:8788 --webhook-listen 127.0.0.1:8787",
		"Environment=HIVE_HOME=/Users/tani/.hive",
		"Environment=HIVE_LOG=info",
		"EnvironmentFile=-/Users/tani/.hive/service.env",
		"MemoryHigh=1024M",
		"MemoryMax=2048M",
	} {
		if !strings.Contains(unit, want) {
			t.Errorf("systemd unit missing %q:\n%s", want, unit)
		}
	}

	// Spaces in executable path are quoted cleanly in systemd unit.
	cfgSpace := Config{Executable: "/opt/my hive/hive", HomeDir: "/home/u/.hive"}
	unitSpace, err := RenderSystemdUnit(cfgSpace)
	if err != nil || !strings.Contains(unitSpace, `ExecStart="/opt/my hive/hive" serve`) {
		t.Fatalf("expected quoted ExecStart, got err=%v unit=\n%s", err, unitSpace)
	}

	badConfigs := []Config{
		{HomeDir: "/h"},
		{Executable: "/bin/hive"},
		{Executable: "/bin/hive\nrm", HomeDir: "/h"},
		{Executable: "/bin/hive", HomeDir: "/h", MemoryHighMB: -1},
		{Executable: "/bin/hive", HomeDir: "/h", MemoryHighMB: 2048, MemoryMaxMB: 1024},
		{Executable: "/bin/hive", HomeDir: "/h", ExtraEnv: map[string]string{"1BAD": "x"}},
		{Executable: "/bin/hive", HomeDir: "/h", ExtraEnv: map[string]string{"OK": "a\nb"}},
	}
	for i, bc := range badConfigs {
		if _, err := RenderLaunchdPlist(bc); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("bad config %d launchd: got %v, want ErrInvalidConfig", i, err)
		}
		if _, err := RenderSystemdUnit(bc); !errors.Is(err, ErrInvalidConfig) {
			t.Errorf("bad config %d systemd: got %v, want ErrInvalidConfig", i, err)
		}
	}
}

func TestEnvFileRenderAndParse(t *testing.T) {
	raw, err := RenderEnvFile(map[string]string{"A_KEY": "1", "B_KEY": "two"})
	if err != nil {
		t.Fatalf("RenderEnvFile: %v", err)
	}
	parsed, err := ParseEnvFile(raw + "\n# comment\n\nC_3=three\n")
	if err != nil || parsed["A_KEY"] != "1" || parsed["B_KEY"] != "two" || parsed["C_3"] != "three" {
		t.Fatalf("ParseEnvFile unexpected: %#v err=%v", parsed, err)
	}
	if _, err := RenderEnvFile(map[string]string{"": "x"}); !errors.Is(err, ErrInvalidEnv) {
		t.Fatalf("expected ErrInvalidEnv for empty key, got %v", err)
	}
	if _, err := ParseEnvFile("NO_EQUALS"); !errors.Is(err, ErrInvalidEnv) {
		t.Fatalf("expected ErrInvalidEnv for missing '=', got %v", err)
	}
	if _, err := ParseEnvFile("BAD-KEY=1"); !errors.Is(err, ErrInvalidEnv) {
		t.Fatalf("expected ErrInvalidEnv for bad key, got %v", err)
	}
}

func TestDoctorAndVersionSkew(t *testing.T) {
	healthy := EvaluateDoctor(Snapshot{
		HomeDir:              "/h",
		HomeExists:           true,
		HomePermOK:           true,
		JournalExists:        true,
		JournalBytes:         4096,
		SettingsValid:        true,
		DaemonRunning:        true,
		DaemonPID:            99,
		ClientVersion:        "0.2.0",
		ServerVersion:        "0.2.0",
		InstalledCLIs:        []string{"claude", "codex"},
		ServiceInstalled:     true,
		ServiceRunning:       true,
		WebhookSecretsPermOK: true,
		RemoteSecretsPermOK:  true,
	})
	if !healthy.OK || healthy.Errors != 0 || healthy.Warnings != 0 {
		t.Fatalf("expected healthy report: %+v", healthy)
	}

	broken := EvaluateDoctor(Snapshot{
		HomeDir:              "/h",
		HomeExists:           true,
		HomePermOK:           false,
		JournalErr:           "invalid journal record",
		SettingsValid:        false,
		DaemonRunning:        true,
		DaemonPID:            100,
		ClientVersion:        "0.3.0",
		ServerVersion:        "0.2.0",
		ServiceInstalled:     true,
		ServiceRunning:       false,
		WebhookSecretsPermOK: false,
		RemoteSecretsPermOK:  true,
	})
	if broken.OK || broken.Errors != 4 || broken.Warnings != 3 {
		t.Fatalf("unexpected broken report: %+v", broken)
	}

	// Servers released before version reporting are older than this client.
	silent := EvaluateDoctor(Snapshot{DaemonRunning: true, ClientVersion: "0.3.0"})
	if !slices.ContainsFunc(silent.Checks, func(c Check) bool {
		return c.Name == "version_skew" && c.Severity == SeverityWarn && strings.Contains(c.Summary, "0.3.0")
	}) {
		t.Fatalf("missing version was not reported: %+v", silent)
	}

	fresh := EvaluateDoctor(Snapshot{
		HomeDir:              "/h",
		HomeExists:           false,
		SettingsValid:        true,
		WebhookSecretsPermOK: true,
		RemoteSecretsPermOK:  true,
	})
	if !fresh.OK || fresh.Warnings != 2 {
		t.Fatalf("unexpected fresh report: %+v", fresh)
	}

	// Semver and SkewAdvice tests.
	v1, err := ParseVersion("v1.2.3")
	if err != nil || v1.String() != "1.2.3" {
		t.Fatalf("ParseVersion v1.2.3: %v %v", v1, err)
	}
	vPre, err := ParseVersion("1.2.3-dev")
	if err != nil || vPre.String() != "1.2.3-dev" {
		t.Fatalf("ParseVersion prerelease: %v %v", vPre, err)
	}
	if CompareVersion(v1, vPre) != 1 || CompareVersion(vPre, v1) != -1 || CompareVersion(v1, v1) != 0 {
		t.Fatal("unexpected prerelease comparison")
	}
	vBeta, _ := ParseVersion("1.2.3-beta")
	if CompareVersion(vBeta, vPre) != -1 || CompareVersion(vPre, vBeta) != 1 {
		t.Fatal("unexpected lexical prerelease comparison")
	}
	for _, bad := range []string{"", "1.2", "a.b.c", "-1.0.0"} {
		if _, err := ParseVersion(bad); !errors.Is(err, ErrInvalidVersion) {
			t.Errorf("ParseVersion(%q) = %v, want ErrInvalidVersion", bad, err)
		}
	}
	if skewed, msg := SkewAdvice("0.2.0", "0.3.0"); !skewed || !strings.Contains(msg, "Client is older") {
		t.Fatalf("expected client older skew, got (%v, %q)", skewed, msg)
	}
	if skewed, msg := SkewAdvice("dev-a", "dev-b"); !skewed || !strings.Contains(msg, "Version mismatch") {
		t.Fatalf("expected unparseable mismatch, got (%v, %q)", skewed, msg)
	}
	if skewed, _ := SkewAdvice("v0.2.0", "0.2.0"); skewed {
		t.Fatal("expected v0.2.0 and 0.2.0 to match")
	}
}
