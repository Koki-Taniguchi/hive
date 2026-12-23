package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/host"
	"github.com/Koki-Taniguchi/hive/internal/infra/localmt"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/terminal"
	"github.com/Koki-Taniguchi/hive/internal/usecase"
)

// One immutable snapshot per request. A failed decode must not apply an
// already-decoded prefix of the document. Never include raw values in errors.
func readSettings(home string) (domain.Settings, error) {
	dir := filepath.Join(home, "userdata")
	var v domain.Settings
	err := (private.Store{Dir: dir}).Read("settings.json", &v)
	if errors.Is(err, fs.ErrNotExist) {
		return domain.Settings{}, nil
	}
	if err != nil || v.Validate() != nil {
		return domain.Settings{}, domain.ErrSettings
	}
	return v, nil
}

// saveTeamRole persists a single role assignment into userdata/settings.json
// under an exclusive file lock while preserving every other user preference.
func saveTeamRole(ctx context.Context, home, roleID string, spec *domain.MemberSpec) error {
	dir := filepath.Join(home, "userdata")
	return (private.Store{Dir: dir}).Locked(ctx, "settings.json", func(doc private.Document) error {
		var v domain.Settings
		if err := doc.Read(&v); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if spec == nil {
			if roleID == "" {
				v.Defaults.Team.Roles = nil
			} else {
				delete(v.Defaults.Team.Roles, roleID)
			}
		} else {
			if v.Defaults.Team.Roles == nil {
				v.Defaults.Team.Roles = make(map[string]domain.RoleSpec)
			}
			role := v.Defaults.Team.Roles[roleID]
			role.ID = roleID
			role.Primary = *spec
			if !role.Valid() {
				return domain.ErrSettings
			}
			v.Defaults.Team.Roles[roleID] = role
		}
		if err := v.Validate(); err != nil {
			return err
		}
		return doc.Write(v)
	})
}

// checkLanguageServer refuses the language field while an older server runs.
// That server would reject the whole file and so ignore every preference. A
// client with HIVE_NO_SERVER=1 has not contacted it.
func checkLanguageServer(ctx context.Context, home string, connect func(string) (host.Executor, error)) error {
	server, err := connect(home)
	if server == nil || err != nil {
		return err
	}
	probe, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := terminal.CanTranslate(probe, server, host.Translate); fatalEndpointError(err) {
		return err
	}
	return nil // it can translate, or nothing is listening
}

// saveLanguage persists the default reasoning translation language into
// userdata/settings.json under an exclusive file lock while preserving every
// other user preference. Passing "none" or "" clears Defaults.Language.
func saveLanguage(ctx context.Context, home, code string) error {
	code = strings.ToLower(strings.TrimSpace(code))
	switch code {
	case "", "none":
		code = ""
	default:
		lang, ok := domain.LanguageByCode(code)
		if !ok {
			return domain.ErrSettings
		}
		code = lang.Code
	}
	dir := filepath.Join(home, "userdata")
	return (private.Store{Dir: dir}).Locked(ctx, "settings.json", func(doc private.Document) error {
		var v domain.Settings
		if err := doc.Read(&v); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		v.Defaults.Language = code
		if err := v.Validate(); err != nil {
			return err
		}
		return doc.Write(v)
	})
}

// The local model has its own file because older versions reject settings.json
// over an unknown field.
const translatorFile = "translator.json"

// readTranslator returns an empty Config unless the user chose a local model.
func readTranslator(home string) (localmt.Config, error) {
	var v localmt.Config
	err := (private.Store{Dir: filepath.Join(home, "userdata")}).Read(translatorFile, &v)
	if errors.Is(err, fs.ErrNotExist) {
		return localmt.Config{}, nil
	}
	if err != nil || v.Model == "" {
		return localmt.Config{}, errors.New("invalid userdata/" + translatorFile)
	}
	return v, nil
}

// saveTranslator tests the model before choosing it. An empty path returns to
// the "fast" role.
func saveTranslator(ctx context.Context, home, model string) (string, error) {
	var v localmt.Config
	if model != "" {
		if rest, ok := strings.CutPrefix(model, "~/"); ok {
			user, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			model = filepath.Join(user, rest)
		}
		var err error
		if v.Model, err = filepath.Abs(model); err != nil {
			return "", err
		}
		if info, err := os.Stat(v.Model); err != nil {
			return "", err
		} else if !info.Mode().IsRegular() {
			return "", errors.New("not a model file")
		}
		if v.Server, err = exec.LookPath("llama-server"); err != nil {
			return "", errors.New("llama-server not found; install llama.cpp (brew install llama.cpp)")
		}
		if v.Server, err = filepath.Abs(v.Server); err != nil {
			return "", err
		}
		test := &localmt.Translator{Dir: home}
		defer test.Close()
		limited, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if text, err := test.Translate(limited, v, "ja", "The tests pass."); err != nil {
			return "", err
		} else if ja, _ := domain.LanguageByCode("ja"); !strings.Contains(text, "テスト") || !ja.Wrote(text) {
			return "", errors.New("the model did not translate a test sentence; use a PLaMo 3 Translate model")
		}
	}
	store := private.Store{Dir: filepath.Join(home, "userdata")}
	return v.Model, store.Locked(ctx, translatorFile, func(doc private.Document) error {
		if v.Model == "" {
			return doc.Remove()
		}
		return doc.Write(v)
	})
}

func localTranslate(home string) func(ctx context.Context, language, text string) (model, reply string, err error) {
	translator := &localmt.Translator{Dir: home}
	return func(ctx context.Context, language, text string) (string, string, error) {
		cfg, err := readTranslator(home)
		if err != nil {
			return "", "", err
		}
		if cfg.Model == "" {
			return "", "", usecase.ErrNoLocalModel
		}
		reply, err := translator.Translate(ctx, cfg, language, text)
		return filepath.Base(cfg.Model), reply, err
	}
}
