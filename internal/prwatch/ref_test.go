package prwatch

import "testing"

func TestParsePRURL(t *testing.T) {
	cases := map[string]PRRef{
		"https://github.com/Owner/Repo/pull/12":                    {"github.com", "Owner", "Repo", 12, "https://github.com/Owner/Repo/pull/12"},
		" https://user:pw@GitHub.com/o/r/pull/7/files?w=1#diff \n": {"github.com", "o", "r", 7, "https://github.com/o/r/pull/7"},
		"https://gitlab.com/g/sub/proj/-/merge_requests/3/diffs":   {"gitlab.com", "g/sub", "proj", 3, "https://gitlab.com/g/sub/proj/-/merge_requests/3"},
		"https://gitlab.example.com/g/proj/-/merge_requests/9":     {"gitlab.example.com", "g", "proj", 9, "https://gitlab.example.com/g/proj/-/merge_requests/9"},
		"https://codeberg.org/forgejo/forgejo/pulls/4":             {"codeberg.org", "forgejo", "forgejo", 4, "https://codeberg.org/forgejo/forgejo/pulls/4"},
		"http://gitea.local:3000/o/r/pulls/05/":                    {"gitea.local:3000", "o", "r", 5, "http://gitea.local:3000/o/r/pulls/5"},
		"https://bitbucket.org/ws/repo/pull-requests/8/overview":   {"bitbucket.org", "ws", "repo", 8, "https://bitbucket.org/ws/repo/pull-requests/8"},
		"https://github.com/o/my%20repo/pull/1":                    {"github.com", "o", "my repo", 1, "https://github.com/o/my%20repo/pull/1"},
	}
	for raw, want := range cases {
		if got, err := ParsePRURL(raw); err != nil || got != want {
			t.Errorf("%q: %+v %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		"",
		"github.com/o/r/pull/1",
		"ftp://github.com/o/r/pull/1",
		"https:///o/r/pull/1",
		"https://github.com/%zz/r/pull/1",
		"https://github.com/o/r/issues/1",
		"https://github.com/123",
		"https://github.com/o/r/pull",
		"https://github.com/o/r/pull/abc",
		"https://github.com/o/r/pull/0",
		"https://github.com/o/r/pull/-1",
		"https://github.com/o/r/pull/+1",
		"https://github.com/o/r/pull/99999999999999999999",
		"https://github.com//r/pull/1",
		"https://github.com/o/r/pull//1",
		"https://gitlab.com/proj/-/merge_requests/1",
		"https://gitlab.com/g/proj/-/merge_requests",
		"https://gitlab.com/g/proj/-/issues/1",
		"https://gitlab.com/g//proj/-/merge_requests/1",
	} {
		if got, err := ParsePRURL(raw); err != ErrPRURL || got != (PRRef{}) {
			t.Errorf("%q: %+v %v", raw, got, err)
		}
	}
}

func TestKeyIgnoresCase(t *testing.T) {
	a := PRRef{Host: "GitHub.com", Owner: "Owner", Repo: "Repo", Number: 12}
	b := PRRef{Host: "github.com", Owner: "owner", Repo: "repo", Number: 12, URL: "https://github.com/owner/repo/pull/12"}
	if a.Key() != "github.com/owner/repo#12" || a.Key() != b.Key() {
		t.Error(a.Key(), b.Key())
	}
	if (PRRef{Host: "h", Owner: "g/sub", Repo: "p", Number: 3}).Key() != "h/g/sub/p#3" {
		t.Error("GitLab group")
	}
}
