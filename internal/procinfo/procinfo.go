// Package procinfo reads what faderd needs to know about a process from /proc:
// its names, parent, desktop app unit (from the cgroup) and Steam AppID.
package procinfo

import (
	"bytes"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Info is a snapshot of one process.
type Info struct {
	PID        int
	PPID       int
	Comm       string   // kernel name, max 15 chars
	Exe        string   // basename of the executable
	ExePath    string   // full path of the executable
	Args       []string // command line
	Unit       string   // desktop app unit, unescaped, e.g. "app-org.kde.kate@a1.service"
	SteamAppID string   // from SteamAppId/SteamGameId in the environment
}

// Reader caches /proc lookups briefly; streams are re-resolved on every
// audio event and the same PIDs come up repeatedly.
type Reader struct {
	Root  string
	TTL   time.Duration
	mu    sync.Mutex
	cache map[int]entry
}

type entry struct {
	info *Info
	at   time.Time
}

// NewReader reads from root (normally "/proc").
func NewReader(root string) *Reader {
	return &Reader{Root: root, TTL: 5 * time.Second, cache: map[int]entry{}}
}

// Get returns the process, or nil if it doesn't exist (or isn't readable).
func (r *Reader) Get(pid int) *Info {
	if pid <= 0 {
		return nil
	}
	now := time.Now()
	r.mu.Lock()
	if e, ok := r.cache[pid]; ok && now.Sub(e.at) < r.TTL {
		r.mu.Unlock()
		return e.info
	}
	r.mu.Unlock()

	info := r.read(pid)
	r.mu.Lock()
	if len(r.cache) > 4096 {
		r.cache = map[int]entry{}
	}
	r.cache[pid] = entry{info: info, at: now}
	r.mu.Unlock()
	return info
}

func (r *Reader) read(pid int) *Info {
	dir := filepath.Join(r.Root, strconv.Itoa(pid))
	stat, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return nil
	}
	info := &Info{PID: pid}
	// "pid (comm) state ppid ...": comm may contain spaces and parens.
	s := string(stat)
	lp, rp := strings.IndexByte(s, '('), strings.LastIndexByte(s, ')')
	if lp < 0 || rp < lp {
		return nil
	}
	info.Comm = s[lp+1 : rp]
	fields := strings.Fields(s[rp+1:])
	if len(fields) >= 2 {
		info.PPID, _ = strconv.Atoi(fields[1])
	}
	if exe, err := os.Readlink(filepath.Join(dir, "exe")); err == nil {
		info.ExePath = strings.TrimSuffix(exe, " (deleted)")
		info.Exe = filepath.Base(info.ExePath)
	}
	if cmd, err := os.ReadFile(filepath.Join(dir, "cmdline")); err == nil {
		for _, a := range bytes.Split(bytes.TrimRight(cmd, "\x00"), []byte{0}) {
			info.Args = append(info.Args, string(a))
		}
	}
	if cg, err := os.ReadFile(filepath.Join(dir, "cgroup")); err == nil {
		info.Unit = AppUnit(string(cg))
	}
	if env, err := os.ReadFile(filepath.Join(dir, "environ")); err == nil {
		info.SteamAppID = steamFromEnv(env)
	}
	return info
}

// AppUnit extracts the innermost "app-*.service" or "app-*.scope" unit from
// /proc/<pid>/cgroup contents, with systemd escapes (\x2d) decoded.
func AppUnit(cgroup string) string {
	unit := ""
	for _, line := range strings.Split(cgroup, "\n") {
		parts := strings.SplitN(line, ":", 3)
		if len(parts) != 3 {
			continue
		}
		for _, seg := range strings.Split(parts[2], "/") {
			if strings.HasPrefix(seg, "app-") && (strings.HasSuffix(seg, ".service") || strings.HasSuffix(seg, ".scope")) {
				unit = seg
			}
		}
	}
	return Unescape(unit)
}

// Unescape decodes systemd unit-name escapes like "\x2d".
func Unescape(s string) string {
	if !strings.Contains(s, `\x`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) && s[i+1] == 'x' {
			if n, err := strconv.ParseUint(s[i+2:i+4], 16, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

func steamFromEnv(env []byte) string {
	var appID, gameID string
	for _, kv := range bytes.Split(env, []byte{0}) {
		switch {
		case bytes.HasPrefix(kv, []byte("SteamAppId=")):
			appID = string(kv[len("SteamAppId="):])
		case bytes.HasPrefix(kv, []byte("SteamGameId=")):
			gameID = string(kv[len("SteamGameId="):])
		}
	}
	if appID != "" && appID != "0" {
		return appID
	}
	if gameID != "" && gameID != "0" {
		return gameID
	}
	return ""
}

// SteamAppID returns the Steam AppID a process belongs to: from its own
// environment, or from an ancestor "reaper SteamLaunch AppId=N" process.
func (r *Reader) SteamAppID(pid int) string {
	for depth := 0; pid > 1 && depth < 64; depth++ {
		info := r.Get(pid)
		if info == nil {
			return ""
		}
		if info.SteamAppID != "" {
			return info.SteamAppID
		}
		if id := reaperAppID(info.Args); id != "" {
			return id
		}
		pid = info.PPID
	}
	return ""
}

func reaperAppID(args []string) string {
	launch := false
	for _, a := range args {
		if a == "SteamLaunch" {
			launch = true
		}
		if launch && strings.HasPrefix(a, "AppId=") {
			if id := strings.TrimPrefix(a, "AppId="); id != "" && id != "0" {
				return id
			}
		}
		if a == "--" {
			break
		}
	}
	return ""
}

// IsAncestor reports whether anc is pid's parent, grandparent, and so on.
func (r *Reader) IsAncestor(anc, pid int) bool {
	if anc <= 1 || pid <= 1 || anc == pid {
		return false
	}
	for depth := 0; pid > 1 && depth < 64; depth++ {
		info := r.Get(pid)
		if info == nil {
			return false
		}
		if info.PPID == anc {
			return true
		}
		pid = info.PPID
	}
	return false
}

// Names returns the lowercased comm and exe names of a process.
func (r *Reader) Names(pid int) []string {
	info := r.Get(pid)
	if info == nil {
		return nil
	}
	var out []string
	for _, n := range []string{info.Comm, info.Exe} {
		n = strings.ToLower(n)
		if n != "" && !contains(out, n) {
			out = append(out, n)
		}
	}
	return out
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
