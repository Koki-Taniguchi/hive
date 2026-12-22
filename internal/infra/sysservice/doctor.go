package sysservice

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/domain/tx"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/journal"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/service"
)

// CollectDoctor inspects local HIVE_HOME state, permissions, journal health,
// settings, provider CLIs, daemon status, and OS service installation (OPS-03).
func CollectDoctor(ctx context.Context, homeDir, clientVersion string, serverInfo *host.ServerInfo, mgr Manager) service.Report {
	snap := service.Snapshot{
		HomeDir:              homeDir,
		ClientVersion:        clientVersion,
		SettingsValid:        true,
		WebhookSecretsPermOK: true,
		RemoteSecretsPermOK:  true,
	}

	if st, err := os.Lstat(homeDir); err == nil && st.IsDir() {
		snap.HomeExists = true
		snap.HomePermOK = st.Mode().Perm()&0077 == 0
	}

	if st, err := os.Lstat(filepath.Join(homeDir, "transactions.jsonl")); err == nil {
		snap.JournalExists = true
		snap.JournalBytes = st.Size()
		if err := verifyJournal(ctx, homeDir); err != nil {
			snap.JournalErr = err.Error()
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		snap.JournalErr = err.Error()
	}

	var settings domain.Settings
	err := (private.Store{Dir: filepath.Join(homeDir, "userdata")}).Read("settings.json", &settings)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		snap.SettingsValid = false
		snap.SettingsErr = err.Error()
	} else if err == nil {
		if valErr := settings.Validate(); valErr != nil {
			snap.SettingsValid = false
			snap.SettingsErr = valErr.Error()
		}
	}

	snap.WebhookSecretsPermOK = secretFilePermOK(filepath.Join(homeDir, "userdata", "webhook_secrets.json"))
	snap.RemoteSecretsPermOK = secretFilePermOK(filepath.Join(homeDir, "userdata", "remote_secrets.json"))

	for _, bin := range []string{"claude", "codex", "agy", "pi"} {
		if _, err := exec.LookPath(bin); err == nil {
			snap.InstalledCLIs = append(snap.InstalledCLIs, bin)
		}
	}

	if serverInfo != nil && serverInfo.PID > 0 {
		snap.DaemonRunning = true
		snap.DaemonPID = serverInfo.PID
		snap.ServerVersion = serverInfo.Version
	}

	if mgr.HomeDir == "" {
		mgr.HomeDir = homeDir
	}
	installed, running, _, _ := mgr.Status(ctx, service.DefaultLaunchdLabel)
	snap.ServiceInstalled = installed
	snap.ServiceRunning = running

	return service.EvaluateDoctor(snap)
}

// verifyJournal replays every record, which checks its checksum chain.
func verifyJournal(ctx context.Context, homeDir string) error {
	db, err := journal.Open(homeDir)
	if err != nil {
		return err
	}
	defer db.Close()
	return db.RunReadOnly(ctx, func(tx.ReadOnlyTx) error { return nil })
}

func secretFilePermOK(path string) bool {
	st, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil || !st.Mode().IsRegular() {
		return false
	}
	return st.Mode().Perm()&0077 == 0
}
