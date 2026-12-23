package main

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/infra/private"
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
