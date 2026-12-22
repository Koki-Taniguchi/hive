package sysservice

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/service"
)

func TestManagerInstallRestartStatusUninstall(t *testing.T) {
	ctx := context.Background()
	for _, goos := range []string{"darwin", "linux"} {
		t.Run(goos, func(t *testing.T) {
			uh := t.TempDir()
			home := filepath.Join(t.TempDir(), ".hive")
			if err := os.MkdirAll(home, 0700); err != nil {
				t.Fatal(err)
			}
			var cmds []string
			mgr := Manager{
				OS:          goos,
				UserHomeDir: uh,
				HomeDir:     home,
				UID:         501,
				Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
					line := name + " " + strings.Join(args, " ")
					cmds = append(cmds, line)
					if goos == "darwin" && len(args) > 0 && args[0] == "print" {
						return []byte("state = running\npid = 4242\n"), nil
					}
					if goos == "linux" && len(args) >= 2 && args[1] == "is-active" {
						return []byte("active\n"), nil
					}
					return []byte("ok\n"), nil
				},
			}
			cfg := service.Config{
				Executable:   "/usr/local/bin/hive",
				HomeDir:      home,
				RemoteListen: "127.0.0.1:8788",
			}
			unitPath, err := mgr.Install(ctx, cfg)
			if err != nil {
				t.Fatalf("Install(%s): %v", goos, err)
			}
			raw, err := os.ReadFile(unitPath)
			if err != nil || !strings.Contains(string(raw), "127.0.0.1:8788") {
				t.Fatalf("unit file invalid: err=%v content=%s", err, string(raw))
			}

			installed, running, _, _ := mgr.Status(ctx, "")
			if !installed || !running {
				t.Fatalf("expected installed=true running=true, got (%v, %v)", installed, running)
			}

			if err := mgr.Restart(ctx, ""); err != nil {
				t.Fatalf("Restart(%s): %v", goos, err)
			}

			if _, err := mgr.Protect(ctx, cfg, 1024, 2048); err != nil {
				t.Fatalf("Protect(%s): %v", goos, err)
			}
			raw, _ = os.ReadFile(unitPath)
			if !strings.Contains(string(raw), "2048MiB") {
				t.Fatalf("expected GOMEMLIMIT in protected unit: %s", string(raw))
			}

			if err := mgr.Uninstall(ctx, ""); err != nil {
				t.Fatalf("Uninstall(%s): %v", goos, err)
			}
			installed, _, _, _ = mgr.Status(ctx, "")
			if installed {
				t.Fatal("expected installed=false after Uninstall")
			}
		})
	}
}

func TestCollectDoctor(t *testing.T) {
	uh := t.TempDir()
	home := filepath.Join(t.TempDir(), ".hive")
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	mgr := Manager{
		OS:          "darwin",
		UserHomeDir: uh,
		HomeDir:     home,
		Run: func(context.Context, string, ...string) ([]byte, error) {
			return nil, os.ErrNotExist
		},
	}
	check := func(info *host.ServerInfo, name string) service.Check {
		t.Helper()
		for _, c := range CollectDoctor(t.Context(), home, "0.2.9", info, mgr).Checks {
			if c.Name == name {
				return c
			}
		}
		t.Fatalf("missing %s check", name)
		return service.Check{}
	}

	rep := CollectDoctor(t.Context(), home, "0.2.9", &host.ServerInfo{PID: 1234, Version: "0.2.9"}, mgr)
	if !rep.OK || rep.Errors != 0 {
		t.Fatalf("expected healthy doctor report: %+v", rep)
	}

	// The version comes from the server, never from this client.
	for version, want := range map[string]service.Severity{"0.2.9": service.SeverityOK, "0.2.7": service.SeverityWarn, "": service.SeverityWarn} {
		if c := check(&host.ServerInfo{PID: 1234, Version: version}, "version_skew"); c.Severity != want {
			t.Fatalf("server %q: %+v", version, c)
		}
	}

	// Diagnosing a fresh home must not create a journal.
	if c := check(nil, "journal"); c.Severity != service.SeverityOK || !strings.Contains(c.Summary, "No journal yet") {
		t.Fatalf("fresh journal: %+v", c)
	}
	path := filepath.Join(home, "transactions.jsonl")
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatalf("doctor created a journal: %v", err)
	}

	db, err := journal.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.RunWritable(t.Context(), func(w tx.WritableTx) error {
		return db.SaveMemory(t.Context(), w, domain.Memory{Project: "/p", Revision: 1})
	}); err != nil {
		t.Fatal(err)
	}
	if c := check(nil, "journal"); c.Severity != service.SeverityOK || !strings.Contains(c.Summary, "healthy") {
		t.Fatalf("existing journal: %+v", c)
	}

	if err := os.WriteFile(path, []byte("invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if c := check(nil, "journal"); c.Severity != service.SeverityError {
		t.Fatalf("corrupt journal: %+v", c)
	}

	// An unreadable location is not a fresh store.
	home = path
	if c := check(nil, "journal"); c.Severity != service.SeverityError {
		t.Fatalf("unreadable journal: %+v", c)
	}
}
