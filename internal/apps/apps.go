// Package apps discovers installed desktop applications (including Flatpaks
// and Steam game shortcuts) so they can be picked as slider targets.
package apps

import (
	"bufio"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

// App is an installed application.
type App struct {
	ID         string   `json:"id"` // desktop file id without ".desktop"
	Name       string   `json:"name"`
	Categories []string `json:"categories,omitempty"`
	Likely     bool     `json:"likely"` // probably makes sound
	SteamAppID string   `json:"steam,omitempty"`
	Flatpak    string   `json:"flatpak,omitempty"`
	HasIcon    bool     `json:"icon"`

	Binaries []string `json:"-"` // lowercased executable basenames from Exec/TryExec
	ExeDirs  []string `json:"-"` // real install dirs of the Exec program, e.g. /opt/google/chrome
	WMClass  string   `json:"-"` // lowercased StartupWMClass
	IconPath string   `json:"-"`
}

// Index is a scanned set of apps.
type Index struct {
	dirs []string
	mu   sync.RWMutex
	byID map[string]*App
	list []*App
}

// DefaultDataDirs returns XDG data dirs plus Flatpak export dirs, most
// specific first.
func DefaultDataDirs() []string {
	home, _ := os.UserHomeDir()
	var dirs []string
	if d := os.Getenv("XDG_DATA_HOME"); d != "" {
		dirs = append(dirs, d)
	} else if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local/share"))
	}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local/share/flatpak/exports/share"))
	}
	dirs = append(dirs, "/var/lib/flatpak/exports/share")
	sys := os.Getenv("XDG_DATA_DIRS")
	if sys == "" {
		sys = "/usr/local/share:/usr/share"
	}
	dirs = append(dirs, strings.Split(sys, ":")...)
	seen := map[string]bool{}
	out := dirs[:0]
	for _, d := range dirs {
		d = filepath.Clean(d)
		if d != "." && !seen[d] {
			seen[d] = true
			out = append(out, d)
		}
	}
	return out
}

// NewIndex scans the given data dirs.
func NewIndex(dirs []string) *Index {
	ix := &Index{dirs: dirs}
	ix.Rescan()
	return ix
}

// Rescan re-reads all .desktop files.
func (ix *Index) Rescan() {
	byID := map[string]*App{}
	for _, d := range ix.dirs {
		root := filepath.Join(d, "applications")
		_ = filepath.WalkDir(root, func(path string, de fs.DirEntry, err error) error {
			if err != nil || de.IsDir() || !strings.HasSuffix(path, ".desktop") {
				return nil
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return nil
			}
			id := strings.TrimSuffix(strings.ReplaceAll(rel, string(filepath.Separator), "-"), ".desktop")
			if _, dup := byID[id]; dup {
				return nil // earlier dirs win (user overrides)
			}
			if id == "faderd" {
				return nil // our own launcher isn't a target
			}
			app, hidden := parseDesktop(path, id)
			if hidden {
				byID[id] = nil // hides the same id in later dirs
				return nil
			}
			if app != nil {
				byID[id] = app
			}
			return nil
		})
	}
	var list []*App
	for id, a := range byID {
		if a == nil {
			delete(byID, id)
			continue
		}
		if p := findIcon(ix.dirs, a.IconPath); p != "" {
			a.IconPath, a.HasIcon = p, true
		} else {
			a.IconPath = ""
		}
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool {
		return strings.ToLower(list[i].Name) < strings.ToLower(list[j].Name)
	})
	ix.mu.Lock()
	ix.byID, ix.list = byID, list
	ix.mu.Unlock()
}

// Get returns an app by desktop id (with or without ".desktop").
func (ix *Index) Get(id string) *App {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	return ix.byID[strings.TrimSuffix(id, ".desktop")]
}

// List returns apps sorted by name; likely-audio apps only unless all is set.
func (ix *Index) List(all bool) []*App {
	ix.mu.RLock()
	defer ix.mu.RUnlock()
	out := make([]*App, 0, len(ix.list))
	for _, a := range ix.list {
		if all || a.Likely {
			out = append(out, a)
		}
	}
	return out
}

var likelyCategories = map[string]bool{
	"AudioVideo": true, "Audio": true, "Video": true, "Music": true, "Player": true,
	"Game": true, "WebBrowser": true, "InstantMessaging": true, "Chat": true,
	"VideoConference": true, "Telephony": true, "Recorder": true, "Midi": true,
}

var steamRun = regexp.MustCompile(`steam://(?:rungameid|run)/(\d+)`)

// parseDesktop reads the [Desktop Entry] group. hidden means the entry
// exists but must not be shown (and masks lower-priority copies).
func parseDesktop(path, id string) (app *App, hidden bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false
	}
	defer f.Close()

	kv := map[string]string{}
	in := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		if line[0] == '[' {
			if in {
				break
			}
			in = line == "[Desktop Entry]"
			continue
		}
		if !in {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		if _, exists := kv[k]; !exists {
			kv[k] = strings.TrimSpace(v)
		}
	}
	if kv["Type"] != "Application" || kv["Name"] == "" {
		return nil, false
	}
	if kv["Hidden"] == "true" || kv["NoDisplay"] == "true" {
		return nil, true
	}
	if only := kv["OnlyShowIn"]; only != "" && !listHas(only, "KDE") {
		return nil, true
	}
	if listHas(kv["NotShowIn"], "KDE") {
		return nil, true
	}

	a := &App{
		ID:       id,
		Name:     kv["Name"],
		WMClass:  strings.ToLower(kv["StartupWMClass"]),
		Flatpak:  kv["X-Flatpak"],
		IconPath: kv["Icon"],
	}
	for _, c := range strings.Split(kv["Categories"], ";") {
		if c = strings.TrimSpace(c); c != "" {
			a.Categories = append(a.Categories, c)
			if likelyCategories[c] {
				a.Likely = true
			}
		}
	}
	bins, flatpakID, steamID, prog := parseExec(kv["Exec"])
	if a.Flatpak == "" {
		a.Flatpak = flatpakID
	}
	a.SteamAppID = steamID
	if a.SteamAppID != "" {
		a.Likely = true
	}
	if te := kv["TryExec"]; te != "" {
		bins = appendUnique(bins, strings.ToLower(filepath.Base(te)))
	}
	if a.Flatpak == "" {
		a.Binaries = bins
		// Launchers are often symlinks or wrapper scripts (google-chrome-stable
		// runs /opt/google/chrome/chrome), so also remember where the program
		// really lives; any process running from there belongs to this app.
		for _, p := range []string{prog, kv["TryExec"]} {
			for _, d := range exeDirs(p) {
				a.ExeDirs = appendUnique(a.ExeDirs, d)
			}
		}
	}
	return a, false
}

// exeDirs resolves a program (absolute or on PATH) through symlinks and
// returns the directories it really runs from. A small launcher script is
// followed through its "exec /absolute/path" line too: the AUR google-chrome
// package's /usr/bin/google-chrome-stable runs /opt/google/chrome/google-chrome.
// Shared directories like /usr/bin are left out, since they'd match unrelated
// programs.
func exeDirs(prog string) []string {
	if prog == "" {
		return nil
	}
	path := prog
	if !filepath.IsAbs(path) {
		lp, err := exec.LookPath(prog)
		if err != nil {
			return nil
		}
		path = lp
	}
	var out []string
	for hop := 0; hop < 3 && path != ""; hop++ {
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			break
		}
		if d := filepath.Dir(real); !isShared(d) {
			out = appendUnique(out, d)
		}
		path = scriptExecTarget(real)
	}
	return out
}

var execLine = regexp.MustCompile(`(?m)^[ \t]*exec[ \t]+(?:-a[ \t]+\S+[ \t]+)?["']?(/[^\s"'$;|&]+)`)

// scriptExecTarget returns the absolute program a shell script execs, if any.
func scriptExecTarget(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 16*1024)
	n, _ := f.Read(buf)
	buf = buf[:n]
	if !strings.HasPrefix(string(buf), "#!") {
		return ""
	}
	if m := execLine.FindSubmatch(buf); m != nil {
		return string(m[1])
	}
	return ""
}

func isShared(dir string) bool {
	if sharedDirs[dir] {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && (dir == filepath.Join(home, ".local/bin") || dir == filepath.Join(home, "bin")) {
		return true
	}
	return false
}

var sharedDirs = map[string]bool{
	"/": true, "/bin": true, "/sbin": true, "/usr": true, "/usr/bin": true, "/usr/sbin": true,
	"/usr/local": true, "/usr/local/bin": true, "/usr/local/sbin": true, "/usr/lib": true,
	"/usr/lib64": true, "/usr/libexec": true, "/usr/games": true, "/opt": true, "/snap/bin": true,
}

// parseExec pulls executable names, a Flatpak app id, a Steam AppID and the
// program itself out of an Exec= line.
func parseExec(exec string) (bins []string, flatpakID, steamID, prog string) {
	if m := steamRun.FindStringSubmatch(exec); m != nil {
		steamID = m[1]
	}
	toks := splitArgs(exec)
	i := 0
	if i < len(toks) && filepath.Base(toks[i]) == "env" {
		i++
		for i < len(toks) && (strings.HasPrefix(toks[i], "-") || strings.Contains(toks[i], "=")) {
			i++
		}
	}
	if i >= len(toks) {
		return nil, "", steamID, ""
	}
	first := strings.ToLower(filepath.Base(toks[i]))
	if first == "flatpak" {
		for j := i + 1; j < len(toks); j++ {
			if toks[j] == "run" {
				for k := j + 1; k < len(toks); k++ {
					if !strings.HasPrefix(toks[k], "-") && !strings.HasPrefix(toks[k], "@@") {
						return nil, toks[k], steamID, ""
					}
				}
			}
		}
		return nil, "", steamID, ""
	}
	if steamID != "" {
		return nil, "", steamID, "" // "steam steam://rungameid/N": the binary is the Steam client
	}
	return []string{first}, "", "", toks[i]
}

func splitArgs(s string) []string {
	var out []string
	var cur strings.Builder
	quote := byte(0)
	has := false
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0 && c == '\\' && i+1 < len(s):
			i++
			cur.WriteByte(s[i])
		case quote != 0 && c == quote:
			quote = 0
		case quote == 0 && (c == '"' || c == '\''):
			quote, has = c, true
		case quote == 0 && (c == ' ' || c == '\t'):
			if has || cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
				has = false
			}
		default:
			cur.WriteByte(c)
		}
	}
	if has || cur.Len() > 0 {
		out = append(out, cur.String())
	}
	// drop field codes like %U, %f
	clean := out[:0]
	for _, t := range out {
		if len(t) == 2 && t[0] == '%' {
			continue
		}
		clean = append(clean, t)
	}
	return clean
}

func listHas(list, item string) bool {
	for _, v := range strings.Split(list, ";") {
		if strings.TrimSpace(v) == item {
			return true
		}
	}
	return false
}

func appendUnique(list []string, s string) []string {
	if s == "" {
		return list
	}
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

var iconSizes = []string{"scalable", "256x256", "128x128", "96x96", "64x64", "48x48", "32x32", "24x24", "16x16"}

// findIcon resolves an Icon= value to a file: absolute paths as-is, otherwise
// hicolor, Breeze and pixmaps in each data dir.
func findIcon(dirs []string, name string) string {
	if name == "" {
		return ""
	}
	if filepath.IsAbs(name) {
		if fileExists(name) && isImage(name) {
			return name
		}
		return ""
	}
	base := strings.TrimSuffix(strings.TrimSuffix(name, ".png"), ".svg")
	for _, d := range dirs {
		for _, size := range iconSizes {
			for _, ext := range []string{".svg", ".png"} {
				p := filepath.Join(d, "icons/hicolor", size, "apps", base+ext)
				if fileExists(p) {
					return p
				}
			}
		}
		for _, theme := range []string{"breeze", "breeze-dark"} {
			for _, size := range []string{"48", "64", "32", "22"} {
				p := filepath.Join(d, "icons", theme, "apps", size, base+".svg")
				if fileExists(p) {
					return p
				}
			}
		}
		for _, ext := range []string{".svg", ".png"} {
			p := filepath.Join(d, "pixmaps", base+ext)
			if fileExists(p) {
				return p
			}
		}
	}
	return ""
}

func isImage(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".png", ".svg", ".jpg", ".jpeg", ".webp":
		return true
	}
	return false
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
