package gitlab

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Durden-T/feishutune/internal/bio"
)

func TestDayStats(t *testing.T) {
	since := time.Date(2026, 12, 16, 0, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	const token = "test-gitlab-token"
	cases := []struct {
		name      string
		pages     int
		hasMore   bool
		empty     bool
		want      bio.DayStats
		wantError string
	}{
		{name: "no activity", pages: 1, empty: true},
		{name: "one request", pages: 1, want: bio.DayStats{Merged: 1, Opened: 9, Added: 10, Deleted: 4}},
		{name: "cursor pagination", pages: 2, want: bio.DayStats{Merged: 2, Opened: 9, Added: 30, Deleted: 12}},
		{name: "fifth page completes", pages: 5, want: bio.DayStats{Merged: 5, Opened: 9, Added: 150, Deleted: 60}},
		{name: "fifth page has more results", pages: 5, hasMore: true, wantError: "exceed 5 pages"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				page := int(calls.Add(1))
				if r.Method != http.MethodPost || r.URL.Path != "/api/graphql" {
					t.Errorf("request = %s %s, want POST /api/graphql", r.Method, r.URL.Path)
				}
				if r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("Content-Type") != "application/json" {
					t.Error("missing or incorrect Authorization or Content-Type header")
				}
				var req struct {
					Query     string
					Variables map[string]string
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					t.Error(err)
					http.Error(w, "bad body", http.StatusBadRequest)
					return
				}
				for _, part := range []string{
					"$since: Time!", "$after: String", "currentUser",
					"merged: authoredMergeRequests(state: merged, mergedAfter: $since, first: 100, after: $after)",
					"opened: authoredMergeRequests(createdAfter: $since) { count }",
					"pageInfo { hasNextPage endCursor }", "diffStatsSummary { additions deletions }",
				} {
					if !strings.Contains(req.Query, part) {
						t.Errorf("query missing %q", part)
					}
				}
				if got := req.Variables["since"]; got != "2026-12-16T00:00:00+08:00" {
					t.Errorf("since = %q, want midnight with the configured offset", got)
				}
				var wantCursor string
				if page > 1 {
					wantCursor = strconv.Itoa(page - 1)
				}
				if after := req.Variables["after"]; after != wantCursor {
					t.Errorf("page %d after = %q, want %q", page, after, wantCursor)
				}
				if page > tc.pages {
					t.Error("requested an unexpected page")
					http.Error(w, "too many pages", http.StatusBadRequest)
					return
				}
				if tc.empty {
					fmt.Fprint(w, `{"data":{"currentUser":{"merged":{"count":0,"pageInfo":{"hasNextPage":false,"endCursor":null},"nodes":[]},"opened":{"count":0}}}}`)
					return
				}
				fmt.Fprintf(w, `{"data":{"currentUser":{"merged":{"count":%d,"pageInfo":{"hasNextPage":%t,"endCursor":"%d"},"nodes":[{"diffStatsSummary":{"additions":%d,"deletions":%d}}]},"opened":{"count":9}}}}`,
					tc.pages, page < tc.pages || tc.hasMore, page, 10*page, 4*page)
			}))
			defer srv.Close()
			got, err := New(srv.URL+"/", token).DayStats(t.Context(), since)
			if tc.wantError == "" && err != nil || tc.wantError != "" && (err == nil || !strings.Contains(err.Error(), tc.wantError)) {
				t.Errorf("DayStats() error = %v, want %q", err, tc.wantError)
			}
			if got != tc.want || int(calls.Load()) != tc.pages {
				t.Errorf("DayStats() = %+v after %d calls, want %+v after %d calls", got, calls.Load(), tc.want, tc.pages)
			}
		})
	}
}

func TestDayStatsErrors(t *testing.T) {
	cases := []struct {
		name      string
		status    int
		body      string
		wantError string
	}{
		{"token rejected", http.StatusUnauthorized, "", "gitlab-login"},
		{"other HTTP error", http.StatusForbidden, "", "HTTP 403"},
		{"GraphQL error", http.StatusOK, `{"errors":[{"message":"bad field"}]}`, "bad field"},
		{"invalid JSON", http.StatusOK, "<html>", "decode GraphQL"},
		{"missing user", http.StatusOK, `{"data":{"currentUser":null}}`, "incomplete GraphQL"},
		{"missing cursor", http.StatusOK, `{"data":{"currentUser":{"merged":{"count":100,"pageInfo":{"hasNextPage":true},"nodes":[]},"opened":{"count":0}}}}`, "pagination cursor"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			stats, err := New(srv.URL, "test-gitlab-token").DayStats(t.Context(), time.Now())
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || stats != (bio.DayStats{}) {
				t.Fatalf("DayStats() = %+v, %v; want zero stats and error containing %q", stats, err, tc.wantError)
			}
			if tc.status == http.StatusUnauthorized && !errors.Is(err, ErrTokenInvalid) {
				t.Errorf("DayStats() error = %v, want ErrTokenInvalid", err)
			}
		})
	}
}

func TestDayStatsNullDiffSummaryCountsZero(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"data":{"currentUser":{"merged":{"count":2,"pageInfo":{"hasNextPage":false},"nodes":[{"diffStatsSummary":null},{"diffStatsSummary":{"additions":5,"deletions":3}}]},"opened":{"count":1}}}}`)
	}))
	defer srv.Close()
	got, err := New(srv.URL, "token").DayStats(t.Context(), time.Now())
	if want := (bio.DayStats{Merged: 2, Opened: 1, Added: 5, Deleted: 3}); err != nil || got != want {
		t.Fatalf("DayStats() = %+v, %v; want %+v", got, err, want)
	}
}

func TestDayStatsLive(t *testing.T) {
	url := strings.TrimSpace(os.Getenv("GITLAB_URL"))
	token := strings.TrimSpace(os.Getenv("GITLAB_TOKEN"))
	if url == "" || token == "" {
		t.Skip("set GITLAB_URL and GITLAB_TOKEN to query GitLab")
	}
	zone := time.Local
	if name := os.Getenv("TIMEZONE"); name != "" {
		var err error
		zone, err = time.LoadLocation(name)
		if err != nil {
			t.Fatal(err)
		}
	}
	year, month, day := time.Now().In(zone).Date()
	since := time.Date(year, month, day, 0, 0, 0, 0, zone)
	stats, err := New(url, token).DayStats(t.Context(), since)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("stats since %s: %+v", since.Format(time.RFC3339), stats)
}
