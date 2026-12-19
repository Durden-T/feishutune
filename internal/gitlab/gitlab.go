// Package gitlab reads daily merge request counts and pushed commit line totals.
package gitlab

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/Durden-T/feishutune/internal/bio"
)

const (
	maxPages = 5
	pageSize = 100
)

const query = `query DayStats($since: Time!) {
  currentUser {
    opened: authoredMergeRequests(createdAfter: $since) { count }
    merged: authoredMergeRequests(state: merged, mergedAfter: $since) { count }
  }
}`

// ErrTokenInvalid indicates GitLab rejected the token.
var ErrTokenInvalid = errors.New("gitlab: token invalid; run `feishutune gitlab-login` or update GITLAB_TOKEN")

// Client reads GitLab stats for one authenticated user.
type Client struct {
	baseURL string
	token   string
	http    *http.Client
}

// New returns a client using the given GitLab instance URL and personal token.
func New(baseURL, token string) *Client {
	return &Client{
		baseURL: strings.TrimRight(baseURL, "/"),
		token:   token,
		http:    &http.Client{Timeout: 10 * time.Second},
	}
}

type request struct {
	Query     string    `json:"query"`
	Variables variables `json:"variables"`
}

type variables struct {
	Since string `json:"since"`
}

type response struct {
	Data struct {
		CurrentUser *userStats
	}
	Errors []struct{ Message string }
}

type userStats struct {
	Opened struct{ Count *int }
	Merged struct{ Count *int }
}

type pushEvent struct {
	ProjectID int       `json:"project_id"`
	CreatedAt time.Time `json:"created_at"`
	PushData  *struct {
		CommitCount *int   `json:"commit_count"`
		RefType     string `json:"ref_type"`
		CommitTo    string `json:"commit_to"`
	} `json:"push_data"`
}

type commit struct {
	ID            string    `json:"id"`
	ParentIDs     []string  `json:"parent_ids"`
	AuthorEmail   *string   `json:"author_email"`
	AuthoredDate  time.Time `json:"authored_date"`
	CommittedDate time.Time `json:"committed_date"`
	Title         *string   `json:"title"`
	Stats         *struct{ Additions, Deletions *int }
}

// DayStats returns authored MR counts since the given time and line totals from
// the user's single-parent commits pushed to any branch and committed in that window.
func (c *Client) DayStats(ctx context.Context, since time.Time) (bio.DayStats, error) {
	counts, err := c.mrCounts(ctx, since)
	if err != nil {
		return bio.DayStats{}, err
	}
	stats := bio.DayStats{Opened: *counts.Opened.Count, Merged: *counts.Merged.Count}
	if err := c.addPushedLines(ctx, since, &stats); err != nil {
		return bio.DayStats{}, err
	}
	return stats, nil
}

func (c *Client) mrCounts(ctx context.Context, since time.Time) (*userStats, error) {
	body, err := json.Marshal(request{Query: query, Variables: variables{Since: since.Format(time.RFC3339)}})
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.baseURL+"/api/graphql", bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("gitlab: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	var r response
	if err := c.decode(req, "GraphQL", &r); err != nil {
		return nil, err
	}
	if len(r.Errors) != 0 {
		messages := make([]string, 0, len(r.Errors))
		for _, err := range r.Errors {
			messages = append(messages, err.Message)
		}
		return nil, fmt.Errorf("gitlab: GraphQL: %s", strings.Join(messages, ", "))
	}
	data := r.Data.CurrentUser
	if data == nil || data.Merged.Count == nil || data.Opened.Count == nil {
		return nil, errors.New("gitlab: incomplete GraphQL stats response")
	}
	return data, nil
}

func (c *Client) addPushedLines(ctx context.Context, since time.Time, stats *bio.DayStats) error {
	emails, err := c.identityEmails(ctx)
	if err != nil {
		return err
	}
	events, err := c.pushEvents(ctx, since)
	if err != nil {
		return err
	}
	type authoredCommit struct {
		date  time.Time
		title string
	}
	seenIDs := make(map[string]bool)
	seenAuthored := make(map[authoredCommit]bool)
	for _, event := range events {
		commits, err := c.pushCommits(ctx, event)
		if err != nil {
			return err
		}
		for _, commit := range commits {
			if len(commit.ParentIDs) != 1 || !emails[strings.ToLower(*commit.AuthorEmail)] || commit.CommittedDate.Before(since) {
				continue
			}
			authored := authoredCommit{date: commit.AuthoredDate.UTC(), title: *commit.Title}
			if seenIDs[commit.ID] || seenAuthored[authored] {
				continue
			}
			seenIDs[commit.ID] = true
			seenAuthored[authored] = true
			stats.Added += *commit.Stats.Additions
			stats.Deleted += *commit.Stats.Deletions
		}
	}
	return nil
}

func (c *Client) identityEmails(ctx context.Context) (map[string]bool, error) {
	var user *struct {
		Email       *string `json:"email"`
		CommitEmail *string `json:"commit_email"`
		PublicEmail *string `json:"public_email"`
	}
	if err := c.get(ctx, "/api/v4/user", nil, &user); err != nil {
		return nil, err
	}
	if user == nil || (user.Email == nil && user.CommitEmail == nil && user.PublicEmail == nil) {
		return nil, errors.New("gitlab: incomplete /api/v4/user response")
	}
	var secondary []struct{ Email string }
	if err := c.get(ctx, "/api/v4/user/emails", nil, &secondary); err != nil {
		return nil, err
	}
	if secondary == nil {
		return nil, errors.New("gitlab: incomplete /api/v4/user/emails response")
	}
	emails := make(map[string]bool)
	for _, email := range []*string{user.Email, user.CommitEmail, user.PublicEmail} {
		if email != nil && *email != "" {
			emails[strings.ToLower(*email)] = true
		}
	}
	for _, entry := range secondary {
		if entry.Email == "" {
			return nil, errors.New("gitlab: incomplete /api/v4/user/emails response")
		}
		emails[strings.ToLower(entry.Email)] = true
	}
	return emails, nil
}

func (c *Client) pushEvents(ctx context.Context, since time.Time) ([]pushEvent, error) {
	params := url.Values{
		"action":   {"pushed"},
		"after":    {since.Add(-24 * time.Hour).UTC().Format(time.DateOnly)},
		"sort":     {"desc"},
		"per_page": {strconv.Itoa(pageSize)},
	}
	var recent []pushEvent
	for page := 1; page <= maxPages; page++ {
		params.Set("page", strconv.Itoa(page))
		var events []pushEvent
		if err := c.get(ctx, "/api/v4/events", params, &events); err != nil {
			return nil, err
		}
		if events == nil {
			return nil, errors.New("gitlab: incomplete /api/v4/events response")
		}
		for _, event := range events {
			if event.CreatedAt.IsZero() {
				return nil, errors.New("gitlab: push event missing created_at")
			}
			if event.CreatedAt.Before(since) {
				return recent, nil
			}
			recent = append(recent, event)
		}
		if len(events) < pageSize {
			return recent, nil
		}
	}
	return nil, fmt.Errorf("gitlab: push events exceed %d pages", maxPages)
}

func (c *Client) pushCommits(ctx context.Context, event pushEvent) ([]commit, error) {
	push := event.PushData
	if push == nil || push.CommitCount == nil || *push.CommitCount < 0 {
		return nil, errors.New("gitlab: incomplete push data")
	}
	if *push.CommitCount == 0 || push.RefType == "tag" {
		return nil, nil
	}
	if push.RefType != "branch" || event.ProjectID <= 0 || push.CommitTo == "" {
		return nil, errors.New("gitlab: incomplete branch push")
	}
	path := fmt.Sprintf("/api/v4/projects/%d/repository/commits", event.ProjectID)
	params := url.Values{
		"ref_name":   {push.CommitTo},
		"with_stats": {"true"},
		"per_page":   {strconv.Itoa(min(*push.CommitCount, pageSize))},
	}
	var commits []commit
	if err := c.get(ctx, path, params, &commits); err != nil {
		return nil, err
	}
	if commits == nil {
		return nil, fmt.Errorf("gitlab: incomplete %s response", path)
	}
	for _, commit := range commits {
		if commit.ID == "" || commit.ParentIDs == nil || commit.AuthorEmail == nil || commit.Title == nil ||
			commit.AuthoredDate.IsZero() || commit.CommittedDate.IsZero() ||
			commit.Stats == nil || commit.Stats.Additions == nil || commit.Stats.Deletions == nil {
			return nil, fmt.Errorf("gitlab: incomplete commit in %s response", path)
		}
	}
	return commits, nil
}

func (c *Client) get(ctx context.Context, path string, params url.Values, dst any) error {
	endpoint := c.baseURL + path
	if len(params) != 0 {
		endpoint += "?" + params.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return fmt.Errorf("gitlab: %w", err)
	}
	return c.decode(req, path, dst)
}

func (c *Client) decode(req *http.Request, endpoint string, dst any) error {
	req.Header.Set("Authorization", "Bearer "+c.token)
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("gitlab: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		return ErrTokenInvalid
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("gitlab: %s HTTP %d", endpoint, resp.StatusCode)
	}
	if err := json.NewDecoder(resp.Body).Decode(dst); err != nil {
		return fmt.Errorf("gitlab: decode %s response: %w", endpoint, err)
	}
	return nil
}
