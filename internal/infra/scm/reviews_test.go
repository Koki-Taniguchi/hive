package scm

import (
	"context"
	"errors"
	"fmt"
	"github.com/Koki-Taniguchi/hive/internal/prwatch"
	"slices"
	"strings"
	"testing"
)

func TestGitHubReviewPages(t *testing.T) {
	ref, _ := prwatch.ParsePRURL("https://github.com/acme/hive/pull/42")
	for _, tc := range []string{"ok", "stale", "denied", "truncated", "partial"} {
		t.Run(tc, func(t *testing.T) {
			pages := 0
			g := GitHub{Run: func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
				if name != "gh" {
					t.Fatal(name)
				}
				if args[0] == "pr" {
					if strings.Contains(strings.Join(args, " "), "mergeQueueEntry") {
						t.Fatal("unsupported gh field")
					}
					return []byte("{\"state\":\"OPEN\",\"headRefOid\":\"a\",\"reviewDecision\":\"CHANGES_REQUESTED\"}"), nil
				}
				if !slices.Contains(args, "graphql") || !slices.Contains(args, "number=42") {
					t.Fatal(args)
				}
				pages++
				if pages == 1 {
					switch tc {
					case "stale":
						return []byte("{\"data\":{\"repository\":{\"pullRequest\":{\"headRefOid\":\"other\"}}}}"), nil
					case "denied":
						return nil, errors.New("denied")
					case "truncated":
						return []byte("{"), nil
					case "partial":
						return []byte("{\"errors\":[{}]}"), nil
					}
				} else if !slices.Contains(args, "after=more") {
					t.Fatal(args)
				}
				return []byte(fmt.Sprintf(`{
                  "data":{"repository":{"pullRequest":{
                    "headRefOid":"a","mergeQueueEntry":{"state":"QUEUED"},
                    "reviewThreads":{"pageInfo":{"hasNextPage":%t,"endCursor":"more"},"nodes":[
                      {"isResolved":true,"comments":{"nodes":[{"id":"resolved","body":"skip"}]}},
                      {"isOutdated":true,"comments":{"nodes":[{"id":"old","body":"skip"}]}},
                      {"path":"main.go","line":%d,"comments":{"nodes":[{"id":"%d","author":{"login":"bob"},"body":"bounds"}]}}
                    ]}
                  }}}
                }`, pages < 2, pages, pages)), nil
			}}
			snap, err := g.FetchSnapshot(t.Context(), "/repo", ref)
			if tc == "stale" {
				if !errors.Is(err, prwatch.ErrHeadMoved) {
					t.Fatal(err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc != "ok" {
				if !snap.Incomplete {
					t.Fatal(snap)
				}
				return
			}
			if len(snap.Comments) != 2 || snap.Comments[1].Body != "main.go:2 bounds" || !snap.Comments[0].Inline || snap.ReviewDecision != "CHANGES_REQUESTED" || snap.MergeQueue != prwatch.MergeQueueQueued || snap.Incomplete {
				t.Fatal(snap)
			}
		})
	}
}

func TestCheckoutHead(t *testing.T) {
	for _, branch := range []string{"topic", "HEAD", ""} {
		g := GitHub{Run: func(_ context.Context, dir, name string, args ...string) ([]byte, error) {
			if name != "git" || dir != "/repo" || args[0] != "rev-parse" {
				t.Fatal(dir, name, args)
			}
			if args[1] == "--abbrev-ref" {
				return []byte(branch + "\n"), nil
			}
			return []byte("abc\n"), nil
		}}
		b, h, err := g.CheckoutHead(t.Context(), "/repo")
		if branch == "topic" {
			if b != "topic" || h != "abc" || err != nil {
				t.Fatal(b, h, err)
			}
		} else if err == nil {
			t.Fatal("accepted", branch)
		}
	}
}
