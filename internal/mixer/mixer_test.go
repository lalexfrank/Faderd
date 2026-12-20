package mixer

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"testing"
	"time"

	"faderd/internal/apps"
	"faderd/internal/audio"
	"faderd/internal/config"
	"faderd/internal/focus"
	"faderd/internal/procinfo"
)

// ---- fakes ----

type fakeProcs map[int]*procinfo.Info

func (f fakeProcs) Get(pid int) *procinfo.Info { return f[pid] }
func (f fakeProcs) SteamAppID(pid int) string {
	for i := 0; i < 64 && f[pid] != nil; i++ {
		if f[pid].SteamAppID != "" {
			return f[pid].SteamAppID
		}
		pid = f[pid].PPID
	}
	return ""
}
func (f fakeProcs) IsAncestor(anc, pid int) bool {
	for i := 0; i < 64 && f[pid] != nil; i++ {
		if f[pid].PPID == anc {
			return true
		}
		pid = f[pid].PPID
	}
	return false
}
func (f fakeProcs) Names(pid int) []string {
	if f[pid] == nil {
		return nil
	}
	return []string{strings.ToLower(f[pid].Comm)}
}

type fakeApps map[string]*apps.App

func (f fakeApps) Get(id string) *apps.App { return f[strings.TrimSuffix(id, ".desktop")] }

type call struct {
	what string
	v    float64
}

type fakeBackend struct{ calls []call }

func (b *fakeBackend) SetStreamVolume(i uint32, ch int, v float64) error {
	b.calls = append(b.calls, call{fmt.Sprintf("stream%d", i), v})
	return nil
}
func (b *fakeBackend) SetMaster(v float64) error {
	b.calls = append(b.calls, call{"master", v})
	return nil
}
func (b *fakeBackend) SetMic(v float64) error { b.calls = append(b.calls, call{"mic", v}); return nil }
func (b *fakeBackend) take() []string {
	var out []string
	for _, c := range b.calls {
		out = append(out, fmt.Sprintf("%s=%.2f", c.what, c.v))
	}
	sort.Strings(out)
	b.calls = nil
	return out
}

// ---- world ----
//
//  pid 10  brave (app-brave-browser unit), 11 its audio child
//  pid 20  spotify flatpak (app-flatpak-com.spotify.Client scope)
//  pid 30  steam client (app-steam unit), 31 reaper AppId=1245620, 32 wine audio
//  pid 40  discord, launched from a terminal (no app unit)
//  pid 50  mpv

func world() (fakeProcs, fakeApps) {
	p := fakeProcs{
		10: {PID: 10, PPID: 1, Comm: "brave", Unit: "app-brave-browser@1.service"},
		11: {PID: 11, PPID: 10, Comm: "brave", Unit: "app-brave-browser@1.service"},
		20: {PID: 20, PPID: 1, Comm: "spotify", Unit: "app-flatpak-com.spotify.Client-99.scope"},
		30: {PID: 30, PPID: 1, Comm: "steam", Unit: "app-steam@2.service"},
		31: {PID: 31, PPID: 30, Comm: "reaper", Unit: "app-steam@2.service", SteamAppID: "1245620"},
		32: {PID: 32, PPID: 31, Comm: "wine64-preload", Unit: "app-steam@2.service"},
		40: {PID: 40, PPID: 1, Comm: "discord"},
		50: {PID: 50, PPID: 1, Comm: "mpv"},
	}
	a := fakeApps{
		"brave-browser":      {ID: "brave-browser", Name: "Brave", Binaries: []string{"brave"}},
		"com.spotify.Client": {ID: "com.spotify.Client", Name: "Spotify", Flatpak: "com.spotify.Client"},
		"steam":              {ID: "steam", Name: "Steam", Binaries: []string{"steam"}},
		"Elden Ring":         {ID: "Elden Ring", Name: "ELDEN RING", SteamAppID: "1245620"},
		"discord":            {ID: "discord", Name: "Discord", Binaries: []string{"discord"}},
	}
	return p, a
}

var streams = []audio.Stream{
	{Index: 1, Name: "Brave", Binary: "brave", PID: 11, Channels: 2},
	{Index: 2, Name: "Spotify", Binary: "spotify", PID: 20, Channels: 2},
	{Index: 3, Name: "ELDEN RING", Binary: "wine64-preloader", PID: 32, Channels: 2},
	{Index: 4, Name: "discord", Binary: "Discord", PID: 40, Channels: 2},
	{Index: 5, Name: "mpv", Binary: "mpv", PID: 50, Channels: 2},
}

func cfgWith(sliders ...[]string) config.Config {
	c := config.Default()
	c.Sliders = nil
	for _, t := range sliders {
		c.Sliders = append(c.Sliders, config.Slider{Targets: t})
	}
	_ = c.Normalize()
	return c
}

func TestMatchApp(t *testing.T) {
	p, a := world()
	id := func(i int) *Identity { return identify(streams[i], p) }
	cases := []struct {
		app    string
		stream int
		want   bool
	}{
		{"brave-browser", 0, true},      // via app unit (and binary)
		{"com.spotify.Client", 1, true}, // flatpak via scope
		{"Elden Ring", 2, true},         // Steam AppID via reaper
		{"steam", 2, false},             // game audio never goes to the Steam client
		{"Elden Ring", 0, false},        // a game shortcut never grabs non-game audio
		{"discord", 3, true},            // binary name, no unit, case-insensitive
		{"brave-browser", 4, false},
	}
	for _, c := range cases {
		if got := matchApp(a[c.app], id(c.stream)); got != c.want {
			t.Errorf("matchApp(%s, %s) = %v, want %v", c.app, streams[c.stream].Name, got, c.want)
		}
	}
	if !matchProc("MPV.exe", id(4)) || !matchProc("wine64-preloader", id(2)) || matchProc("vlc", id(4)) {
		t.Error("matchProc wrong")
	}
}

func TestMatchFocused(t *testing.T) {
	p, a := world()
	id := func(i int) *Identity { return identify(streams[i], p) }
	brave := focus.Window{PID: 10, Class: "brave-browser", DesktopFile: "brave-browser"}
	game := focus.Window{PID: 9999, Class: "steam_app_1245620"} // pid KWin may not resolve; class is enough
	steamUI := focus.Window{PID: 30, Class: "steam"}

	if !matchFocused(brave, id(0), p, a) {
		t.Error("brave window should own its child's audio stream")
	}
	if matchFocused(brave, id(1), p, a) {
		t.Error("brave window must not own spotify")
	}
	if !matchFocused(game, id(2), p, a) {
		t.Error("steam_app_ class should match the game's stream")
	}
	if matchFocused(steamUI, id(2), p, a) {
		t.Error("focusing the Steam client must not grab game audio")
	}
	if matchFocused(game, id(0), p, a) {
		t.Error("a game window must not grab browser audio")
	}
}

func TestClaimPrecedence(t *testing.T) {
	p, a := world()
	targets := cfgWith(
		[]string{"master"},
		[]string{"app:brave-browser", "proc:mpv"},
		[]string{"games"},
		[]string{"rest"},
		[]string{"focused"},
	).ParsedTargets()
	type want struct {
		owners []int
		all    []int
	}
	cases := map[int]want{
		0: {[]int{1}, []int{1, 4}}, // brave, focused
		1: {[]int{3}, []int{3}},    // spotify -> rest
		2: {[]int{2}, []int{2}},    // game -> games
		3: {[]int{3}, []int{3}},    // discord -> rest
		4: {[]int{1}, []int{1}},    // mpv explicit by process
	}
	for i, w := range cases {
		focused := i == 0
		owners, all := claim(targets, identify(streams[i], p), a, focused)
		if fmt.Sprint(owners) != fmt.Sprint(w.owners) || fmt.Sprint(all) != fmt.Sprint(w.all) {
			t.Errorf("%s: owners=%v all=%v, want %v %v", streams[i].Name, owners, all, w.owners, w.all)
		}
	}
	// with no games slider, games fall through to rest
	targets = cfgWith([]string{"rest"}).ParsedTargets()
	if owners, _ := claim(targets, identify(streams[2], p), a, false); fmt.Sprint(owners) != "[0]" {
		t.Errorf("game without games slider: %v", owners)
	}
}

func TestMixerFlow(t *testing.T) {
	p, a := world()
	b := &fakeBackend{}
	cfg := cfgWith(
		[]string{"master"},
		[]string{"app:com.spotify.Client"},
		[]string{"focused"},
		[]string{"rest"},
	)
	m := New(cfg, b, p, a)
	m.OnStreams(streams[:2]) // brave, spotify: no readings yet, nothing applied
	if got := b.take(); len(got) != 0 {
		t.Fatalf("applied before any reading: %v", got)
	}

	t0 := time.Unix(1000, 0)
	m.OnFocus(focus.Window{PID: 10, Class: "brave-browser"})
	m.OnValues([]float64{0.8, 0.5, 0.3, 0.6}, t0)
	// first reading: everything gets the hardware position, but the focused
	// slider leaves the focused app alone
	if got := strings.Join(b.take(), " "); got != "master=0.80 stream1=0.60 stream2=0.50" {
		t.Fatalf("first reading: %s", got)
	}

	// jitter under the threshold does nothing
	m.OnValues([]float64{0.805, 0.5, 0.3, 0.6}, t0.Add(time.Second))
	if got := b.take(); len(got) != 0 {
		t.Fatalf("jitter applied: %v", got)
	}

	// moving the focused slider now drives brave (the focused app)
	m.OnValues([]float64{0.805, 0.5, 0.1, 0.6}, t0.Add(2*time.Second))
	if got := strings.Join(b.take(), " "); got != "stream1=0.10" {
		t.Fatalf("focused move: %s", got)
	}

	// alt-tab to spotify: no volume change by itself
	m.OnFocus(focus.Window{PID: 20, Class: "spotify"})
	if got := b.take(); len(got) != 0 {
		t.Fatalf("focus change applied volumes: %v", got)
	}
	m.OnValues([]float64{0.805, 0.5, 0.2, 0.6}, t0.Add(3*time.Second))
	if got := strings.Join(b.take(), " "); got != "stream2=0.20" {
		t.Fatalf("focused move after alt-tab: %s", got)
	}

	// a new stream picks up its owner's position immediately
	m.OnStreams(append(streams[:2:2], streams[4]))
	if got := strings.Join(b.take(), " "); got != "stream5=0.60" {
		t.Fatalf("new stream: %s", got)
	}

	// ends snap so you can always reach 0% and 100%
	m.OnValues([]float64{0.995, 0.5, 0.2, 0.6}, t0.Add(4*time.Second))
	if got := strings.Join(b.take(), " "); got != "master=1.00" {
		t.Fatalf("snap: %s", got)
	}

	// config change: spotify moves to slider 1 and gets its position at once
	cfg.Sliders[0].Targets = []string{"master", "app:com.spotify.Client"}
	cfg.Sliders[1].Targets = []string{}
	m.OnConfig(cfg)
	got := b.take()
	if !contains(got, "stream2=1.00") || contains(got, "stream2=0.50") {
		t.Fatalf("config change: %v", got)
	}

	snap := m.Snapshot()
	if len(snap.Sliders) != 4 || !snap.Sliders[0].Known || math.Abs(snap.Sliders[0].Value-1) > 1e-9 {
		t.Fatalf("snapshot sliders: %+v", snap.Sliders)
	}
	if fmt.Sprint(snap.Sliders[0].Controls) != "[Spotify]" {
		t.Errorf("slider 1 controls %v", snap.Sliders[0].Controls)
	}
}

func TestInvert(t *testing.T) {
	p, a := world()
	b := &fakeBackend{}
	cfg := cfgWith([]string{"master"})
	cfg.Invert = true
	m := New(cfg, b, p, a)
	m.OnValues([]float64{0.25}, time.Now())
	if got := strings.Join(b.take(), " "); got != "master=0.75" {
		t.Fatalf("invert: %s", got)
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// Chrome's launcher is a wrapper script, so its binary never matches by name;
// and when Chrome is started from another app (a link in Discord) it inherits
// that app's desktop unit. Electron apps also call themselves "Chromium".
func TestChromeAndElectron(t *testing.T) {
	p := fakeProcs{
		60: {PID: 60, PPID: 1, Comm: "chrome", ExePath: "/opt/google/chrome/chrome", Unit: "app-discord@3.service"},
		61: {PID: 61, PPID: 1, Comm: "chrome", ExePath: "/opt/google/chrome/chrome"}, // session-restored: no unit
		70: {PID: 70, PPID: 1, Comm: "Discord", ExePath: "/opt/discord/Discord", Unit: "app-discord@3.service"},
	}
	a := fakeApps{
		"google-chrome": {ID: "google-chrome", Name: "Google Chrome", Binaries: []string{"google-chrome-stable"}, ExeDirs: []string{"/opt/google/chrome"}},
		"chromium":      {ID: "chromium", Name: "Chromium", Binaries: []string{"chromium"}, ExeDirs: []string{"/usr/lib/chromium"}},
		"discord":       {ID: "discord", Name: "Discord", Binaries: []string{"discord"}},
	}
	targets := cfgWith(
		[]string{"app:chromium", "app:google-chrome"},
		[]string{"app:discord"},
		[]string{"rest"},
	).ParsedTargets()
	cases := []struct {
		name string
		s    audio.Stream
		want string
	}{
		{"chrome opened from a Discord link", audio.Stream{Index: 1, AppName: "Google Chrome", Binary: "chrome", PID: 60}, "[0]"},
		{"chrome without a desktop unit", audio.Stream{Index: 2, AppName: "Google Chrome", Binary: "chrome", PID: 61}, "[0]"},
		{"discord calling itself Chromium", audio.Stream{Index: 3, AppName: "Chromium", Binary: "Discord", PID: 70}, "[1]"},
	}
	for _, c := range cases {
		owners, _ := claim(targets, identify(c.s, p), a, false)
		if fmt.Sprint(owners) != c.want {
			t.Errorf("%s: owners %v, want %s", c.name, owners, c.want)
		}
	}
	// Plasma launched Chrome as com.google.Chrome while the picked app is
	// google-chrome.desktop: the install dir still matches
	p[62] = &procinfo.Info{PID: 62, PPID: 1, Comm: "chrome", ExePath: "/opt/google/chrome/chrome", Unit: "app-com.google.Chrome-2731.scope"}
	if owners, _ := claim(targets, identify(audio.Stream{Index: 4, AppName: "Google Chrome", Binary: "chrome", PID: 62}, p), a, false); fmt.Sprint(owners) != "[0]" {
		t.Errorf("chrome with com.google.Chrome unit: owners %v", owners)
	}
	// with no install dir known, the exact app name is a weak fallback...
	a["google-chrome"] = &apps.App{ID: "google-chrome", Name: "Google Chrome", Binaries: []string{"google-chrome-stable"}}
	if owners, _ := claim(targets, identify(audio.Stream{Index: 4, AppName: "Google Chrome", Binary: "chrome", PID: 62}, p), a, false); fmt.Sprint(owners) != "[0]" {
		t.Errorf("chrome by app name: owners %v", owners)
	}
	// ...but "Chromium" from an Electron app doesn't count
	if owners, _ := claim(targets, identify(audio.Stream{Index: 5, AppName: "Chromium", Binary: "obsidian", PID: 999}, p), a, false); fmt.Sprint(owners) != "[2]" {
		t.Errorf("electron app: owners %v, want rest", owners)
	}

	// proc: targets may still use the display name shown in the streams panel
	if !matchProc("Google Chrome", identify(cases[1].s, p)) {
		t.Error("proc target should match application.name")
	}
}
