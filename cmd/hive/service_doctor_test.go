package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Koki-Taniguchi/hive/internal/infra/sysservice"
	"github.com/Koki-Taniguchi/hive/internal/service"
)

func TestManageServiceAndDoctorCLI(t *testing.T) {
	ctx := context.Background()
	uh := t.TempDir()
	home := filepath.Join(t.TempDir(), ".hive")
	if err := os.MkdirAll(filepath.Join(home, "userdata"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	mgr := sysservice.Manager{
		OS:          "darwin",
		UserHomeDir: uh,
		HomeDir:     home,
		UID:         501,
		Run: func(_ context.Context, _ string, args ...string) ([]byte, error) {
			if len(args) > 0 && args[0] == "print" {
				return []byte("state = running\npid = 999\n"), nil
			}
			return []byte("ok\n"), nil
		},
	}

	var out bytes.Buffer
	if err := manageService(ctx, home, []string{"install", "--remote-listen", "127.0.0.1:8788"}, mgr, &out); err != nil {
		t.Fatalf("install: %v", err)
	}
	if !strings.Contains(out.String(), "Installed background service") {
		t.Fatalf("unexpected install output: %q", out.String())
	}

	out.Reset()
	if err := manageService(ctx, home, []string{"status"}, mgr, &out); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), "running") {
		t.Fatalf("expected running status: %q", out.String())
	}

	out.Reset()
	if err := manageService(ctx, home, []string{"protect", "--mem-high-mb", "1024", "--mem-max-mb", "2048"}, mgr, &out); err != nil {
		t.Fatalf("protect: %v", err)
	}

	out.Reset()
	if err := manageService(ctx, home, []string{"restart"}, mgr, &out); err != nil {
		t.Fatalf("restart: %v", err)
	}

	out.Reset()
	if err := runDoctor(ctx, home, []string{"--json"}, nil, mgr, &out); err != nil {
		t.Fatalf("doctor json: %v", err)
	}
	var rep service.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil || !rep.OK {
		t.Fatalf("invalid doctor json: err=%v rep=%+v", err, rep)
	}

	out.Reset()
	if err := manageService(ctx, home, []string{"uninstall"}, mgr, &out); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
}
