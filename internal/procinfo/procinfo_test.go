package procinfo

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

type fakeProc struct {
	pid, ppid int
	comm      string
	args      []string
	cgroup    string
	env       []string
}

func writeProc(t *testing.T, root string, p fakeProc) {
	dir := filepath.Join(root, strconv.Itoa(p.pid))
	os.MkdirAll(dir, 0o755)
	stat := strconv.Itoa(p.pid) + " (" + p.comm + ") S " + strconv.Itoa(p.ppid) + " 1 1 0 -1"
	os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0o644)
	os.WriteFile(filepath.Join(dir, "cmdline"), []byte(strings.Join(p.args, "\x00")+"\x00"), 0o644)
	os.WriteFile(filepath.Join(dir, "cgroup"), []byte(p.cgroup), 0o644)
	os.WriteFile(filepath.Join(dir, "environ"), []byte(strings.Join(p.env, "\x00")), 0o644)
}

func TestTree(t *testing.T) {
	root := t.TempDir()
	steamUnit := "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-steam@3f2a.service\n"
	procs := []fakeProc{
		{pid: 100, ppid: 1, comm: "steam", args: []string{"steam"}, cgroup: steamUnit},
		{pid: 200, ppid: 100, comm: "reaper", args: []string{"/home/a/.steam/ubuntu12_32/reaper", "SteamLaunch", "AppId=1245620", "--", "proton"}, cgroup: steamUnit},
		{pid: 300, ppid: 200, comm: "wine64-preload", args: []string{"wine64-preloader", "game.exe"}, cgroup: steamUnit},
		{pid: 400, ppid: 1, comm: "Diablo IV.exe", args: []string{"Diablo IV.exe"}, cgroup: steamUnit, env: []string{"HOME=/h", "SteamAppId=2344520"}},
		{pid: 500, ppid: 1, comm: "brave", args: []string{"/opt/brave-bin/brave"},
			cgroup: `0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-brave\x2dbrowser@9c1d.service` + "\n"},
		{pid: 501, ppid: 500, comm: "brave", args: []string{"/opt/brave-bin/brave", "--type=utility"}},
		{pid: 600, ppid: 1, comm: "konsole", args: []string{"konsole"},
			cgroup: "0::/user.slice/user-1000.slice/user@1000.service/app.slice/app-org.kde.konsole@ab.service/tab(601).scope\n"},
	}
	for _, p := range procs {
		writeProc(t, root, p)
	}
	r := NewReader(root)

	if got := r.SteamAppID(300); got != "1245620" {
		t.Errorf("SteamAppID via reaper = %q", got)
	}
	if got := r.SteamAppID(400); got != "2344520" {
		t.Errorf("SteamAppID via env = %q", got)
	}
	if got := r.SteamAppID(100); got != "" {
		t.Errorf("Steam client itself must not be a game, got %q", got)
	}
	if got := r.Get(500).Unit; got != "app-brave-browser@9c1d.service" {
		t.Errorf("unit unescape = %q", got)
	}
	if got := r.Get(600).Unit; got != "app-org.kde.konsole@ab.service" {
		t.Errorf("unit with nested scope = %q", got)
	}
	if !r.IsAncestor(500, 501) || r.IsAncestor(501, 500) || !r.IsAncestor(100, 300) {
		t.Error("IsAncestor wrong")
	}
	if got := r.Names(400); len(got) == 0 || got[0] != "diablo iv.exe" {
		t.Errorf("Names = %v", got)
	}
	if r.Get(999) != nil {
		t.Error("missing pid should be nil")
	}
}
