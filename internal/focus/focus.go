// Package focus tracks the focused window on KDE Plasma.
//
// Wayland gives apps no way to see other apps' windows, so faderd loads a tiny
// KWin script over D-Bus. The script calls back into faderd's own D-Bus service
// whenever the active window changes. If KWin restarts, the script is loaded
// again automatically.
package focus

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"

	"github.com/godbus/dbus/v5"
)

// D-Bus names faderd owns. Owning BusName also keeps faderd single-instance.
const (
	BusName    = "io.github.faderd"
	ObjectPath = "/io/github/faderd/Focus"
	Interface  = "io.github.faderd.Focus"
	scriptName = "faderd-focus"
)

// Script is loaded into KWin. It reports the active window's pid, window
// class, desktop file and title; everything is sent as strings so D-Bus types
// can't mismatch.
const Script = `// Loaded by faderd: reports the active window over D-Bus.
function faderdReport(w) {
    if (!w) return;
    callDBus("` + BusName + `", "` + ObjectPath + `", "` + Interface + `", "WindowActivated",
             String(w.pid), String(w.resourceClass || ""), String(w.desktopFileName || ""), String(w.caption || ""));
}
if (workspace.windowActivated) {
    workspace.windowActivated.connect(faderdReport);
    faderdReport(workspace.activeWindow);
} else {
    workspace.clientActivated.connect(faderdReport);
    faderdReport(workspace.activeClient);
}
`

// Window is the focused window as KWin reports it.
type Window struct {
	PID         int    `json:"pid"`
	Class       string `json:"class"`
	DesktopFile string `json:"desktop_file"`
	Caption     string `json:"caption"`
}

// Status is shown in the UI.
type Status struct {
	Available bool    `json:"available"`
	Error     string  `json:"error,omitempty"`
	Window    *Window `json:"window,omitempty"`
}

// ErrAlreadyRunning means another faderd owns the D-Bus name.
var ErrAlreadyRunning = errors.New("faderd is already running")

// Tracker owns faderd's D-Bus service and the KWin script.
type Tracker struct {
	conn    *dbus.Conn
	mu      sync.Mutex
	win     *Window
	loaded  bool
	err     string
	changed chan struct{}
	path    string
}

type busObject struct{ t *Tracker }

// WindowActivated is called by the KWin script.
func (b busObject) WindowActivated(pid, class, desktopFile, caption string) *dbus.Error {
	n, _ := strconv.Atoi(pid)
	b.t.mu.Lock()
	b.t.win = &Window{PID: n, Class: class, DesktopFile: desktopFile, Caption: caption}
	b.t.mu.Unlock()
	select {
	case b.t.changed <- struct{}{}:
	default:
	}
	return nil
}

// Start claims the D-Bus name and loads the KWin script in the background.
func Start(ctx context.Context) (*Tracker, error) {
	conn, err := dbus.ConnectSessionBus()
	if err != nil {
		return nil, fmt.Errorf("session bus: %w", err)
	}
	t := &Tracker{conn: conn, changed: make(chan struct{}, 1)}
	if err := conn.Export(busObject{t}, ObjectPath, Interface); err != nil {
		conn.Close()
		return nil, err
	}
	reply, err := conn.RequestName(BusName, dbus.NameFlagDoNotQueue)
	if err != nil {
		conn.Close()
		return nil, err
	}
	if reply != dbus.RequestNameReplyPrimaryOwner {
		conn.Close()
		return nil, ErrAlreadyRunning
	}
	go t.manageKWin(ctx)
	return t, nil
}

// Changed fires (coalesced) when the focused window changes.
func (t *Tracker) Changed() <-chan struct{} { return t.changed }

// Current returns the focused window, if known.
func (t *Tracker) Current() (Window, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.win == nil {
		return Window{}, false
	}
	return *t.win, true
}

// Status reports whether focus tracking works.
func (t *Tracker) Status() Status {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := Status{Available: t.loaded, Error: t.err}
	if t.win != nil {
		w := *t.win
		s.Window = &w
	}
	return s
}

func (t *Tracker) setLoaded(ok bool, err string) {
	t.mu.Lock()
	t.loaded, t.err = ok, err
	t.mu.Unlock()
}

func (t *Tracker) manageKWin(ctx context.Context) {
	if err := t.conn.AddMatchSignal(
		dbus.WithMatchInterface("org.freedesktop.DBus"),
		dbus.WithMatchMember("NameOwnerChanged"),
		dbus.WithMatchArg(0, "org.kde.KWin"),
	); err != nil {
		log.Printf("focus: can't watch for KWin restarts: %v", err)
	}
	signals := make(chan *dbus.Signal, 8)
	t.conn.Signal(signals)
	defer t.conn.RemoveSignal(signals)

	var hasOwner bool
	if err := t.conn.BusObject().Call("org.freedesktop.DBus.NameHasOwner", 0, "org.kde.KWin").Store(&hasOwner); err == nil && hasOwner {
		t.load()
	} else {
		t.setLoaded(false, "KWin not found on the session bus (focused-window target needs KDE Plasma)")
	}

	for {
		select {
		case <-ctx.Done():
			return
		case sig, ok := <-signals:
			if !ok {
				return
			}
			if sig.Name != "org.freedesktop.DBus.NameOwnerChanged" || len(sig.Body) < 3 {
				continue
			}
			if name, _ := sig.Body[0].(string); name != "org.kde.KWin" {
				continue
			}
			if newOwner, _ := sig.Body[2].(string); newOwner != "" {
				log.Printf("focus: KWin (re)started, loading script")
				t.load()
			} else {
				t.setLoaded(false, "KWin went away")
			}
		}
	}
}

func (t *Tracker) load() {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	if dir == "" {
		dir = os.TempDir()
	}
	t.path = filepath.Join(dir, "faderd-focus.js")
	if err := os.WriteFile(t.path, []byte(Script), 0o600); err != nil {
		t.setLoaded(false, "write KWin script: "+err.Error())
		return
	}
	kwin := t.conn.Object("org.kde.KWin", "/Scripting")
	_ = kwin.Call("org.kde.kwin.Scripting.unloadScript", 0, scriptName).Err // drop a copy left by a previous run

	var id int32
	if err := kwin.Call("org.kde.kwin.Scripting.loadScript", 0, t.path, scriptName).Store(&id); err != nil {
		t.setLoaded(false, "KWin refused the script: "+err.Error())
		return
	}
	if id < 0 {
		t.setLoaded(false, "KWin refused the script (already loaded under another owner?)")
		return
	}
	var lastErr error
	for _, p := range []string{fmt.Sprintf("/Scripting/Script%d", id), fmt.Sprintf("/%d", id)} { // Plasma 6, then 5
		if lastErr = t.conn.Object("org.kde.KWin", dbus.ObjectPath(p)).Call("org.kde.kwin.Script.run", 0).Err; lastErr == nil {
			t.setLoaded(true, "")
			log.Printf("focus: KWin script running (%s)", p)
			return
		}
	}
	t.setLoaded(false, "couldn't start KWin script: "+lastErr.Error())
}

// Close unloads the KWin script and releases the bus name.
func (t *Tracker) Close() {
	_ = t.conn.Object("org.kde.KWin", "/Scripting").Call("org.kde.kwin.Scripting.unloadScript", 0, scriptName).Err
	if t.path != "" {
		os.Remove(t.path)
	}
	t.conn.Close()
}
