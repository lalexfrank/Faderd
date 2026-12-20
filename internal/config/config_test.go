package config

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestParseTarget(t *testing.T) {
	cases := map[string]string{
		"master":                    "master",
		" MIC ":                     "mic",
		"Focused":                   "focused",
		"app:brave-browser.desktop": "app:brave-browser",
		"app:com.spotify.Client":    "app:com.spotify.Client",
		"proc:Wine64-Preloader":     "proc:wine64-preloader",
		"games":                     "games",
		"rest":                      "rest",
	}
	for in, want := range cases {
		got, err := ParseTarget(in)
		if err != nil || got.String() != want {
			t.Errorf("ParseTarget(%q) = %q, %v; want %q", in, got.String(), err, want)
		}
	}
	for _, bad := range []string{"", "app:", "spotify", "deej.current", "foo:bar"} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("ParseTarget(%q) should fail", bad)
		}
	}
}

func TestNormalizeDedupesAndReportsInvalid(t *testing.T) {
	c := Config{Sliders: []Slider{{Targets: []string{"master", "MASTER", "bogus", "app:x.desktop", "app:x"}}}}
	err := c.Normalize()
	if err == nil {
		t.Fatal("expected error for bogus target")
	}
	if want := []string{"master", "app:x"}; !reflect.DeepEqual(c.Sliders[0].Targets, want) {
		t.Fatalf("targets = %v, want %v", c.Sliders[0].Targets, want)
	}
	if c.Serial.Port != "/dev/deej" || c.Serial.Baud != 9600 || c.UI.Port != DefaultUIPort {
		t.Fatalf("defaults not filled: %+v", c)
	}
}

func TestImportDeej(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	os.WriteFile(p, []byte(`slider_mapping:
  0: master
  1: chrome
  2: spotify.exe
  3:
    - deej.unmapped
    - deej.current
  4: discord
invert_sliders: true
com_port: /dev/deej
baud_rate: 9600
noise_reduction: high
`), 0o644)
	c, err := ImportDeej(p)
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{{"master"}, {"proc:chrome"}, {"proc:spotify"}, {"rest", "focused"}, {"proc:discord"}}
	if len(c.Sliders) != 5 {
		t.Fatalf("got %d sliders", len(c.Sliders))
	}
	for i, w := range want {
		if !reflect.DeepEqual(c.Sliders[i].Targets, w) {
			t.Errorf("slider %d = %v, want %v", i, c.Sliders[i].Targets, w)
		}
	}
	if !c.Invert || c.NoiseReduction != "high" || c.Serial.Port != "/dev/deej" {
		t.Errorf("settings not carried over: %+v", c)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "faderd", "config.yaml")
	c := Default()
	c.Sliders[1] = Slider{Name: "Browser", Targets: []string{"app:brave-browser", "proc:chrome"}}
	if err := Save(p, c); err != nil {
		t.Fatal(err)
	}
	got, exists, err := Load(p)
	if err != nil || !exists {
		t.Fatalf("load: %v exists=%v", err, exists)
	}
	if !reflect.DeepEqual(got, c) {
		t.Fatalf("round trip mismatch:\n got %+v\nwant %+v", got, c)
	}
}

func TestValidate(t *testing.T) {
	c := Default()
	c.Serial.Baud = 1234
	if c.Validate() == nil {
		t.Error("bad baud accepted")
	}
	c = Default()
	c.Sliders[0].Targets = append(c.Sliders[0].Targets, "nope")
	if c.Validate() == nil {
		t.Error("bad target accepted")
	}
	if len(c.Sliders[0].Targets) != 2 {
		t.Error("Validate must not modify the caller's config")
	}
}
