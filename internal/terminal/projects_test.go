package terminal

import (
	"errors"
	"testing"
)

const testProject = "/project"

type fixtureProjects struct{}

func (fixtureProjects) IsDir(path string) bool {
	switch path {
	case ".", "/link", testProject, "/unavailable":
		return true
	}
	return false
}

var errNoProject = errors.New("project unavailable")

func (fixtureProjects) Resolve(path string) (string, error) {
	switch path {
	case "", ".", "/link", testProject:
		return testProject, nil
	default:
		return "", errNoProject
	}
}

func TestDirectoryCannotBecomePromptAfterLookupFailure(t *testing.T) {
	projects := fixtureProjects{}
	for _, args := range [][]string{{"/unavailable"}, {"-C", "/unavailable", "work"}} {
		if _, err := parseLaunch(projects, args); !errors.Is(err, errNoProject) {
			t.Fatal(args, err)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"/link"}, ""},
		{[]string{"-p", "/link"}, "/link"},
		{[]string{"--continue", "/link"}, "/link"},
		{[]string{"-C", ".", "/link"}, "/link"},
		{[]string{"regular prompt"}, "regular prompt"},
	} {
		got, err := parseLaunch(projects, tc.args)
		if err != nil || got.dir != testProject || got.prompt != tc.want {
			t.Fatal(tc, got, err)
		}
	}
}
