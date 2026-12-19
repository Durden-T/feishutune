package gitlab

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Durden-T/feishutune/internal/bio"
)

const (
	statsJSON  = `{"data":{"currentUser":{"opened":{"count":2},"merged":{"count":9}}}}`
	userJSON   = `{"email":"PRIMARY@example.com","commit_email":"commit@example.com","public_email":"public@example.com"}`
	emailsJSON = `[{"email":"SECONDARY@example.com"}]`
	pushJSON   = `{"project_id":166,"created_at":"2026-12-16T01:58:05.744Z","push_data":{"commit_count":1,"action":"pushed","ref_type":"branch","commit_from":"parent","commit_to":"tip","ref":"feature"}}`
	commitJSON = `{"id":"tip","parent_ids":["parent"],"author_email":"PRIMARY@example.com","authored_date":"2026-12-15T16:00:00Z","committed_date":"2026-12-15T16:00:00Z","title":"Original title","stats":{"additions":10,"deletions":4}}`
)

func dayStart() time.Time {
	return time.Date(2026, 12, 16, 0, 0, 0, 0, time.FixedZone("CST", 8*60*60))
}

func TestDayStats(t *testing.T) {
	const token = "test-gitlab-token"
	events := `[
		{"project_id":166,"created_at":"2026-12-16T06:00:00Z","push_data":{"commit_count":1,"action":"created","ref_type":"branch","commit_from":null,"commit_to":"tip","ref":"new-feature"}},
		{"project_id":166,"created_at":"2026-12-16T05:00:00Z","push_data":{"commit_count":2,"action":"pushed","ref_type":"branch","commit_from":"parent","commit_to":"merge","ref":"main"}},
		{"project_id":170,"created_at":"2026-12-16T04:00:00Z","push_data":{"commit_count":120,"action":"pushed","ref_type":"branch","commit_from":"old-tip","commit_to":"old-branch","ref":"old-feature"}},
		{"project_id":166,"created_at":"2026-12-16T03:00:00Z","push_data":{"commit_count":1,"action":"pushed","ref_type":"branch","commit_to":"rebased","ref":"feature"}},
		{"project_id":166,"created_at":"2026-12-16T02:00:00Z","push_data":{"commit_count":1,"ref_type":"tag","commit_to":"tag-tip"}},
		{"project_id":166,"created_at":"2026-12-16T01:00:00Z","push_data":{"commit_count":0,"action":"removed","ref_type":"branch","commit_to":null}},
		{"project_id":171,"created_at":"2026-12-15T16:00:00Z","push_data":{"commit_count":1,"ref_type":"branch","commit_to":"at-midnight"}}
	]`
	var commitsRead atomic.Int32
	var graphQLRead atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Error("missing or incorrect Authorization header")
		}
		if r.URL.Path == "/api/graphql" {
			graphQLRead.Add(1)
			if r.Method != http.MethodPost || r.Header.Get("Content-Type") != "application/json" {
				t.Error("expected a JSON POST to GraphQL")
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
				"opened: authoredMergeRequests(createdAfter: $since) { count }",
				"merged: authoredMergeRequests(state: merged, mergedAfter: $since) { count }",
			} {
				if !strings.Contains(req.Query, part) {
					t.Errorf("query missing %q", part)
				}
			}
			if strings.Contains(req.Query, "diffStatsSummary") || strings.Contains(req.Query, "pageInfo") || strings.Contains(req.Query, "nodes") {
				t.Error("GraphQL query still requests MR diff data")
			}
			if want := map[string]string{"since": "2026-12-16T00:00:00+08:00"}; !reflect.DeepEqual(req.Variables, want) {
				t.Errorf("variables = %v, want %v", req.Variables, want)
			}
			fmt.Fprint(w, statsJSON)
			return
		}
		if r.Method != http.MethodGet {
			t.Errorf("method for %s = %s, want GET", r.URL.Path, r.Method)
		}
		switch r.URL.Path {
		case "/api/v4/user":
			fmt.Fprint(w, userJSON)
		case "/api/v4/user/emails":
			fmt.Fprint(w, emailsJSON)
		case "/api/v4/events":
			want := url.Values{"action": {"pushed"}, "after": {"2026-12-14"}, "sort": {"desc"}, "per_page": {"100"}, "page": {"1"}}
			if got := r.URL.Query(); !reflect.DeepEqual(got, want) {
				t.Errorf("events query = %v, want %v", got, want)
			}
			fmt.Fprint(w, events)
		default:
			q := r.URL.Query()
			tip := q.Get("ref_name")
			project, perPage, body := "166", "1", ""
			switch tip {
			case "tip":
				body = "[" + commitJSON + "]"
			case "merge":
				perPage = "2"
				body = `[{"id":"merge","parent_ids":["main-parent","tip"],"author_email":"primary@example.com","authored_date":"2026-12-16T05:00:00Z","committed_date":"2026-12-16T05:00:00Z","title":"Merge branch","stats":{"additions":500,"deletions":100}},` + commitJSON + "]"
			case "old-branch":
				project, perPage = "170", "100"
				body = `[
					{"id":"old-branch","parent_ids":["other"],"author_email":"SECONDARY@EXAMPLE.COM","authored_date":"2026-12-15T03:00:00Z","committed_date":"2026-12-16T04:00:00Z","title":"Update old MR","stats":{"additions":20,"deletions":8}},
					{"id":"other","parent_ids":["old"],"author_email":"other@example.com","authored_date":"2026-12-16T01:00:00Z","committed_date":"2026-12-16T01:00:00Z","title":"Other author","stats":{"additions":400,"deletions":200}},
					{"id":"old","parent_ids":["root"],"author_email":"public@example.com","authored_date":"2026-12-15T15:59:59Z","committed_date":"2026-12-15T15:59:59Z","title":"Before midnight","stats":{"additions":100,"deletions":50}},
					{"id":"root","parent_ids":[],"author_email":"public@example.com","authored_date":"2026-12-16T01:00:00Z","committed_date":"2026-12-16T01:00:00Z","title":"Root commit","stats":{"additions":60,"deletions":0}},
					{"id":"public-email","parent_ids":["parent"],"author_email":"PUBLIC@example.com","authored_date":"2026-12-16T02:00:00Z","committed_date":"2026-12-16T02:00:00Z","title":"Original title","stats":{"additions":3,"deletions":1}},
					{"id":"same-time","parent_ids":["parent"],"author_email":"PUBLIC@example.com","authored_date":"2026-12-15T16:00:00Z","committed_date":"2026-12-16T02:00:00Z","title":"Different title","stats":{"additions":4,"deletions":2}}
				]`
			case "rebased":
				body = `[{"id":"rebased","parent_ids":["new-parent"],"author_email":"commit@example.com","authored_date":"2026-12-16T00:00:00+08:00","committed_date":"2026-12-16T03:00:00Z","title":"Original title","stats":{"additions":10,"deletions":4}}]`
			case "at-midnight":
				project = "171"
				body = `[{"id":"at-midnight","parent_ids":["parent"],"author_email":"commit@example.com","authored_date":"2026-12-15T16:00:00Z","committed_date":"2026-12-15T16:00:00Z","title":"At midnight","stats":{"additions":7,"deletions":2}}]`
			default:
				t.Errorf("unexpected request %s", r.URL.RequestURI())
				http.NotFound(w, r)
				return
			}
			commitsRead.Add(1)
			wantPath := "/api/v4/projects/" + project + "/repository/commits"
			wantQuery := url.Values{"ref_name": {tip}, "with_stats": {"true"}, "per_page": {perPage}}
			if r.URL.Path != wantPath || !reflect.DeepEqual(q, wantQuery) {
				t.Errorf("commit request = %s, want %s?%s", r.URL.RequestURI(), wantPath, wantQuery.Encode())
			}
			fmt.Fprint(w, body)
		}
	}))
	defer srv.Close()

	got, err := New(srv.URL+"/", token).DayStats(t.Context(), dayStart())
	if want := (bio.DayStats{Opened: 2, Merged: 9, Added: 44, Deleted: 17}); err != nil || got != want {
		t.Errorf("DayStats() = %+v, %v; want %+v", got, err, want)
	}
	if commits, gql := commitsRead.Load(), graphQLRead.Load(); commits != 5 || gql != 1 {
		t.Errorf("requests = %d commits, %d GraphQL; want 5 commits, 1 GraphQL", commits, gql)
	}
}

func TestDayStatsEventPagination(t *testing.T) {
	const zeroPush = `{"project_id":166,"created_at":"2026-12-16T01:00:00Z","push_data":{"commit_count":0,"commit_to":null}}`
	const oldPush = `{"project_id":166,"created_at":"2026-12-15T15:59:59Z","push_data":{"commit_count":1,"ref_type":"branch","commit_to":"old"}}`
	full := "[" + strings.Repeat(zeroPush+",", 99) + zeroPush + "]"
	oldFull := "[" + strings.Repeat(oldPush+",", 99) + oldPush + "]"
	for _, tc := range []struct {
		name  string
		pages []string
		fail  bool
	}{
		{"no activity", []string{"[]"}, false},
		{"older event ends a full page", []string{full, oldFull}, false},
		{"fifth page is short", []string{full, full, full, full, "[" + zeroPush + "]"}, false},
		{"fifth page is full", []string{full, full, full, full, full}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var eventCalls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/graphql":
					fmt.Fprint(w, statsJSON)
				case "/api/v4/user":
					fmt.Fprint(w, userJSON)
				case "/api/v4/user/emails":
					fmt.Fprint(w, "[]")
				case "/api/v4/events":
					page := int(eventCalls.Add(1))
					if page > len(tc.pages) || r.URL.Query().Get("page") != strconv.Itoa(page) {
						t.Errorf("unexpected events query %s for request %d", r.URL.RawQuery, page)
						http.NotFound(w, r)
						return
					}
					fmt.Fprint(w, tc.pages[page-1])
				default:
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			got, err := New(srv.URL, "token").DayStats(t.Context(), dayStart())
			if tc.fail {
				if err == nil || !strings.Contains(err.Error(), "exceed 5 pages") || got != (bio.DayStats{}) {
					t.Errorf("DayStats() = %+v, %v; want zero stats and page cap error", got, err)
				}
			} else if want := (bio.DayStats{Opened: 2, Merged: 9}); err != nil || got != want {
				t.Errorf("DayStats() = %+v, %v; want %+v", got, err, want)
			}
			if calls := int(eventCalls.Load()); calls != len(tc.pages) {
				t.Errorf("events requests = %d, want %d", calls, len(tc.pages))
			}
		})
	}
}

func TestDayStatsErrors(t *testing.T) {
	const (
		graphql = "/api/graphql"
		user    = "/api/v4/user"
		emails  = "/api/v4/user/emails"
		events  = "/api/v4/events"
		commits = "/api/v4/projects/166/repository/commits"
	)
	cases := []struct {
		name      string
		path      string
		status    int
		body      string
		wantError string
	}{
		{"GraphQL token rejected", graphql, http.StatusUnauthorized, "", "gitlab-login"},
		{"REST token rejected", emails, http.StatusUnauthorized, "", "gitlab-login"},
		{"commit request forbidden", commits, http.StatusForbidden, "", "HTTP 403"},
		{"GraphQL error", graphql, http.StatusOK, `{"errors":[{"message":"bad field"}]}`, "bad field"},
		{"invalid GraphQL JSON", graphql, http.StatusOK, "<html>", "decode GraphQL"},
		{"missing GraphQL user", graphql, http.StatusOK, `{"data":{"currentUser":null}}`, "incomplete GraphQL"},
		{"missing opened count", graphql, http.StatusOK, `{"data":{"currentUser":{"opened":{},"merged":{"count":0}}}}`, "incomplete GraphQL"},
		{"missing REST user", user, http.StatusOK, "null", "incomplete /api/v4/user"},
		{"missing email", emails, http.StatusOK, `[{}]`, "incomplete /api/v4/user/emails"},
		{"invalid events JSON", events, http.StatusOK, "<html>", "decode /api/v4/events"},
		{"null events list", events, http.StatusOK, "null", "incomplete /api/v4/events"},
		{"missing event time", events, http.StatusOK, `[{}]`, "missing created_at"},
		{"missing push data", events, http.StatusOK, `[{"created_at":"2026-12-16T01:00:00Z"}]`, "incomplete push data"},
		{"missing push tip", events, http.StatusOK, strings.Replace("["+pushJSON+"]", `"commit_to":"tip"`, `"commit_to":null`, 1), "incomplete branch push"},
		{"missing commit stats", commits, http.StatusOK, strings.Replace("["+commitJSON+"]", `"stats":{"additions":10,"deletions":4}`, `"stats":{"additions":0}`, 1), "incomplete commit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == tc.path {
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.body)
					return
				}
				switch r.URL.Path {
				case graphql:
					fmt.Fprint(w, statsJSON)
				case user:
					fmt.Fprint(w, userJSON)
				case emails:
					fmt.Fprint(w, emailsJSON)
				case events:
					fmt.Fprint(w, "["+pushJSON+"]")
				default:
					t.Errorf("unexpected request %s", r.URL.RequestURI())
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			stats, err := New(srv.URL, "test-gitlab-token").DayStats(t.Context(), dayStart())
			if err == nil || !strings.Contains(err.Error(), tc.wantError) || stats != (bio.DayStats{}) {
				t.Fatalf("DayStats() = %+v, %v; want zero stats and error containing %q", stats, err, tc.wantError)
			}
			if tc.status == http.StatusUnauthorized && !errors.Is(err, ErrTokenInvalid) {
				t.Errorf("DayStats() error = %v, want ErrTokenInvalid", err)
			}
		})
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
