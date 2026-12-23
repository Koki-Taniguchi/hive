package skillsfs

import (
	"context"
	"errors"
	"io/fs"

	"github.com/Koki-Taniguchi/hive/internal/infra/private"
	"github.com/Koki-Taniguchi/hive/internal/skills"
)

const choicesFile = "skills.json"

func readChoices(read func(any) error) (skills.Choices, error) {
	var c skills.Choices
	if err := read(&c); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return skills.Choices{}, err
	}
	return c, nil
}

// LoadChoices reads which skills the user turned off in the hive home.
func LoadChoices(home string) (skills.Choices, error) {
	return readChoices(func(v any) error { return (private.Store{Dir: home}).Read(choicesFile, v) })
}

// Choose turns a skill on or off, for all projects when project is empty.
func Choose(ctx context.Context, home, project, name string, on bool) error {
	return (private.Store{Dir: home}).Locked(ctx, choicesFile, func(d private.Document) error {
		c, err := readChoices(d.Read)
		if err != nil {
			return err
		}
		if err := c.Set(project, name, on); err != nil {
			return err
		}
		return d.Write(c)
	})
}
