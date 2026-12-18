package main

import (
	"errors"
	"io/fs"
	"path/filepath"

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
