package bio

import (
	"strings"
	"testing"
	"time"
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

// TestCompose checks branch selection only — which status wins for a given
// moment and player state — by asserting the distinguishing marker is present.
// It deliberately does not pin the exact rendering (separators, the progress
// readout, any future prefix/suffix), so format tweaks don't ripple through
// every case; the exact now-playing format is pinned by TestNowPlaying instead.
func TestCompose(t *testing.T) {
	p := Default()
	track := Track{Playing: true, Name: "Song", Artist: "Artist", Album: "Album"}
	const trackMarker = "♫" // appears only when the track branch wins

	tests := []struct {
		name   string
		now    time.Time
		track  Track
		paused bool
		active bool
		marker string
	}{
		{"paused while active -> online", dayAt(time.Monday, 14), track, true, true, p.Online},
		{"paused while away -> offline", dayAt(time.Monday, 14), track, true, false, p.Offline},
		{"paused on weekend -> weekend", dayAt(time.Saturday, 14), track, true, true, p.Weekend},
		{"weekday active playing -> track", dayAt(time.Monday, 14), track, false, true, trackMarker},
		{"weekday active idle -> online", dayAt(time.Monday, 14), Track{}, false, true, p.Online},
		{"weekday away idle -> offline", dayAt(time.Monday, 14), Track{}, false, false, p.Offline},
		{"weekday away suppresses music", dayAt(time.Monday, 14), track, false, false, p.Offline},
		{"weekend active idle -> weekend", dayAt(time.Saturday, 14), Track{}, false, true, p.Weekend},
		{"weekend active playing -> track", dayAt(time.Saturday, 14), track, false, true, trackMarker},
		{"weekend away -> weekend", dayAt(time.Sunday, 14), Track{}, false, false, p.Weekend},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := p.Compose(Moment{Now: tt.now, Track: tt.track, Paused: tt.paused, Active: tt.active}); !strings.Contains(got, tt.marker) {
				t.Fatalf("Compose() = %q, want it to contain %q", got, tt.marker)
			}
		})
	}
}

// TestComposeEmptyStatus confirms an explicitly empty status text yields an
// empty bio (clearing the signature) rather than falling back to anything.
func TestComposeEmptyStatus(t *testing.T) {
	p := Default()
	p.Online = ""
	if got := p.Compose(Moment{Now: dayAt(time.Monday, 14), Active: true}); got != "" {
		t.Fatalf("Compose with empty Online = %q, want an empty bio", got)
	}
}

// TestActive pins the idle-threshold boundary: the Mac is active while its idle
// time is below IdleAfter and inactive once it reaches it.
func TestActive(t *testing.T) {
	p := Default() // IdleAfter = 10m
	cases := []struct {
		idle time.Duration
		want bool
	}{
		{0, true},
		{5 * time.Minute, true},
		{10*time.Minute - time.Nanosecond, true},
		{10 * time.Minute, false},
		{30 * time.Minute, false},
	}
	for _, c := range cases {
		if got := p.Active(c.idle); got != c.want {
			t.Errorf("Active(%v) = %v, want %v", c.idle, got, c.want)
		}
	}
}

// TestNowPlaying is the single golden test for the exact now-playing format: the
// metadata layout, the Traditional->Simplified conversion, and the progress
// readout. Update it (and only it) when the now-playing format changes.
func TestNowPlaying(t *testing.T) {
	t.Run("simplifies and omits progress when length unknown", func(t *testing.T) {
		got := nowPlaying(Track{Playing: true, Name: "手寫的從前", Artist: "周杰倫", Album: "哎呦, 不錯哦"})
		if want := `♫ 手写的从前 · 周杰伦`; got != want {
			t.Fatalf("nowPlaying() = %q, want %q", got, want)
		}
	})
	t.Run("appends progress when length known", func(t *testing.T) {
		got := nowPlaying(Track{
			Playing: true, Name: "Song", Artist: "Art", Album: "Alb",
			Position: 81 * time.Second, Duration: 316501 * time.Millisecond,
		})
		if want := `♫ Song · Art  1:21 ━━●─────── 5:16`; got != want {
			t.Fatalf("nowPlaying() = %q, want %q", got, want)
		}
	})
	t.Run("liked track carries the sparkle after the name", func(t *testing.T) {
		got := nowPlaying(Track{
			Playing: true, Name: "Dreamscape", Artist: "Frog Pond", Liked: true,
			Position: 168 * time.Second, Duration: 464 * time.Second,
		})
		if want := `♫ Dreamscape ✦ · Frog Pond  2:48 ━━━●────── 7:44`; got != want {
			t.Fatalf("nowPlaying() = %q, want %q", got, want)
		}
	})
	t.Run("liked with unknown length keeps the sparkle by the name", func(t *testing.T) {
		got := nowPlaying(Track{Playing: true, Name: "Song", Artist: "Art", Liked: true})
		if want := `♫ Song ✦ · Art`; got != want {
			t.Fatalf("nowPlaying() = %q, want %q", got, want)
		}
	})
}

func TestMMSS(t *testing.T) {
	cases := []struct {
		d    time.Duration
		want string
	}{
		{0, "0:00"},
		{5 * time.Second, "0:05"},
		{81 * time.Second, "1:21"},
		{316501 * time.Millisecond, "5:16"},
		{10 * time.Minute, "10:00"},
		{-3 * time.Second, "0:00"},
	}
	for _, c := range cases {
		if got := mmss(c.d); got != c.want {
			t.Errorf("mmss(%v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// TestProgressBar pins the scrubber geometry: the knob walks left-to-right across
// a fixed-width bar as the elapsed fraction grows, and an over-run or unknown
// length clamps to the ends instead of overflowing.
func TestProgressBar(t *testing.T) {
	cases := []struct {
		name     string
		pos, dur time.Duration
		want     string
	}{
		{"start", 0, 100 * time.Second, "●─────────"},
		{"quarter", 25 * time.Second, 100 * time.Second, "━━●───────"},
		{"half", 50 * time.Second, 100 * time.Second, "━━━━━●────"},
		{"end", 100 * time.Second, 100 * time.Second, "━━━━━━━━━●"},
		{"overrun clamps to end", 130 * time.Second, 100 * time.Second, "━━━━━━━━━●"},
		{"unknown length clamps to start", 30 * time.Second, 0, "●─────────"},
		{"negative position clamps to start", -5 * time.Second, 100 * time.Second, "●─────────"},
	}
	for _, c := range cases {
		if got := progressBar(c.pos, c.dur); got != c.want {
			t.Errorf("progressBar(%v, %v) = %q, want %q", c.pos, c.dur, got, c.want)
		}
	}
}

// TestPreview checks the ungated preview: a playing track shows even on a weekend
// outside active hours (where Compose would hide it), and idle falls back to the
// time-based status.
func TestPreview(t *testing.T) {
	p := Default()
	t.Run("playing shows the track regardless of gating", func(t *testing.T) {
		awayWeekend := dayAt(time.Sunday, 3)
		got := p.Preview(Moment{Now: awayWeekend, Track: Track{Playing: true, Name: "Song", Artist: "Art"}})
		if want := "♫ Song · Art"; !strings.HasPrefix(got, want) {
			t.Fatalf("Preview() = %q, want it to start with %q", got, want)
		}
	})
	t.Run("nothing playing falls back to the idle status", func(t *testing.T) {
		if got := p.Preview(Moment{Now: dayAt(time.Monday, 14), Active: true}); got != p.Online {
			t.Fatalf("Preview() = %q, want %q", got, p.Online)
		}
	})
}

// TestCleanTitle pins the remaster/format-noise stripping: Spotify's trailing
// "- Remastered 2011", "(2009 Remaster)", and "- Mono" suffixes are removed,
// while a real title — even one that merely contains such a word — is left intact.
func TestCleanTitle(t *testing.T) {
	cases := []struct{ in, want string }{
		{"Love Of My Life - Remastered 2011", "Love Of My Life"},
		{"Hey Jude - Remastered 2015", "Hey Jude"},
		{"Imagine (Remastered)", "Imagine"},
		{"Yesterday (2009 Remaster)", "Yesterday"},
		{"Sweet Jane - Mono", "Sweet Jane"},
		{"Bohemian Rhapsody", "Bohemian Rhapsody"},
		{"Mono", "Mono"},
		{"Get Lucky - Radio Edit", "Get Lucky - Radio Edit"},
	}
	for _, c := range cases {
		if got := cleanTitle(c.in); got != c.want {
			t.Errorf("cleanTitle(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

// TestBlocked checks blacklist matching: case-insensitive substring; an empty
// blacklist or an empty entry matches nothing.
func TestBlocked(t *testing.T) {
	p := Default()
	p.Blacklist = []string{"secret", "podcast"}
	cases := []struct {
		text string
		want bool
	}{
		{"♫ The Daily Podcast · NYT  ━●──── 1:21/5:16", true},
		{"♫ Secret Garden · Someone", true},
		{"♫ Summer on Shanyin Road · Li Zhi", false},
		{"online", false},
	}
	for _, c := range cases {
		if got := p.Blocked(c.text); got != c.want {
			t.Errorf("Blocked(%q) = %v, want %v", c.text, got, c.want)
		}
	}
	if Default().Blocked("anything") {
		t.Error("default policy (no blacklist) must block nothing")
	}
	q := Default()
	q.Blacklist = []string{""}
	if q.Blocked("anything") {
		t.Error("an empty blacklist entry must not match everything")
	}
}

func TestIdleStats(t *testing.T) {
	p := Default()
	p.Online = "today {merged} MRs · +{added} −{deleted}"
	p.Offline = "away · opened {opened}"
	p.Weekend = "weekend · {merged}/{merged}"
	stats := DayStats{Merged: 21, Opened: 26, Added: 46107, Deleted: 40401}
	cases := []struct {
		name   string
		moment Moment
		want   string
	}{
		{"online", Moment{Now: dayAt(time.Monday, 14), Active: true, Stats: stats}, "today 21 MRs · +46107 −40401"},
		{"offline", Moment{Now: dayAt(time.Monday, 14), Stats: stats}, "away · opened 26"},
		{"weekend", Moment{Now: dayAt(time.Saturday, 14), Active: true, Stats: stats}, "weekend · 21/21"},
		{"all shown counts zero hides the text", Moment{Now: dayAt(time.Monday, 14), Active: true}, ""},
		{"one nonzero count keeps the zeros", Moment{Now: dayAt(time.Monday, 14), Active: true, Stats: DayStats{Merged: 1}}, "today 1 MRs · +0 −0"},
		{"only shown placeholders count", Moment{Now: dayAt(time.Monday, 14), Stats: DayStats{Merged: 21}}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compose(tc.moment); got != tc.want {
				t.Errorf("Compose() = %q, want %q", got, tc.want)
			}
			if got := p.Preview(tc.moment); got != tc.want {
				t.Errorf("Preview() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestUsesStats(t *testing.T) {
	cases := []struct {
		name   string
		policy Policy
		want   bool
	}{
		{"defaults", Default(), false},
		{"online", Policy{Online: "today {merged}"}, true},
		{"offline", Policy{Offline: "away {opened}"}, true},
		{"weekend", Policy{Weekend: "+{added} −{deleted}"}, true},
		{"literal braces", Policy{Online: "{on a break}"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.UsesStats(); got != tc.want {
				t.Errorf("UsesStats() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWeekendInTimezone(t *testing.T) {
	p := Default()
	zone, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name   string
		moment Moment
		want   string
	}{
		{"Friday UTC is Saturday locally", Moment{Now: dayAt(time.Friday, 18).In(zone), Active: true}, p.Weekend},
		{"Sunday UTC is Monday locally", Moment{Now: dayAt(time.Sunday, 18).In(zone), Active: true}, p.Online},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := p.Compose(tc.moment); got != tc.want {
				t.Errorf("Compose() = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestNeedsStats(t *testing.T) {
	p := Default()
	p.Online, p.Offline, p.Weekend = "online {merged}", "away", "weekend {added}"
	cases := []struct {
		name string
		m    Moment
		want bool
	}{
		{"weekday active uses online", Moment{Now: dayAt(time.Monday, 14), Active: true}, true},
		{"weekday away uses plain offline", Moment{Now: dayAt(time.Monday, 14)}, false},
		{"weekend uses weekend", Moment{Now: dayAt(time.Saturday, 14), Active: true}, true},
	}
	for _, c := range cases {
		if got := p.NeedsStats(c.m); got != c.want {
			t.Errorf("%s: NeedsStats() = %v, want %v", c.name, got, c.want)
		}
	}
}
