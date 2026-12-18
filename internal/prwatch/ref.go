// Package prwatch decides when a watched pull request wakes its thread
// (SCM-11) and guards merges against a moved head (SCM-10). Text from the
// pull request host is untrusted (NFR-08). The server owns polling, host
// access and persistence.
package prwatch

import (
	"errors"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

var ErrPRURL = errors.New("use a pull request URL such as https://github.com/OWNER/REPO/pull/123")

// PRRef identifies a pull request (SCM-09). GitLab nests groups, so Owner
// may contain slashes.
type PRRef struct {
	Host   string
	Owner  string
	Repo   string
	Number int
	URL    string
}

// Key is case-insensitive because the supported hosts route paths that way.
func (r PRRef) Key() string {
	return strings.ToLower(r.Host + "/" + r.Owner + "/" + r.Repo + "#" + strconv.Itoa(r.Number))
}

// ParsePRURL accepts the web URL of a pull request on any host that uses one
// of these layouts, so self-hosted instances work too. Trailing tabs such as
// /files, the query, the fragment and user info are dropped from URL.
//
//	GitHub:          OWNER/REPO/pull/N
//	Forgejo, Gitea:  OWNER/REPO/pulls/N
//	Bitbucket:       WORKSPACE/REPO/pull-requests/N
//	GitLab:          GROUP[/SUBGROUP...]/PROJECT/-/merge_requests/N
func ParsePRURL(raw string) (PRRef, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return PRRef{}, ErrPRURL
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	owner, repo, at, ok := layout(parts)
	if !ok || slices.Contains(parts[:at], "") {
		return PRRef{}, ErrPRURL
	}
	n, err := strconv.Atoi(parts[at])
	if err != nil || n <= 0 || parts[at][0] == '+' {
		return PRRef{}, ErrPRURL
	}
	host := strings.ToLower(u.Host)
	// URL.String adds the leading slash after a host.
	canonical := url.URL{Scheme: u.Scheme, Host: host, Path: strings.Join(parts[:at], "/") + "/" + strconv.Itoa(n)}
	return PRRef{Host: host, Owner: owner, Repo: repo, Number: n, URL: canonical.String()}, nil
}

// layout returns the owner, the repository and the index of the number.
func layout(parts []string) (owner, repo string, at int, ok bool) {
	if i := slices.Index(parts, "-"); i >= 2 && i+2 < len(parts) && parts[i+1] == "merge_requests" {
		return strings.Join(parts[:i-1], "/"), parts[i-1], i + 2, true
	}
	if len(parts) >= 4 && slices.Contains([]string{"pull", "pulls", "pull-requests"}, parts[2]) {
		return parts[0], parts[1], 3, true
	}
	return
}
