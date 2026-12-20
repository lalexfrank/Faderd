// Package config loads, validates and saves faderd's YAML configuration, and
// imports an existing deej config.yaml.
package config

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultUIPort is the localhost port the settings UI listens on.
const DefaultUIPort = 47811

// Config is the whole on-disk configuration.
type Config struct {
	Serial         Serial   `yaml:"serial" json:"serial"`
	Invert         bool     `yaml:"invert" json:"invert"`
	NoiseReduction string   `yaml:"noise_reduction" json:"noise_reduction"`
	UI             UI       `yaml:"ui" json:"ui"`
	Sliders        []Slider `yaml:"sliders" json:"sliders"`
}

// Serial describes how to reach the Arduino.
type Serial struct {
	Port   string `yaml:"port" json:"port"`
	Baud   int    `yaml:"baud" json:"baud"`
	ADCMax int    `yaml:"adc_max" json:"adc_max"`
}

// UI holds settings for the web UI.
type UI struct {
	Port int `yaml:"port" json:"port"`
	// Browser is an optional command used to open the UI. "{url}" is replaced
	// with the address; if absent the address is appended. Empty means auto
	// (Brave/Chrome/Chromium app window, else xdg-open).
	Browser string `yaml:"browser" json:"browser"`
}

// Slider is one hardware fader and the targets it controls.
type Slider struct {
	Name    string   `yaml:"name,omitempty" json:"name"`
	Targets []string `yaml:"targets" json:"targets"`
}

// Kind is the type of a slider target.
type Kind int

const (
	Master  Kind = iota // default output device
	Mic                 // default input device
	Focused             // whatever app owns the focused window
	Games               // any stream launched by Steam
	Rest                // streams no other slider claims
	App                 // an installed app, by .desktop id
	Proc                // a process name, deej style
)

// Target is a parsed slider target.
type Target struct {
	Kind  Kind
	Value string // desktop id for App, process name for Proc
}

var specialNames = map[string]Kind{
	"master":  Master,
	"mic":     Mic,
	"focused": Focused,
	"games":   Games,
	"rest":    Rest,
}

// ParseTarget parses "master", "mic", "focused", "games", "rest",
// "app:<desktop-id>" or "proc:<process name>".
func ParseTarget(s string) (Target, error) {
	s = strings.TrimSpace(s)
	if k, ok := specialNames[strings.ToLower(s)]; ok {
		return Target{Kind: k}, nil
	}
	prefix, value, found := strings.Cut(s, ":")
	value = strings.TrimSpace(value)
	if found && value != "" {
		switch strings.ToLower(prefix) {
		case "app":
			return Target{Kind: App, Value: strings.TrimSuffix(value, ".desktop")}, nil
		case "proc":
			return Target{Kind: Proc, Value: strings.ToLower(value)}, nil
		}
	}
	return Target{}, fmt.Errorf("unknown target %q (use master, mic, focused, games, rest, app:<id> or proc:<name>)", s)
}

// String returns the canonical config form of the target.
func (t Target) String() string {
	switch t.Kind {
	case Master:
		return "master"
	case Mic:
		return "mic"
	case Focused:
		return "focused"
	case Games:
		return "games"
	case Rest:
		return "rest"
	case App:
		return "app:" + t.Value
	case Proc:
		return "proc:" + t.Value
	}
	return ""
}

// Default returns a config with sensible defaults for a 5-slider deej board.
func Default() Config {
	c := Config{
		Serial:         Serial{Port: "/dev/deej", Baud: 9600, ADCMax: 1023},
		NoiseReduction: "default",
		UI:             UI{Port: DefaultUIPort},
		Sliders: []Slider{
			{Name: "Master", Targets: []string{"master"}},
			{Name: "Focused app", Targets: []string{"focused"}},
			{Name: "Games", Targets: []string{"games"}},
			{Name: "Everything else", Targets: []string{"rest"}},
			{Name: "Mic", Targets: []string{"mic"}},
		},
	}
	return c
}

// Normalize fills in defaults and canonicalizes targets. It returns an error
// listing every invalid target; valid ones are kept either way.
func (c *Config) Normalize() error {
	d := Default()
	if c.Serial.Port == "" {
		c.Serial.Port = d.Serial.Port
	}
	if c.Serial.Baud == 0 {
		c.Serial.Baud = d.Serial.Baud
	}
	if c.Serial.ADCMax <= 0 {
		c.Serial.ADCMax = d.Serial.ADCMax
	}
	if c.UI.Port == 0 {
		c.UI.Port = d.UI.Port
	}
	switch c.NoiseReduction {
	case "low", "default", "high":
	default:
		c.NoiseReduction = "default"
	}
	if c.Sliders == nil {
		c.Sliders = []Slider{}
	}
	var errs []string
	for i := range c.Sliders {
		seen := map[string]bool{}
		out := []string{}
		for _, raw := range c.Sliders[i].Targets {
			t, err := ParseTarget(raw)
			if err != nil {
				errs = append(errs, fmt.Sprintf("slider %d: %v", i+1, err))
				continue
			}
			s := t.String()
			if !seen[s] {
				seen[s] = true
				out = append(out, s)
			}
		}
		c.Sliders[i].Targets = out
		c.Sliders[i].Name = strings.TrimSpace(c.Sliders[i].Name)
	}
	if len(errs) > 0 {
		return errors.New(strings.Join(errs, "; "))
	}
	return nil
}

// Validate checks values a user could get wrong from the UI.
func (c Config) Validate() error {
	if _, ok := BaudRates[c.Serial.Baud]; !ok {
		return fmt.Errorf("unsupported baud rate %d", c.Serial.Baud)
	}
	if c.UI.Port < 1024 || c.UI.Port > 65535 {
		return fmt.Errorf("UI port must be between 1024 and 65535")
	}
	if len(c.Sliders) > 32 {
		return fmt.Errorf("too many sliders")
	}
	cc := c
	cc.Sliders = append([]Slider(nil), c.Sliders...)
	for i := range cc.Sliders {
		cc.Sliders[i].Targets = append([]string(nil), c.Sliders[i].Targets...)
	}
	return cc.Normalize()
}

// BaudRates lists the supported serial speeds.
var BaudRates = map[int]bool{9600: true, 19200: true, 38400: true, 57600: true, 115200: true, 230400: true}

// ParsedTargets returns each slider's targets, skipping invalid ones.
func (c Config) ParsedTargets() [][]Target {
	out := make([][]Target, len(c.Sliders))
	for i, s := range c.Sliders {
		for _, raw := range s.Targets {
			if t, err := ParseTarget(raw); err == nil {
				out[i] = append(out[i], t)
			}
		}
	}
	return out
}

// Path returns $XDG_CONFIG_HOME/faderd/config.yaml.
func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "faderd", "config.yaml"), nil
}

// Load reads the config at path. exists is false (with a default config and
// no error) when the file isn't there.
func Load(path string) (cfg Config, exists bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return Default(), false, nil
	}
	if err != nil {
		return Default(), false, err
	}
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return Default(), true, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := cfg.Normalize(); err != nil {
		return cfg, true, fmt.Errorf("%s: %w", path, err)
	}
	return cfg, true, nil
}

const header = `# faderd configuration. The settings UI rewrites this file; hand edits are
# picked up automatically.
#
# Targets: master, mic, focused, games, rest, app:<desktop-file-id>, proc:<process-name>
`

// Save writes cfg to path atomically.
func Save(path string, cfg Config) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	var buf bytes.Buffer
	buf.WriteString(header)
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(cfg); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".config-*.yaml")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// ImportDeej converts a deej config.yaml into a faderd config.
func ImportDeej(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	var raw struct {
		SliderMapping  map[int]yaml.Node `yaml:"slider_mapping"`
		COMPort        string            `yaml:"com_port"`
		BaudRate       int               `yaml:"baud_rate"`
		InvertSliders  bool              `yaml:"invert_sliders"`
		NoiseReduction string            `yaml:"noise_reduction"`
	}
	if err := yaml.Unmarshal(data, &raw); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg := Default()
	cfg.Sliders = nil
	if raw.COMPort != "" {
		cfg.Serial.Port = raw.COMPort
	}
	if raw.BaudRate != 0 {
		cfg.Serial.Baud = raw.BaudRate
	}
	cfg.Invert = raw.InvertSliders
	if raw.NoiseReduction != "" {
		cfg.NoiseReduction = raw.NoiseReduction
	}

	keys := make([]int, 0, len(raw.SliderMapping))
	maxKey := -1
	for k := range raw.SliderMapping {
		if k < 0 || k > 31 {
			continue
		}
		keys = append(keys, k)
		if k > maxKey {
			maxKey = k
		}
	}
	sort.Ints(keys)
	cfg.Sliders = make([]Slider, maxKey+1)
	for i := range cfg.Sliders {
		cfg.Sliders[i].Targets = []string{}
	}
	for _, k := range keys {
		node := raw.SliderMapping[k]
		var names []string
		switch node.Kind {
		case yaml.ScalarNode:
			names = []string{node.Value}
		case yaml.SequenceNode:
			for _, n := range node.Content {
				if n.Kind == yaml.ScalarNode {
					names = append(names, n.Value)
				}
			}
		}
		for _, n := range names {
			if t := deejTarget(n); t != "" {
				cfg.Sliders[k].Targets = append(cfg.Sliders[k].Targets, t)
			}
		}
	}
	_ = cfg.Normalize()
	return cfg, nil
}

func deejTarget(name string) string {
	n := strings.ToLower(strings.TrimSpace(name))
	switch n {
	case "":
		return ""
	case "master", "mic":
		return n
	case "deej.unmapped", "unmapped", "unassigned":
		return "rest"
	case "deej.current":
		return "focused"
	case "system":
		return "" // Windows-only in deej
	}
	return "proc:" + strings.TrimSuffix(n, ".exe")
}
