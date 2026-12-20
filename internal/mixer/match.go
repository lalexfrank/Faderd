package mixer

import (
	"regexp"
	"strings"

	"faderd/internal/apps"
	"faderd/internal/audio"
	"faderd/internal/config"
	"faderd/internal/focus"
	"faderd/internal/procinfo"
)

// Procs is the subset of procinfo.Reader matching needs (faked in tests).
type Procs interface {
	Get(pid int) *procinfo.Info
	SteamAppID(pid int) string
	IsAncestor(anc, pid int) bool
	Names(pid int) []string
}

// Apps is the subset of apps.Index matching needs.
type Apps interface {
	Get(id string) *apps.App
}

// Identity is everything known about who owns a stream.
type Identity struct {
	PID        int
	Names      []string // lowercased binary and process names, also without ".exe"
	Display    string   // lowercased application.name, e.g. "google chrome"
	ExePath    string   // full path of the stream's process
	Unit       string   // desktop app unit from the cgroup
	SteamAppID string
}

func identify(s audio.Stream, p Procs) *Identity {
	id := &Identity{PID: s.PID, Display: strings.ToLower(strings.TrimSpace(s.AppName))}
	add := func(n string) {
		n = strings.ToLower(strings.TrimSpace(n))
		for _, v := range []string{n, strings.TrimSuffix(n, ".exe")} {
			if v != "" && !has(id.Names, v) {
				id.Names = append(id.Names, v)
			}
		}
	}
	// application.name is a display name, and Electron apps all call
	// themselves "Chromium", so it's kept out of Names (used for app matching)
	add(s.Binary)
	add(s.AppID)
	if s.PID > 0 {
		for _, n := range p.Names(s.PID) {
			add(n)
		}
		if info := p.Get(s.PID); info != nil {
			id.Unit = info.Unit
			id.ExePath = info.ExePath
		}
		id.SteamAppID = p.SteamAppID(s.PID)
	}
	return id
}

func has(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// unitHasApp reports whether a systemd app unit belongs to the given desktop
// id, e.g. "app-flatpak-com.spotify.Client-1234.scope" or
// "app-brave-browser@ab12.service".
func unitHasApp(unit, appID string) bool {
	if unit == "" || appID == "" {
		return false
	}
	for _, suffix := range []string{"@", "-", ".service", ".scope"} {
		if strings.Contains(unit, "-"+appID+suffix) {
			return true
		}
	}
	return false
}

// How sure a match is. A desktop unit match is weak: an app launched from
// another app (a link opened from Discord starting Chrome) inherits the
// launcher's unit, so a strong match elsewhere overrides it.
const (
	noMatch = iota
	weakMatch
	strongMatch
)

// appMatch decides whether a stream belongs to an installed app.
func appMatch(app *apps.App, id *Identity) int {
	if app == nil {
		return noMatch
	}
	// Steam games are matched by AppID only, both ways: a game shortcut never
	// grabs non-game audio, and game audio never falls to the Steam client
	// (whose cgroup every game inherits).
	if id.SteamAppID != "" || app.SteamAppID != "" {
		if id.SteamAppID != "" && id.SteamAppID == app.SteamAppID {
			return strongMatch
		}
		return noMatch
	}
	if app.Flatpak != "" && (has(id.Names, strings.ToLower(app.Flatpak)) || unitHasApp(id.Unit, app.Flatpak)) {
		return strongMatch // flatpak creates its own app-flatpak-<id> scope
	}
	for _, b := range app.Binaries {
		if has(id.Names, b) {
			return strongMatch
		}
	}
	for _, d := range app.ExeDirs {
		if id.ExePath != "" && strings.HasPrefix(id.ExePath, d+"/") {
			return strongMatch
		}
	}
	if app.WMClass != "" && has(id.Names, app.WMClass) {
		return strongMatch
	}
	// last segment of reverse-DNS ids: org.kde.elisa -> elisa
	if i := strings.LastIndexByte(app.ID, '.'); i >= 0 && i+1 < len(app.ID) {
		if has(id.Names, strings.ToLower(app.ID[i+1:])) {
			return strongMatch
		}
	} else if has(id.Names, strings.ToLower(app.ID)) {
		return strongMatch
	}
	if unitHasApp(id.Unit, app.ID) {
		return weakMatch
	}
	// The app's own name for its stream, e.g. "Google Chrome". Weak, and never
	// for the generic names every Electron app uses.
	if id.Display != "" && !genericDisplay[id.Display] && id.Display == strings.ToLower(app.Name) {
		return weakMatch
	}
	return noMatch
}

var genericDisplay = map[string]bool{"chromium": true, "electron": true, "webrtc voiceengine": true}

func matchApp(app *apps.App, id *Identity) bool { return appMatch(app, id) != noMatch }

func matchProc(name string, id *Identity) bool {
	name = strings.TrimSuffix(strings.ToLower(name), ".exe")
	return name != "" && (has(id.Names, name) || name == id.Display)
}

var steamAppClass = regexp.MustCompile(`^steam_app_(\d+)$`)

// matchFocused decides whether a stream belongs to the focused window's app.
func matchFocused(w focus.Window, id *Identity, p Procs, ix Apps) bool {
	winSteam := ""
	if m := steamAppClass.FindStringSubmatch(strings.ToLower(w.Class)); m != nil && m[1] != "0" {
		winSteam = m[1]
	} else if w.PID > 0 {
		winSteam = p.SteamAppID(w.PID)
	}
	if winSteam != "" || id.SteamAppID != "" {
		return winSteam != "" && winSteam == id.SteamAppID
	}
	if w.PID > 0 && id.PID > 0 {
		if w.PID == id.PID || p.IsAncestor(w.PID, id.PID) || p.IsAncestor(id.PID, w.PID) {
			return true
		}
		if info := p.Get(w.PID); info != nil && info.Unit != "" && info.Unit == id.Unit {
			return true
		}
	}
	if w.DesktopFile != "" {
		if app := ix.Get(strings.TrimSuffix(w.DesktopFile, ".desktop")); app != nil && matchApp(app, id) {
			return true
		}
	}
	return false
}

// claim works out which sliders control a stream:
//   - explicit: app:/proc: targets that match
//   - otherwise games (for Steam streams), otherwise rest
//   - focused sliders join in when the stream belongs to the focused window
//
// owners excludes focused-only sliders; they're used when a stream first
// appears so alt-tabbing never changes volumes by itself.
func claim(targets [][]config.Target, id *Identity, ix Apps, focused bool) (owners, all []int) {
	var strong, weak, games, rest, focusers []int
	for i, ts := range targets {
		for _, t := range ts {
			switch t.Kind {
			case config.App:
				switch appMatch(ix.Get(t.Value), id) {
				case strongMatch:
					strong = appendInt(strong, i)
				case weakMatch:
					weak = appendInt(weak, i)
				}
			case config.Proc:
				if matchProc(t.Value, id) {
					strong = appendInt(strong, i)
				}
			case config.Games:
				games = appendInt(games, i)
			case config.Rest:
				rest = appendInt(rest, i)
			case config.Focused:
				focusers = appendInt(focusers, i)
			}
		}
	}
	explicit := strong
	if len(explicit) == 0 {
		explicit = weak
	}
	switch {
	case len(explicit) > 0:
		owners = explicit
	case id.SteamAppID != "" && len(games) > 0:
		owners = games
	default:
		owners = rest
	}
	all = append([]int(nil), owners...)
	if focused {
		for _, f := range focusers {
			all = appendInt(all, f)
		}
	}
	return owners, all
}

func appendInt(list []int, n int) []int {
	for _, v := range list {
		if v == n {
			return list
		}
	}
	return append(list, n)
}
