package main

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Durden-T/feishutune/internal/feishu"
	"github.com/Durden-T/feishutune/internal/gitlab"
	"github.com/Durden-T/feishutune/internal/spotifyliked"
	"github.com/Durden-T/feishutune/internal/store"
)

// newCLI wires a cli to in-memory streams and returns the captured stdout/stderr.
func newCLI(stdin string) (cli, *bytes.Buffer, *bytes.Buffer) {
	var out, errb bytes.Buffer
	return cli{stdin: strings.NewReader(stdin), stdout: &out, stderr: &errb}, &out, &errb
}

func TestRunNoArgsIsUsageError(t *testing.T) {
	c, _, _ := newCLI("")
	if code, _ := classify(c.run(nil)); code != 2 {
		t.Fatalf("run(nil) exit = %d, want 2", code)
	}
}

func TestRunUnknownCommand(t *testing.T) {
	c, _, errb := newCLI("")
	code, show := classify(c.run([]string{"frobnicate"}))
	if code != 2 || show {
		t.Fatalf("classify = (%d, %v), want (2, false)", code, show)
	}
	if !strings.Contains(errb.String(), "unknown command") {
		t.Fatalf("stderr = %q, want 'unknown command'", errb.String())
	}
}

func TestRunVersion(t *testing.T) {
	c, out, _ := newCLI("")
	if err := c.run([]string{"version"}); err != nil {
		t.Fatalf("version: %v", err)
	}
	if strings.TrimSpace(out.String()) != version {
		t.Fatalf("version printed %q, want %q", out.String(), version)
	}
}

func TestRunHelp(t *testing.T) {
	c, out, _ := newCLI("")
	if err := c.run([]string{"-h"}); err != nil {
		t.Fatalf("-h: %v", err)
	}
	if !strings.Contains(out.String(), "USAGE") {
		t.Fatalf("help missing USAGE:\n%s", out.String())
	}
}

// `help <cmd>` defers to the subcommand's own -h (its flag list), not top-level usage.
func TestRunHelpSubcommand(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, out, errb := newCLI("")
	// update -h exits 0 via flag.ErrHelp (a silentExit, non-nil but code 0).
	if code, _ := classify(c.run([]string{"help", "update"})); code != 0 {
		t.Fatalf("help update exit = %d, want 0", code)
	}
	// flag.PrintDefaults writes to stderr; the update flag list must appear there.
	if !strings.Contains(errb.String(), "-online") {
		t.Fatalf("help update stderr = %q, want update's -online flag", errb.String())
	}
	if strings.Contains(out.String(), "COMMANDS") {
		t.Fatalf("help update printed top-level usage, want the subcommand's flags")
	}
}

// resume reports usage errors under its own name, not "pause" (regression: setPaused
// once hardcoded "pause" for both commands).
func TestResumeRejectsArgsUnderOwnName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")
	err := c.run([]string{"resume", "stray"})
	if code, _ := classify(err); code != 2 {
		t.Fatalf("resume with stray arg exit = %d, want 2", code)
	}
	if err == nil || !strings.Contains(err.Error(), "resume takes no arguments") {
		t.Fatalf("err = %v, want 'resume takes no arguments'", err)
	}
}

func TestLoginSavesFromStdin(t *testing.T) {
	t.Setenv("FEISHU_SESSION", "")
	t.Setenv("HOME", t.TempDir())

	c, out, _ := newCLI("tok-from-stdin\n")
	if err := c.run([]string{"login"}); err != nil {
		t.Fatalf("login: %v", err)
	}
	if !strings.Contains(out.String(), "saved") {
		t.Fatalf("stdout = %q, want a confirmation", out.String())
	}
	got, err := feishu.LoadSession()
	if err != nil {
		t.Fatalf("LoadSession after login: %v", err)
	}
	if got != "tok-from-stdin" {
		t.Fatalf("saved session = %q, want %q", got, "tok-from-stdin")
	}
}

func TestLoginEmptyStdinIsUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")
	if code, _ := classify(c.run([]string{"login"})); code != 2 {
		t.Fatalf("login with empty stdin exit = %d, want 2", code)
	}
}

func TestSpotifyLoginSavesFromStdin(t *testing.T) {
	t.Setenv("SPOTIFY_SP_DC", "")
	t.Setenv("HOME", t.TempDir())

	c, out, _ := newCLI("sp-dc-from-stdin\n")
	if err := c.run([]string{"spotify-login"}); err != nil {
		t.Fatalf("spotify-login: %v", err)
	}
	if !strings.Contains(out.String(), "saved") {
		t.Fatalf("stdout = %q, want a confirmation", out.String())
	}
	if got := spotifyliked.LoadSPDC(); got != "sp-dc-from-stdin" {
		t.Fatalf("saved sp_dc = %q, want %q", got, "sp-dc-from-stdin")
	}
}

func TestSpotifyLoginEmptyStdinIsUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")
	if code, _ := classify(c.run([]string{"spotify-login"})); code != 2 {
		t.Fatalf("spotify-login with empty stdin exit = %d, want 2", code)
	}
}

func TestPauseStatusResume(t *testing.T) {
	t.Setenv("HOME", t.TempDir())

	c, _, _ := newCLI("")
	if err := c.run([]string{"pause"}); err != nil {
		t.Fatalf("pause: %v", err)
	}
	if st, _ := store.Load(); !st.Paused {
		t.Fatal("after pause, state is not paused")
	}

	c2, out, _ := newCLI("")
	if err := c2.run([]string{"status", "--json"}); err != nil {
		t.Fatalf("status: %v", err)
	}
	if !strings.Contains(out.String(), `"paused":true`) {
		t.Fatalf("status --json = %q, want paused:true", out.String())
	}

	c3, _, _ := newCLI("")
	if err := c3.run([]string{"resume"}); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if st, _ := store.Load(); st.Paused {
		t.Fatal("after resume, state is still paused")
	}
}

func TestStatusRejectsExtraArgsViaFlagParser(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")
	// An unknown flag is reported by the flag package and exits 2 silently.
	if code, show := classify(c.run([]string{"status", "--bogus"})); code != 2 || show {
		t.Fatalf("classify = (%d, %v), want (2, false)", code, show)
	}
}

func TestUpdateBadIdleAfterIsUsageError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")

	err := c.run([]string{"update", "--idle-after", "nope"})
	if code, _ := classify(err); code != 2 {
		t.Fatalf("bad --idle-after exit = %d, want 2", code)
	}
	if !strings.Contains(err.Error(), "idle-after") {
		t.Fatalf("error = %q, want it to name idle-after", err)
	}
}

func TestUpdateMissingSessionFails(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FEISHU_SESSION", "")
	t.Setenv("IDLE_AFTER", "10m") // a valid threshold so ToBio succeeds and we reach the session check
	c, _, _ := newCLI("")

	err := c.run([]string{"update"})
	if err == nil {
		t.Fatal("update without a session: want error, got nil")
	}
	if code, _ := classify(err); code != 1 {
		t.Fatalf("missing-session exit = %d, want 1", code)
	}
}

func TestPrintUpdate(t *testing.T) {
	cases := []struct {
		name   string
		res    updateResult
		asJSON bool
		quiet  bool
		want   string // "" means: expect empty output
	}{
		{"changed prints set line", updateResult{Changed: true, Signature: "online"}, false, false, "set: online\n"},
		{"unchanged is silent", updateResult{Signature: "online"}, false, false, ""},
		{"quiet is silent even on change", updateResult{Changed: true, Signature: "online"}, false, true, ""},
		{"json always prints", updateResult{Paused: true, Signature: "away"}, true, false, `"signature":"away"`},
		{"blocked prints a notice", updateResult{Blocked: true, Signature: "online"}, false, false, "blocked: signature withheld (matched blacklist)\n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, out, _ := newCLI("")
			c.printUpdate(tc.res, tc.asJSON, tc.quiet)
			switch {
			case tc.want == "":
				if out.String() != "" {
					t.Fatalf("output = %q, want empty", out.String())
				}
			case tc.asJSON:
				if !strings.Contains(out.String(), tc.want) {
					t.Fatalf("output = %q, want it to contain %q", out.String(), tc.want)
				}
			default:
				if out.String() != tc.want {
					t.Fatalf("output = %q, want %q", out.String(), tc.want)
				}
			}
		})
	}
}

func TestStatusPlain(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, out, _ := newCLI("")
	if err := c.run([]string{"status"}); err != nil {
		t.Fatalf("status: %v", err)
	}
	if s := out.String(); !strings.Contains(s, "active") || !strings.Contains(s, "(none yet)") {
		t.Fatalf("status = %q, want 'active' and '(none yet)'", s)
	}
}

func TestInstallRejectsTinyInterval(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, _, _ := newCLI("")
	if code, _ := classify(c.run([]string{"install", "--interval", "0s"})); code != 2 {
		t.Fatalf("install --interval 0s exit = %d, want 2", code)
	}
}

// TestUninstall is safe to run: launchctl unload of a never-loaded plist is a
// no-op (its error is ignored) and the plist lives under a temp HOME.
func TestUninstall(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	c, out, _ := newCLI("")
	if err := c.run([]string{"uninstall"}); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if !strings.Contains(out.String(), "removed") {
		t.Fatalf("stdout = %q, want 'removed'", out.String())
	}
}

func TestClassify(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code int
		show bool
	}{
		{"silent", silentExit(2), 2, false},
		{"coded", codedError{2, errors.New("bad flag")}, 2, true},
		{"session expired", fmt.Errorf("set: %w", feishu.ErrSessionExpired), 3, true},
		{"generic", errors.New("boom"), 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, show := classify(tc.err)
			if code != tc.code || show != tc.show {
				t.Fatalf("classify(%v) = (%d, %v), want (%d, %v)", tc.err, code, show, tc.code, tc.show)
			}
		})
	}
}

func TestGitLabLogin(t *testing.T) {
	cases := []struct {
		name     string
		stdin    string
		oldToken bool
		want     string
	}{
		{name: "saves from stdin", stdin: "pat-from-stdin\n", want: "pat-from-stdin"},
		{name: "replaces an existing token", stdin: "pat-from-stdin\n", oldToken: true, want: "pat-from-stdin"},
		{name: "empty stdin"},
		{name: "blank stdin", stdin: " \n"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("GITLAB_TOKEN", "")
			dir := filepath.Join(home, ".feishutune")
			path := filepath.Join(dir, "gitlab_token")
			if tc.oldToken {
				if err := os.Mkdir(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("old-token"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			c, out, _ := newCLI(tc.stdin)
			err := c.run([]string{"gitlab-login"})
			if tc.want == "" {
				if code, _ := classify(err); code != 2 {
					t.Fatalf("gitlab-login exit = %d, want 2", code)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(out.String(), "saved") {
				t.Errorf("stdout = %q, want a confirmation", out.String())
			}
			if got, err := gitlab.LoadToken(); err != nil || got != tc.want {
				t.Fatal("gitlab-login did not save the stdin token")
			}
			info, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if perm := info.Mode().Perm(); perm != 0o600 {
				t.Errorf("token permissions = %o, want 600", perm)
			}
			t.Setenv("GITLAB_TOKEN", "pat-from-env")
			if got, err := gitlab.LoadToken(); err != nil || got != "pat-from-env" {
				t.Error("GITLAB_TOKEN did not override the stored token")
			}
		})
	}
}

func TestStatsConfigUsage(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		zone      string
		text      string
		wantCode  int
		wantError string
	}{
		{"bad timezone", []string{"update", "--timezone", "Asia/Typo"}, "Local", "online", 2, "timezone"},
		{"bad placeholder", []string{"update", "--online", "{merge}"}, "Local", "online", 2, "{merge}"},
		{"missing URL", []string{"preview"}, "Local", "{merged}", 2, "gitlab_url"},
		{"flags override env", []string{"update", "--timezone", "Asia/Shanghai", "--gitlab-url", "https://gitlab.example.com"}, "Asia/Typo", "{merged}", 1, "no session token"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			t.Setenv("FEISHU_SESSION", "")
			t.Setenv("TIMEZONE", tc.zone)
			t.Setenv("GITLAB_URL", "")
			t.Setenv("ONLINE", tc.text)
			t.Setenv("OFFLINE", "away")
			t.Setenv("WEEKEND", "weekend")
			t.Setenv("IDLE_AFTER", "10m")
			c, _, _ := newCLI("")
			err := c.run(tc.args)
			if code, _ := classify(err); code != tc.wantCode || !strings.Contains(err.Error(), tc.wantError) {
				t.Errorf("run(%v) = %v, exit %d; want %q, exit %d", tc.args, err, code, tc.wantError, tc.wantCode)
			}
		})
	}
}

func TestStatsReaderUsesGitLabToken(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("GITLAB_TOKEN", "")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token-from-env" {
			t.Error("stats reader did not send the configured token")
		}
		switch r.URL.Path {
		case "/api/graphql":
			fmt.Fprint(w, `{"data":{"currentUser":{"opened":{"count":2},"merged":{"count":0}}}}`)
		case "/api/v4/user":
			fmt.Fprint(w, `{"email":"user@example.com"}`)
		case "/api/v4/user/emails", "/api/v4/events", "/api/v4/merge_requests":
			fmt.Fprint(w, `[]`)
		default:
			t.Errorf("unexpected request %s", r.URL.RequestURI())
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	reader := statsReader(srv.URL)
	now := time.Now()
	if _, err := reader.DayStats(t.Context(), now); err == nil || !strings.Contains(err.Error(), "gitlab-login") {
		t.Fatalf("DayStats() with no token = %v, want a login hint", err)
	}
	t.Setenv("GITLAB_TOKEN", "token-from-env")
	if got, err := reader.DayStats(t.Context(), now); err != nil || got.Opened != 2 {
		t.Errorf("DayStats() = %+v, %v; want two opened MRs", got, err)
	}
}
