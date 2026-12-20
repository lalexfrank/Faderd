// faderd drives app volumes from a deej-style Arduino slider box on Linux
// (PipeWire/PulseAudio), with a web settings UI and a tray icon.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"faderd/internal/apps"
	"faderd/internal/audio"
	"faderd/internal/config"
	"faderd/internal/focus"
	"faderd/internal/launch"
	"faderd/internal/mixer"
	"faderd/internal/procinfo"
	"faderd/internal/serial"
	"faderd/internal/tray"
	"faderd/internal/web"
)

var version = "dev"

func usage() {
	fmt.Fprintf(os.Stderr, `faderd %s

Usage:
  faderd [--no-tray]            run the daemon (normally via systemd)
  faderd open                   open the settings UI (starts the service if needed)
  faderd import-deej <file>     convert a deej config.yaml into faderd's config
  faderd version

Config: %s
`, version, cfgPathOrDie())
}

func main() {
	log.SetFlags(0)
	noTray := flag.Bool("no-tray", false, "don't show a tray icon")
	flag.Usage = usage
	flag.Parse()

	switch flag.Arg(0) {
	case "":
		os.Exit(run(*noTray))
	case "open":
		os.Exit(openUI())
	case "import-deej":
		os.Exit(importDeej(flag.Arg(1)))
	case "version":
		fmt.Println(version)
	default:
		usage()
		os.Exit(2)
	}
}

func cfgPathOrDie() string {
	p, err := config.Path()
	if err != nil {
		log.Fatalf("can't find config dir: %v", err)
	}
	return p
}

func importDeej(path string) int {
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, "deej", "config.yaml")
	}
	cfg, err := config.ImportDeej(path)
	if err != nil {
		log.Printf("import failed: %v", err)
		return 1
	}
	dst := cfgPathOrDie()
	if _, err := os.Stat(dst); err == nil {
		bak := dst + ".bak-" + time.Now().Format("20060102-150405")
		if err := os.Rename(dst, bak); err == nil {
			log.Printf("existing config moved to %s", bak)
		}
	}
	if err := config.Save(dst, cfg); err != nil {
		log.Printf("save failed: %v", err)
		return 1
	}
	log.Printf("imported %s -> %s", path, dst)
	for i, s := range cfg.Sliders {
		log.Printf("  slider %d: %s", i+1, strings.Join(s.Targets, ", "))
	}
	return 0
}

func openUI() int {
	cfg, _, err := config.Load(cfgPathOrDie())
	if err != nil {
		log.Printf("warning: %v", err)
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/", cfg.UI.Port)
	if !ping(url) {
		log.Printf("faderd isn't running; starting faderd.service")
		_ = exec.Command("systemctl", "--user", "start", "faderd.service").Run()
		for i := 0; i < 30 && !ping(url); i++ {
			time.Sleep(100 * time.Millisecond)
		}
	}
	if err := launch.Open(url, cfg.UI.Browser); err != nil {
		log.Printf("can't open browser: %v (open %s yourself)", err, url)
		return 1
	}
	return 0
}

func ping(url string) bool {
	c := http.Client{Timeout: 300 * time.Millisecond}
	resp, err := c.Get(url + "api/ping")
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

// daemon wires the components together and implements web.Backend.
type daemon struct {
	cfgPath string
	mu      sync.Mutex
	cfg     config.Config
	cfgMod  time.Time

	serial *serial.Reader
	audio  *audio.Client
	focus  *focus.Tracker // nil when D-Bus/KWin is unavailable
	apps   *apps.Index
	mixer  *mixer.Mixer
}

func (d *daemon) State() web.State {
	d.mu.Lock()
	cfg := d.cfg
	d.mu.Unlock()
	st := web.State{
		Version: version,
		Serial:  d.serial.Status(),
		Audio:   d.audio.Status(),
		Mixer:   d.mixer.Snapshot(),
		Config:  cfg,
	}
	if d.focus != nil {
		st.Focus = d.focus.Status()
	} else {
		st.Focus = focus.Status{Error: "no D-Bus session bus"}
	}
	return st
}

func (d *daemon) SetConfig(cfg config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	_ = cfg.Normalize()
	d.mu.Lock()
	oldPort := d.cfg.UI.Port
	if err := config.Save(d.cfgPath, cfg); err != nil {
		d.mu.Unlock()
		return fmt.Errorf("save: %w", err)
	}
	if st, err := os.Stat(d.cfgPath); err == nil {
		d.cfgMod = st.ModTime()
	}
	d.cfg = cfg
	d.mu.Unlock()
	d.apply(cfg)
	if cfg.UI.Port != oldPort {
		log.Printf("UI port changed to %d; takes effect after restart", cfg.UI.Port)
	}
	return nil
}

func (d *daemon) apply(cfg config.Config) {
	d.serial.Configure(cfg.Serial.Port, cfg.Serial.Baud, cfg.Serial.ADCMax)
	d.mixer.UpdateConfig(cfg)
}

func (d *daemon) Apps(all bool) []*apps.App { return d.apps.List(all) }
func (d *daemon) Ports() []serial.Port      { return serial.ListPorts("/") }
func (d *daemon) App(id string) *apps.App   { return d.apps.Get(id) }
func (d *daemon) RescanApps() {
	d.apps.Rescan()
	d.mu.Lock()
	cfg := d.cfg
	d.mu.Unlock()
	d.mixer.UpdateConfig(cfg) // re-resolve app targets
}

// watchConfig picks up hand edits to the config file.
func (d *daemon) watchConfig(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		st, err := os.Stat(d.cfgPath)
		if err != nil {
			continue
		}
		d.mu.Lock()
		changed := !st.ModTime().Equal(d.cfgMod)
		d.mu.Unlock()
		if !changed {
			continue
		}
		cfg, _, err := config.Load(d.cfgPath)
		d.mu.Lock()
		d.cfgMod = st.ModTime()
		if err != nil {
			d.mu.Unlock()
			log.Printf("config: %v (keeping previous settings)", err)
			continue
		}
		d.cfg = cfg
		d.mu.Unlock()
		log.Printf("config: reloaded %s", d.cfgPath)
		d.apply(cfg)
	}
}

func (d *daemon) tooltip() string {
	s := d.serial.Status()
	a := d.audio.Status()
	var parts []string
	if s.Connected {
		parts = append(parts, fmt.Sprintf("%d sliders on %s", s.Sliders, s.Port))
	} else {
		parts = append(parts, "mixer: "+s.Error)
	}
	if !a.Connected {
		parts = append(parts, "audio: "+a.Error)
	}
	return "faderd: " + strings.Join(parts, "; ")
}

func run(noTray bool) int {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	d := &daemon{cfgPath: cfgPathOrDie()}
	cfg, exists, err := config.Load(d.cfgPath)
	if err != nil {
		log.Printf("config: %v", err)
		if !exists {
			return 1
		}
	}
	if !exists {
		if err := config.Save(d.cfgPath, cfg); err != nil {
			log.Printf("config: can't write defaults: %v", err)
		} else {
			log.Printf("config: wrote defaults to %s", d.cfgPath)
		}
	}
	if st, err := os.Stat(d.cfgPath); err == nil {
		d.cfgMod = st.ModTime()
	}
	d.cfg = cfg

	if ft, err := focus.Start(ctx); err != nil {
		if errors.Is(err, focus.ErrAlreadyRunning) {
			log.Printf("faderd is already running (use `faderd open` for settings)")
			return 1
		}
		log.Printf("focus: %v; the focused-window target won't work", err)
	} else {
		d.focus = ft
		defer ft.Close()
	}

	procs := procinfo.NewReader("/proc")
	d.apps = apps.NewIndex(apps.DefaultDataDirs())
	d.audio = audio.New()
	d.serial = serial.New()
	d.serial.Configure(cfg.Serial.Port, cfg.Serial.Baud, cfg.Serial.ADCMax)
	d.mixer = mixer.New(cfg, d.audio, procs, d.apps)

	go d.audio.Run(ctx)
	go d.serial.Run(ctx)
	var fc mixer.Focus
	if d.focus != nil {
		fc = d.focus
	}
	go d.mixer.Run(ctx, d.serial.Values(), d.audio, fc)
	go d.watchConfig(ctx)

	url := "http://127.0.0.1:" + strconv.Itoa(cfg.UI.Port) + "/"
	srv := web.New(d, cfg.UI.Port)
	go func() {
		if err := srv.ListenAndServe(); err != nil {
			log.Printf("settings UI unavailable: %v", err)
		}
	}()
	log.Printf("faderd %s running; settings at %s", version, url)

	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	openFn := func() {
		d.mu.Lock()
		browser := d.cfg.UI.Browser
		d.mu.Unlock()
		if err := launch.Open(url, browser); err != nil {
			log.Printf("can't open browser: %v", err)
		}
	}
	if noTray || os.Getenv("DBUS_SESSION_BUS_ADDRESS") == "" && os.Getenv("XDG_RUNTIME_DIR") == "" {
		<-sigs
	} else {
		go func() {
			<-sigs
			tray.Quit()
		}()
		tray.Run(openFn, tray.Quit, d.tooltip)
	}
	log.Printf("shutting down")
	cancel()
	return 0
}
