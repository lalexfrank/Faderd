package apps

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func write(t *testing.T, path, body string) {
	t.Helper()
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestScan(t *testing.T) {
	user := t.TempDir()
	flat := t.TempDir()
	sys := t.TempDir()

	write(t, sys+"/applications/brave-browser.desktop", "[Desktop Entry]\nType=Application\nName=Brave Web Browser\nExec=/usr/bin/brave %U\nIcon=brave-desktop\nCategories=Network;WebBrowser;\n\n[Desktop Action new-window]\nName=New Window\nExec=/usr/bin/brave --new-window\n")
	write(t, sys+"/icons/hicolor/128x128/apps/brave-desktop.png", "png")
	write(t, sys+"/applications/org.kde.kate.desktop", "[Desktop Entry]\nType=Application\nName=Kate\nExec=kate -b %U\nCategories=Qt;KDE;Utility;TextEditor;\n")
	write(t, sys+"/applications/hidden.desktop", "[Desktop Entry]\nType=Application\nName=Hidden\nExec=hidden\nNoDisplay=true\n")
	write(t, sys+"/applications/gnome-only.desktop", "[Desktop Entry]\nType=Application\nName=G\nExec=g\nOnlyShowIn=GNOME;\n")
	write(t, sys+"/applications/kde/org.kde.elisa.desktop", "[Desktop Entry]\nType=Application\nName=Elisa\nExec=elisa\nCategories=Qt;KDE;AudioVideo;Audio;Player;\n")
	write(t, flat+"/applications/com.spotify.Client.desktop", "[Desktop Entry]\nType=Application\nName=Spotify\nExec=/usr/bin/flatpak run --branch=stable --arch=x86_64 --command=spotify --file-forwarding com.spotify.Client @@u %U @@\nIcon=com.spotify.Client\nCategories=Audio;Music;Player;AudioVideo;\nX-Flatpak=com.spotify.Client\n")
	write(t, flat+"/icons/hicolor/scalable/apps/com.spotify.Client.svg", "<svg/>")
	write(t, user+"/applications/Diablo IV.desktop", "[Desktop Entry]\nName=Diablo IV\nComment=Play this game on Steam\nExec=steam steam://rungameid/2344520\nIcon=steam_icon_2344520\nTerminal=false\nType=Application\nCategories=Game;\n")
	// user override hides the system Kate
	write(t, user+"/applications/org.kde.kate.desktop", "[Desktop Entry]\nType=Application\nName=Kate\nExec=kate\nHidden=true\n")

	ix := NewIndex([]string{user, flat, sys})

	brave := ix.Get("brave-browser.desktop")
	if brave == nil || !brave.Likely || !reflect.DeepEqual(brave.Binaries, []string{"brave"}) || !brave.HasIcon {
		t.Fatalf("brave = %+v", brave)
	}
	sp := ix.Get("com.spotify.Client")
	if sp == nil || sp.Flatpak != "com.spotify.Client" || len(sp.Binaries) != 0 || !sp.HasIcon {
		t.Fatalf("spotify = %+v", sp)
	}
	game := ix.Get("Diablo IV")
	if game == nil || game.SteamAppID != "2344520" || !game.Likely || len(game.Binaries) != 0 {
		t.Fatalf("steam game = %+v", game)
	}
	if ix.Get("kde-org.kde.elisa") == nil {
		t.Error("subdirectory desktop id should be kde-org.kde.elisa")
	}
	for _, id := range []string{"hidden", "gnome-only", "org.kde.kate"} {
		if ix.Get(id) != nil {
			t.Errorf("%s should be hidden", id)
		}
	}
	likely := ix.List(false)
	all := ix.List(true)
	if len(likely) != 4 || len(all) != 4 {
		t.Errorf("likely=%d all=%d", len(likely), len(all))
	}
	if likely[0].Name != "Brave Web Browser" {
		t.Errorf("sorted by name, got %s first", likely[0].Name)
	}
}

func TestParseExec(t *testing.T) {
	cases := []struct {
		exec, flatpak, steam string
		bins                 []string
	}{
		{`env GDK_BACKEND=x11 "/opt/My App/bin/app" --flag %F`, "", "", []string{"app"}},
		{`flatpak run org.mozilla.firefox`, "org.mozilla.firefox", "", nil},
		{`steam steam://rungameid/570`, "", "570", nil},
		{`/usr/bin/discord`, "", "", []string{"discord"}},
	}
	for _, c := range cases {
		bins, fp, st, _ := parseExec(c.exec)
		if fp != c.flatpak || st != c.steam || !reflect.DeepEqual(bins, c.bins) {
			t.Errorf("parseExec(%q) = %v %q %q", c.exec, bins, fp, st)
		}
	}
}

func TestExeDirs(t *testing.T) {
	root := t.TempDir()
	chromeDir := filepath.Join(root, "opt/google/chrome")
	write(t, filepath.Join(chromeDir, "google-chrome"), "#!/bin/bash\nexec chrome")
	os.MkdirAll(filepath.Join(root, "usr/bin"), 0o755)
	os.Symlink(filepath.Join(chromeDir, "google-chrome"), filepath.Join(root, "usr/bin/google-chrome-stable"))
	write(t, root+"/share/applications/google-chrome.desktop", "[Desktop Entry]\nType=Application\nName=Google Chrome\nExec="+root+"/usr/bin/google-chrome-stable %U\nCategories=Network;WebBrowser;\n")
	write(t, root+"/share/applications/shell.desktop", "[Desktop Entry]\nType=Application\nName=Shell\nExec=sh -c true\n")
	ix := NewIndex([]string{root + "/share"})
	if got := ix.Get("google-chrome").ExeDirs; !reflect.DeepEqual(got, []string{chromeDir}) {
		t.Errorf("chrome ExeDirs = %v, want [%s]", got, chromeDir)
	}
	// the AUR package's launcher is a wrapper script, not a symlink
	write(t, filepath.Join(root, "usr/local/aur/google-chrome-stable"), "#!/bin/bash\n# Launch\nexec "+chromeDir+"/google-chrome $CHROME_USER_FLAGS \"$@\"\n")
	os.Chmod(filepath.Join(root, "usr/local/aur/google-chrome-stable"), 0o755)
	write(t, root+"/share/applications/chrome-aur.desktop", "[Desktop Entry]\nType=Application\nName=Google Chrome\nExec="+root+"/usr/local/aur/google-chrome-stable %U\n")
	ix.Rescan()
	if got := ix.Get("chrome-aur").ExeDirs; len(got) == 0 || got[len(got)-1] != chromeDir {
		t.Errorf("wrapper script ExeDirs = %v, want to end with %s", got, chromeDir)
	}
	if got := ix.Get("shell").ExeDirs; len(got) != 0 {
		t.Errorf("programs in /usr/bin must not get an exe dir, got %v", got)
	}
}
