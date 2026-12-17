// Package gitlab reads daily merge request stats through GitLab's GraphQL API.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Durden-T/feishutune/internal/bio"
)

const maxPages = 5

const query = `query DayStats($since: Time!, $after: String) {
  currentUser {
    opened: authoredMergeRequests(createdAfter: $since, first: 100, after: $after) {
      count
      pageInfo { hasNextPage endCursor }
      nodes { diffStatsSummary { additions deletions } }
    }
    merged: authoredMergeRequests(state: merged, mergedAfter: $since) { count }
  }
}`

// ErrTokenInvalid indicates GitLab rejected the token.
var ErrTokenInvalid = errors.New("gitlab: token invalid; run `feishutune gitlab-login` or update GITLAB_TOKEN")

// Client reads GitLab stats for one authenticated user.
type Client struct {
	endpoint string
	token    string
	http     *http.Client
}

// New returns a client using the given GitLab instance URL and personal token.
func New(baseURL, token string) *Client {
	return &Client{
		endpoint: strings.TrimRight(baseURL, "/") + "/api/graphql",
		token:    token,
		http:     &http.Client{Timeout: 10 * time.Second},
	}
}

type request struct {
	Query     string    `json:"query"`
	Variables variables `json:"variables"`
}

type variables struct {
	Since string `json:"since"`
	After string `json:"after,omitempty"`
}

type response struct {
	Data struct {
		CurrentUser *userStats
	}
	Errors []struct{ Message string }
}

type userStats struct {
	Opened struct {
		Count    *int
		PageInfo *struct {
			HasNextPage bool
			EndCursor   string
		}
		Nodes []struct {
			DiffStatsSummary *struct{ Additions, Deletions int }
		}
	}
	Merged struct{ Count *int }
}

// DayStats returns authored MR counts since the given time, with line totals
// summed over the MRs opened in that window, whatever their state now.
func (c *Client) DayStats(ctx context.Context, since time.Time) (bio.DayStats, error) {
	vars := variables{Since: since.Format(time.RFC3339)}
	var stats bio.DayStats
	for page := range maxPages {
		data, err := c.fetch(ctx, vars)
		if err != nil {
			return bio.DayStats{}, err
		}
		if page == 0 {
			stats.Merged, stats.Opened = *data.Merged.Count, *data.Opened.Count
		}
		for _, node := range data.Opened.Nodes {
			if diff := node.DiffStatsSummary; diff != nil {
				stats.Added += diff.Additions
				stats.Deleted += diff.Deletions
			}
		}
		if !data.Opened.PageInfo.HasNextPage {
			return stats, nil
		}
		cursor := data.Opened.PageInfo.EndCursor
		if cursor == "" || cursor == vars.After {
			return bio.DayStats{}, errors.New("gitlab: missing or repeated pagination cursor")
		}
		vars.After = cursor
	}
	return bio.DayStats{}, fmt.Errorf("gitlab: daily stats exceed %d pages", maxPages)
}

func (c *Client) fetch(ctx context.Context, vars variables) (*userStats, error) {
	body, err := json.Marshal(request{Query: query, Variables: vars})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return nil, ErrTokenInvalid
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("gitlab: GraphQL HTTP %d", resp.StatusCode)
	}
	var r response
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return nil, fmt.Errorf("gitlab: decode GraphQL response: %w", err)
	}
	if len(r.Errors) != 0 {
		messages := make([]string, 0, len(r.Errors))
		for _, err := range r.Errors {
			messages = append(messages, err.Message)
		}
		return nil, fmt.Errorf("gitlab: GraphQL: %s", strings.Join(messages, ", "))
	}
	data := r.Data.CurrentUser
	if data == nil || data.Merged.Count == nil || data.Opened.Count == nil || data.Opened.PageInfo == nil || data.Opened.Nodes == nil {
		return nil, errors.New("gitlab: incomplete GraphQL stats response")
	}
	return data, nil
}
