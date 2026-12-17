package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Durden-T/feishutune/internal/bio"
	"github.com/Durden-T/feishutune/internal/store"
)

type fakePlayer struct {
	track bio.Track
	err   error
}

func (f fakePlayer) NowPlaying(context.Context) (bio.Track, error) { return f.track, f.err }

type fakePublisher struct {
	sets []string
	err  error
}

func (f *fakePublisher) Set(_ context.Context, text string) error {
	if f.err != nil {
		return f.err
	}
	f.sets = append(f.sets, text)
	return nil
}

type fakeIdle struct {
	d   time.Duration
	err error
}

func (f fakeIdle) Idle(context.Context) (time.Duration, error) { return f.d, f.err }

type fakeLiker struct {
	liked bool
	err   error
}

func (f fakeLiker) Liked(context.Context, bio.Track) (bool, error) { return f.liked, f.err }

// noLiked is the disabled liker used by tests that don't exercise the ✦: it
// reports every track as not liked, like an unconfigured Spotify cookie.
var noLiked = fakeLiker{}

// srcs wraps a single player+liker as the source list update and previewLine
// take. Most tests exercise one player, so this keeps their calls readable.
func srcs(p Player, l Liker) []source { return []source{{p, l}} }

// atMac and away are idle readings either side of the default 10m threshold; the
// zero fakeIdle reports no idle time at all (firmly at the Mac).
var (
	atMac = fakeIdle{}
	away  = fakeIdle{d: time.Hour}
)

// dayAt returns a time on the given weekday at the given hour, found by walking
// forward from a fixed anchor so the test never hard-codes a calendar date.
func dayAt(wd time.Weekday, hour int) time.Time {
	t := time.Date(2026, 1, 1, hour, 0, 0, 0, time.UTC)
	for t.Weekday() != wd {
		t = t.AddDate(0, 0, 1)
	}
	return t
}

func playingTrack() bio.Track {
	return bio.Track{Playing: true, Name: "Song", Artist: "Artist", Album: "Album"}
}

// playing is the now-playing body; Compose prefixes it with the time, so these
// orchestration tests match on the body rather than the exact signature (the
// exact format, including the time prefix, is covered by package bio's tests).
const playing = `♫ Song · Artist`

func TestUpdatePublishesTrack(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pub := &fakePublisher{}

	res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, noLiked), idleR: atMac, warnw: io.Discard}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !res.Changed || !strings.Contains(res.Signature, playing) {
		t.Fatalf("result = %+v, want a changed signature containing %q", res, playing)
	}
	if len(pub.sets) != 1 || !strings.Contains(pub.sets[0], playing) {
		t.Fatalf("publishes = %v, want one containing %q", pub.sets, playing)
	}
	if st, _ := store.Load(); !strings.Contains(st.Signature, playing) {
		t.Fatalf("stored signature = %q, want it to contain %q", st.Signature, playing)
	}
}

// TestUpdateShowsSparkleWhenLiked checks that a liked now-playing track carries
// the ✦, and that a liked-lookup error degrades to no sparkle without failing the run.
func TestUpdateShowsSparkleWhenLiked(t *testing.T) {
	t.Run("liked track shows the sparkle", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		pub := &fakePublisher{}
		res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, fakeLiker{liked: true}), idleR: atMac, warnw: io.Discard}.update(context.Background(), pub, dayAt(time.Monday, 14))
		if err != nil {
			t.Fatalf("update: %v", err)
		}
		if !strings.Contains(res.Signature, "✦") {
			t.Fatalf("signature = %q, want a ✦ for a liked track", res.Signature)
		}
	})
	t.Run("lookup error degrades to no sparkle", func(t *testing.T) {
		t.Setenv("HOME", t.TempDir())
		var warn strings.Builder
		pub := &fakePublisher{}
		res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, fakeLiker{err: errors.New("token boom")}), idleR: atMac, warnw: &warn}.update(context.Background(), pub, dayAt(time.Monday, 14))
		if err != nil {
			t.Fatalf("a liked-lookup error must not fail the update: %v", err)
		}
		if strings.Contains(res.Signature, "✦") {
			t.Fatalf("signature = %q, want no ✦ when the lookup errors", res.Signature)
		}
		if !strings.Contains(warn.String(), "token boom") {
			t.Fatalf("warn = %q, want it to surface the liked error", warn.String())
		}
	})
}

// TestNowPlayingTrackPicksFirstPlaying covers the multi-source fall-through:
// sources are tried in order, the first actually-playing one wins with its own
// liker, a non-playing source is skipped, and a player error skips that source
// rather than aborting the chain.
func TestNowPlayingTrackPicksFirstPlaying(t *testing.T) {
	spotify := bio.Track{Playing: true, Name: "S-Song", Artist: "S-Art"}
	qq := bio.Track{Playing: true, Name: "Q-Song", Artist: "Q-Art"}

	tests := []struct {
		name      string
		sources   []source
		wantName  string // "" means nothing playing -> zero Track
		wantLiked bool
	}{
		{
			name:      "first source playing wins, uses its own liker",
			sources:   []source{{fakePlayer{track: spotify}, fakeLiker{liked: true}}, {fakePlayer{track: qq}, noLiked}},
			wantName:  "S-Song",
			wantLiked: true,
		},
		{
			name:      "first not playing falls through to second, with second's liker",
			sources:   []source{{fakePlayer{}, fakeLiker{liked: true}}, {fakePlayer{track: qq}, fakeLiker{liked: true}}},
			wantName:  "Q-Song",
			wantLiked: true,
		},
		{
			name:     "first source errors, falls through to second",
			sources:  []source{{fakePlayer{err: errors.New("media-control boom")}, noLiked}, {fakePlayer{track: qq}, noLiked}},
			wantName: "Q-Song",
		},
		{
			name:     "nothing playing anywhere yields the zero track",
			sources:  []source{{fakePlayer{}, noLiked}, {fakePlayer{}, noLiked}},
			wantName: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := nowPlayingTrack(context.Background(), tt.sources, io.Discard)
			if got.Name != tt.wantName {
				t.Fatalf("name = %q, want %q", got.Name, tt.wantName)
			}
			if got.Liked != tt.wantLiked {
				t.Fatalf("liked = %v, want %v", got.Liked, tt.wantLiked)
			}
		})
	}
}

func TestUpdateSkipsUnchanged(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pub := &fakePublisher{}
	now := dayAt(time.Monday, 14) // at the Mac, nothing playing -> online

	for range 2 {
		if _, err := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{}, noLiked), idleR: atMac, warnw: io.Discard}).update(context.Background(), pub, now); err != nil {
			t.Fatalf("update: %v", err)
		}
	}
	if len(pub.sets) != 1 || !strings.Contains(pub.sets[0], "online") {
		t.Fatalf("publishes = %v, want a single online (same minute -> no second write)", pub.sets)
	}
}

func TestUpdateRetriesAfterError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pub := &fakePublisher{err: errors.New("boom")}
	now := dayAt(time.Monday, 14)

	if _, err := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{}, noLiked), idleR: atMac, warnw: io.Discard}).update(context.Background(), pub, now); err == nil {
		t.Fatal("update: want error from failed publish, got nil")
	}
	if len(pub.sets) != 0 {
		t.Fatalf("publishes = %v, want none after a failed write", pub.sets)
	}
	if st, _ := store.Load(); st.Signature != "" {
		t.Fatalf("stored signature = %q, want empty after a failed write", st.Signature)
	}

	pub.err = nil
	if _, err := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{}, noLiked), idleR: atMac, warnw: io.Discard}).update(context.Background(), pub, now); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if len(pub.sets) != 1 || !strings.Contains(pub.sets[0], "online") {
		t.Fatalf("publishes = %v, want one online after retry", pub.sets)
	}
}

func TestUpdateAwaySuppressesMusic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pub := &fakePublisher{}

	res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, noLiked), idleR: away, warnw: io.Discard}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Signature, "away") || strings.Contains(res.Signature, "♫") {
		t.Fatalf("signature = %q, want away with music suppressed while away", res.Signature)
	}
	if len(pub.sets) != 1 {
		t.Fatalf("publishes = %v, want exactly one", pub.sets)
	}
}

func TestUpdatePausedShowsStatus(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if _, err := store.SetPaused(true); err != nil {
		t.Fatal(err)
	}
	pub := &fakePublisher{}

	res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, noLiked), idleR: atMac, warnw: io.Discard}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatal(err)
	}
	if !res.Paused || !strings.Contains(res.Signature, "online") || strings.Contains(res.Signature, "♫") {
		t.Fatalf("result = %+v, want paused showing online (music suppressed)", res)
	}
}

func TestUpdateWarnsOnPlayerError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var warn strings.Builder
	pub := &fakePublisher{}

	_, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{err: errors.New("osascript boom")}, noLiked), idleR: atMac, warnw: &warn}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatalf("a player error must not fail the update: %v", err)
	}
	if !strings.Contains(warn.String(), "osascript boom") {
		t.Fatalf("warn = %q, want it to surface the player error", warn.String())
	}
	if len(pub.sets) != 1 || !strings.Contains(pub.sets[0], "online") {
		t.Fatalf("publishes = %v, want online fallback when the player errors", pub.sets)
	}
}

// TestUpdateWarnsOnIdleError checks idle-read tolerance: a failed idle read is
// surfaced to warnw and treated as "at the Mac", so a playing track still shows
// rather than the run marking you away.
func TestUpdateWarnsOnIdleError(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var warn strings.Builder
	pub := &fakePublisher{}

	res, err := signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playingTrack()}, noLiked), idleR: fakeIdle{err: errors.New("ioreg boom")}, warnw: &warn}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatalf("an idle-read error must not fail the update: %v", err)
	}
	if !strings.Contains(warn.String(), "ioreg boom") {
		t.Fatalf("warn = %q, want it to surface the idle error", warn.String())
	}
	if !res.Changed || !strings.Contains(res.Signature, playing) {
		t.Fatalf("result = %+v, want the track shown when the idle read fails (treated as active)", res)
	}
}

// TestPreviewLine covers the preview command's core: a playing track renders the
// now-playing line, nothing playing falls back to the idle status, and a player
// error is surfaced to warnw but still yields the idle status.
func TestPreviewLine(t *testing.T) {
	now := dayAt(time.Monday, 14)
	playing := bio.Track{Playing: true, Name: "Nocturne", Artist: "Chopin", Position: 81 * time.Second, Duration: 316 * time.Second}

	t.Run("playing renders the now-playing line", func(t *testing.T) {
		got, _ := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{track: playing}, noLiked), idleR: atMac, warnw: io.Discard}).previewLine(context.Background(), now)
		if want := `♫ Nocturne · Chopin  1:21 ━━●─────── 5:16`; got != want {
			t.Fatalf("previewLine() = %q, want %q", got, want)
		}
	})
	t.Run("nothing playing falls back to idle", func(t *testing.T) {
		if got, _ := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{}, noLiked), idleR: atMac, warnw: io.Discard}).previewLine(context.Background(), now); got != "online" {
			t.Fatalf("previewLine() = %q, want online", got)
		}
	})
	t.Run("player error surfaces but yields idle", func(t *testing.T) {
		var warn strings.Builder
		got, _ := (signatureRun{policy: bio.Default(), sources: srcs(fakePlayer{err: errors.New("boom")}, noLiked), idleR: atMac, warnw: &warn}).previewLine(context.Background(), now)
		if got != "online" {
			t.Fatalf("previewLine() = %q, want online on error", got)
		}
		if !strings.Contains(warn.String(), "boom") {
			t.Fatalf("warn = %q, want it to surface the error", warn.String())
		}
	})
}

// TestUpdateBlocked verifies a blacklisted signature is withheld: nothing is
// published, the result is marked blocked, and stored state is untouched.
func TestUpdateBlocked(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	pub := &fakePublisher{}
	policy := bio.Default()
	policy.Blacklist = []string{"Artist"} // matches playingTrack's artist

	res, err := signatureRun{policy: policy, sources: srcs(fakePlayer{track: playingTrack()}, noLiked), idleR: atMac, warnw: io.Discard}.update(context.Background(), pub, dayAt(time.Monday, 14))
	if err != nil {
		t.Fatalf("update: %v", err)
	}
	if !res.Blocked || res.Changed {
		t.Fatalf("result = %+v, want blocked with no change", res)
	}
	if len(pub.sets) != 0 {
		t.Fatalf("publishes = %v, want none when blacklisted", pub.sets)
	}
	if st, _ := store.Load(); st.Signature != "" {
		t.Fatalf("stored signature = %q, want empty (never published)", st.Signature)
	}
}

type fakeStats struct {
	stats bio.DayStats
	err   error
	calls []time.Time
}

func (f *fakeStats) DayStats(_ context.Context, since time.Time) (bio.DayStats, error) {
	f.calls = append(f.calls, since)
	return f.stats, f.err
}

func TestUpdateGitLabStats(t *testing.T) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := dayAt(time.Friday, 18)
	since := dayAt(time.Friday, 16).In(zone)
	cases := []struct {
		name       string
		track      bio.Track
		idleR      fakeIdle
		paused     bool
		online     string
		weekend    string
		statsError error
		wantCall   bool
		want       string
	}{
		{name: "track wins", track: playingTrack(), idleR: atMac, weekend: "weekend {merged}", want: playing},
		{name: "stats error ignored when shown text has no placeholder", idleR: atMac, online: "online {merged}", weekend: "weekend", statsError: errors.New("stats unavailable"), want: "weekend"},
		{name: "plain idle text", idleR: atMac, weekend: "weekend", want: "weekend"},
		{name: "idle stats at local midnight", idleR: atMac, weekend: "weekend {merged}", wantCall: true, want: "weekend 21"},
		{name: "away hides playing track", track: playingTrack(), idleR: away, weekend: "weekend {merged}", wantCall: true, want: "weekend 21"},
		{name: "paused hides playing track", track: playingTrack(), idleR: atMac, paused: true, weekend: "weekend {merged}", wantCall: true, want: "weekend 21"},
		{name: "error keeps stored state", idleR: atMac, paused: true, weekend: "weekend {merged}", statsError: errors.New("stats unavailable"), wantCall: true, want: "last signature"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			st := store.State{Paused: tc.paused, Signature: "last signature"}
			if err := st.Save(); err != nil {
				t.Fatal(err)
			}
			policy := bio.Default()
			policy.Location, policy.Weekend = zone, tc.weekend
			if tc.online != "" {
				policy.Online = tc.online
			}
			stats := &fakeStats{stats: bio.DayStats{Merged: 21}, err: tc.statsError}
			var warn strings.Builder
			run := signatureRun{policy: policy, sources: srcs(fakePlayer{track: tc.track}, noLiked), idleR: tc.idleR, stats: stats, warnw: &warn}
			pub := &fakePublisher{}
			res, err := run.update(t.Context(), pub, now)
			if err != nil {
				t.Fatal(err)
			}
			if res.Signature != tc.want || res.Paused != tc.paused {
				t.Errorf("result = %+v, want signature %q, paused %v", res, tc.want, tc.paused)
			}
			if tc.wantCall {
				if len(stats.calls) != 1 || stats.calls[0] != since {
					t.Errorf("stats calls = %v, want one call at %s", stats.calls, since)
				}
			} else if len(stats.calls) != 0 {
				t.Errorf("stats calls = %v, want none", stats.calls)
			}
			if tc.statsError != nil && tc.wantCall {
				if len(pub.sets) != 0 || res.Changed || !strings.Contains(warn.String(), tc.statsError.Error()) {
					t.Errorf("stats failure: publishes = %v, result = %+v, warning = %q", pub.sets, res, warn.String())
				}
			} else {
				st.Signature = tc.want
				if len(pub.sets) != 1 || pub.sets[0] != tc.want || !res.Changed {
					t.Errorf("publishes = %v, result = %+v, want one write of %q", pub.sets, res, tc.want)
				}
			}
			if got, err := store.Load(); err != nil || got != st {
				t.Errorf("stored state = %+v, %v; want %+v", got, err, st)
			}
		})
	}
}

func TestPreviewGitLabStats(t *testing.T) {
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := dayAt(time.Friday, 18)
	since := dayAt(time.Friday, 16).In(zone)
	cases := []struct {
		name       string
		track      bio.Track
		weekend    string
		statsError error
		wantCall   bool
		want       string
	}{
		{name: "track shows even while away", track: playingTrack(), weekend: "weekend {opened}", want: playing},
		{name: "plain idle text", weekend: "weekend", want: "weekend"},
		{name: "idle stats in configured timezone", weekend: "weekend {opened}", wantCall: true, want: "weekend 26"},
		{name: "stats error", weekend: "weekend {opened}", statsError: errors.New("stats unavailable"), wantCall: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			policy := bio.Default()
			policy.Location, policy.Weekend = zone, tc.weekend
			stats := &fakeStats{stats: bio.DayStats{Opened: 26}, err: tc.statsError}
			var warn strings.Builder
			run := signatureRun{policy: policy, sources: srcs(fakePlayer{track: tc.track}, noLiked), idleR: away, stats: stats, warnw: &warn}
			if got, ok := run.previewLine(t.Context(), now); got != tc.want || ok != (tc.statsError == nil) {
				t.Errorf("previewLine() = %q, %v; want %q, %v", got, ok, tc.want, tc.statsError == nil)
			}
			if tc.wantCall {
				if len(stats.calls) != 1 || stats.calls[0] != since {
					t.Errorf("stats calls = %v, want one call at %s", stats.calls, since)
				}
			} else if len(stats.calls) != 0 {
				t.Errorf("stats calls = %v, want none", stats.calls)
			}
			if tc.statsError != nil && !strings.Contains(warn.String(), tc.statsError.Error()) {
				t.Errorf("warning = %q, want %q", warn.String(), tc.statsError)
			}
		})
	}
}
