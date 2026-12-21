package scm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/Koki-Taniguchi/hive/internal/prwatch"
)

// gh pr view exposes review summaries, but not inline review threads or the
// merge queue entry. Never combine comments from one head with checks from another.
const reviewQuery = `query($owner:String!, $repo:String!, $number:Int!, $after:String) {
  repository(owner:$owner,name:$repo) { pullRequest(number:$number) {
    headRefOid
    mergeQueueEntry { state }
    reviewThreads(first:100,after:$after) {
      pageInfo { hasNextPage endCursor }
      nodes {
        isResolved isOutdated path line
        comments(last:10) { nodes { id author { login } body createdAt } }
      }
    }
  } }
}`

type reviewPage struct {
	Data struct {
		Repository struct {
			PullRequest struct {
				HeadRefOid      string
				MergeQueueEntry *struct{ State string }
				ReviewThreads   struct {
					PageInfo struct {
						HasNextPage bool
						EndCursor   string
					}
					Nodes []struct {
						IsResolved, IsOutdated bool
						Path                   string
						Line                   int
						Comments               struct {
							Nodes []struct {
								ID, Body  string
								CreatedAt time.Time
								Author    struct{ Login string }
							}
						}
					}
				}
			}
		}
	}
	Errors []json.RawMessage
}

func (g GitHub) reviewThreads(ctx context.Context, dir string, s *prwatch.Snapshot) error {
	ref := s.Ref
	args := []string{"api", "graphql", "-f", "query=" + reviewQuery, "-f", "owner=" + ref.Owner, "-f", "repo=" + ref.Repo, "-F", "number=" + strconv.Itoa(ref.Number)}
	if ref.Host != "" && ref.Host != "github.com" {
		args = append(args, "--hostname", ref.Host)
	}
	var cursor string
	for range 10 {
		query := args
		if cursor != "" {
			query = append(query, "-f", "after="+cursor)
		}
		raw, err := g.run(ctx, dir, "gh", query...)
		if err != nil {
			return err
		}
		var response reviewPage
		if err := json.Unmarshal(raw, &response); err != nil {
			return err
		}
		pr := response.Data.Repository.PullRequest
		if len(response.Errors) > 0 || pr.HeadRefOid == "" {
			return errors.New("incomplete GitHub review data")
		}
		if pr.HeadRefOid != s.HeadSHA {
			return prwatch.ErrHeadMoved
		}
		if pr.MergeQueueEntry != nil {
			s.MergeQueue = prwatch.MergeQueueQueued
		}
		for _, thread := range pr.ReviewThreads.Nodes {
			if thread.IsResolved || thread.IsOutdated {
				continue
			}
			location := thread.Path
			if thread.Line > 0 {
				location += fmt.Sprintf(":%d", thread.Line)
			}
			for _, c := range thread.Comments.Nodes {
				if c.ID == "" || c.Body == "" {
					continue
				}
				s.Comments = append(s.Comments, prwatch.Comment{
					ID: "inline:" + c.ID, Author: c.Author.Login, Body: location + " " + c.Body,
					CreatedAt: c.CreatedAt, IsReview: true, Inline: true, ReviewState: "COMMENTED",
				})
			}
		}
		info := pr.ReviewThreads.PageInfo
		if !info.HasNextPage {
			return nil
		}
		if info.EndCursor == "" || info.EndCursor == cursor {
			break
		}
		cursor = info.EndCursor
	}
	return errors.New("incomplete PR review pagination")
}
