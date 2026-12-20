// Package mixer turns slider positions into volume changes: it resolves which
// streams each slider controls and applies changes when a slider moves.
package mixer

import (
	"context"
	"errors"
	"log"
	"math"
	"sort"
	"sync"
	"time"

	"faderd/internal/audio"
	"faderd/internal/config"
	"faderd/internal/focus"
)

// Backend sets volumes (implemented by audio.Client).
type Backend interface {
	SetStreamVolume(index uint32, channels int, v float64) error
	SetMaster(v float64) error
	SetMic(v float64) error
}

// SliderState is one slider for the UI.
type SliderState struct {
	Index    int      `json:"index"`
	Name     string   `json:"name"`
	Targets  []string `json:"targets"`
	Value    float64  `json:"value"`
	Known    bool     `json:"known"` // hardware has reported a position
	Controls []string `json:"controls"`
}

// StreamState is one stream for the UI.
type StreamState struct {
	audio.Stream
	Exe     string `json:"exe,omitempty"`
	Unit    string `json:"unit,omitempty"`
	Steam   string `json:"steam,omitempty"`
	Sliders []int  `json:"sliders"`
	Focused bool   `json:"focused"`
}

// Snapshot is the mixer state for the UI.
type Snapshot struct {
	Sliders []SliderState `json:"sliders"`
	Streams []StreamState `json:"streams"`
}

type streamEntry struct {
	s      audio.Stream
	id     *Identity
	owners []int
	all    []int
	focus  bool
}

// Mixer owns all mapping state. Mutations happen on the Run goroutine.
type Mixer struct {
	backend Backend
	procs   Procs
	apps    Apps

	mu        sync.Mutex
	cfg       config.Config
	targets   [][]config.Target
	threshold float64
	values    []float64 // latest positions after invert
	applied   []float64 // last position acted on; NaN = never
	moved     []time.Time
	streams   map[uint32]*streamEntry
	win       focus.Window
	haveWin   bool

	cfgCh chan config.Config
}

// New creates a mixer.
func New(cfg config.Config, b Backend, p Procs, ix Apps) *Mixer {
	m := &Mixer{backend: b, procs: p, apps: ix, streams: map[uint32]*streamEntry{}, cfgCh: make(chan config.Config, 1)}
	m.setConfig(cfg)
	return m
}

func thresholdFor(level string) float64 {
	switch level {
	case "low":
		return 0.008
	case "high":
		return 0.035
	}
	return 0.015
}

func (m *Mixer) setConfig(cfg config.Config) {
	m.cfg = cfg
	m.targets = cfg.ParsedTargets()
	m.threshold = thresholdFor(cfg.NoiseReduction)
	m.grow(len(cfg.Sliders))
}

func (m *Mixer) grow(n int) {
	for len(m.values) < n {
		m.values = append(m.values, 0)
		m.applied = append(m.applied, math.NaN())
		m.moved = append(m.moved, time.Time{})
	}
	for len(m.targets) < n {
		m.targets = append(m.targets, nil)
	}
}

// UpdateConfig hands a new config to the Run loop.
func (m *Mixer) UpdateConfig(cfg config.Config) {
	select {
	case <-m.cfgCh:
	default:
	}
	m.cfgCh <- cfg
}

// Streams is the audio side Run needs.
type Streams interface {
	Streams() []audio.Stream
	Changed() <-chan struct{}
	Generation() uint64
}

// Focus is the focus side Run needs (nil if unavailable).
type Focus interface {
	Current() (focus.Window, bool)
	Changed() <-chan struct{}
}

// Run processes slider values, stream changes, focus changes and config
// updates until ctx is cancelled.
func (m *Mixer) Run(ctx context.Context, values <-chan []float64, st Streams, fc Focus) {
	var focusCh <-chan struct{}
	if fc != nil {
		focusCh = fc.Changed()
	}
	var gen uint64
	for {
		select {
		case <-ctx.Done():
			return
		case v := <-values:
			m.OnValues(v, time.Now())
		case <-st.Changed():
			m.OnStreams(st.Streams())
			if g := st.Generation(); g != gen {
				gen = g
				m.Reapply() // audio server (re)connected: hardware is the truth
			}
		case <-focusCh:
			if w, ok := fc.Current(); ok {
				m.OnFocus(w)
			}
		case cfg := <-m.cfgCh:
			m.OnConfig(cfg)
		}
	}
}

func snap(v float64) float64 {
	switch {
	case v < 0.01:
		return 0
	case v > 0.99:
		return 1
	}
	return v
}

// OnValues handles new hardware positions.
func (m *Mixer) OnValues(raw []float64, now time.Time) {
	m.mu.Lock()
	m.grow(len(raw))
	type job struct {
		slider    int
		v         float64
		withFocus bool
	}
	var jobs []job
	for i, v := range raw {
		if m.cfg.Invert {
			v = 1 - v
		}
		v = snap(v)
		m.values[i] = v
		prev := m.applied[i]
		switch {
		case math.IsNaN(prev):
			// first reading: hardware position is the truth, but don't touch
			// whatever happens to be focused
			m.applied[i] = v
			jobs = append(jobs, job{i, v, false})
		case math.Abs(v-prev) >= m.threshold || ((v == 0 || v == 1) && v != prev):
			m.applied[i] = v
			m.moved[i] = now
			jobs = append(jobs, job{i, v, true})
		}
	}
	m.mu.Unlock()
	for _, j := range jobs {
		m.applySlider(j.slider, j.v, j.withFocus)
	}
}

func (m *Mixer) applySlider(slider int, v float64, withFocus bool) {
	m.mu.Lock()
	var targets []config.Target
	if slider < len(m.targets) {
		targets = m.targets[slider]
	}
	type set struct {
		idx uint32
		ch  int
	}
	var sets []set
	for idx, e := range m.streams {
		list := e.owners
		if withFocus {
			list = e.all
		}
		if containsInt(list, slider) {
			sets = append(sets, set{idx, e.s.Channels})
		}
	}
	m.mu.Unlock()

	for _, t := range targets {
		var err error
		switch t.Kind {
		case config.Master:
			err = m.backend.SetMaster(v)
		case config.Mic:
			err = m.backend.SetMic(v)
		}
		if err != nil && !errors.Is(err, audio.ErrOffline) {
			log.Printf("slider %d: %s: %v", slider+1, t, err)
		}
	}
	for _, s := range sets {
		if err := m.backend.SetStreamVolume(s.idx, s.ch, v); err != nil && !errors.Is(err, audio.ErrOffline) {
			log.Printf("slider %d: stream %d: %v", slider+1, s.idx, err)
		}
	}
}

// OnStreams reconciles the stream list; new streams get their owning slider's
// position right away.
func (m *Mixer) OnStreams(list []audio.Stream) {
	m.mu.Lock()
	seen := map[uint32]bool{}
	type set struct {
		idx uint32
		ch  int
		v   float64
	}
	var sets []set
	for _, s := range list {
		seen[s.Index] = true
		e, ok := m.streams[s.Index]
		if ok && e.s.PID == s.PID && e.s.Binary == s.Binary && e.s.AppName == s.AppName {
			e.s = s
			continue
		}
		e = &streamEntry{s: s, id: identify(s, m.procs)}
		m.resolve(e)
		m.streams[s.Index] = e
		if slider, ok := m.latest(e.owners); ok {
			sets = append(sets, set{s.Index, s.Channels, m.applied[slider]})
		}
	}
	for idx := range m.streams {
		if !seen[idx] {
			delete(m.streams, idx)
		}
	}
	m.mu.Unlock()
	for _, s := range sets {
		if err := m.backend.SetStreamVolume(s.idx, s.ch, s.v); err != nil {
			log.Printf("stream %d: %v", s.idx, err)
		}
	}
}

// latest returns the most recently moved slider in list that has a reading.
func (m *Mixer) latest(list []int) (int, bool) {
	best, ok := -1, false
	for _, i := range list {
		if i >= len(m.applied) || math.IsNaN(m.applied[i]) {
			continue
		}
		if !ok || m.moved[i].After(m.moved[best]) {
			best, ok = i, true
		}
	}
	return best, ok
}

func (m *Mixer) resolve(e *streamEntry) {
	e.focus = m.haveWin && matchFocused(m.win, e.id, m.procs, m.apps)
	e.owners, e.all = claim(m.targets, e.id, m.apps, e.focus)
}

// OnFocus records the newly focused window. Nothing changes volume until the
// focused slider is moved.
func (m *Mixer) OnFocus(w focus.Window) {
	m.mu.Lock()
	m.win, m.haveWin = w, true
	for _, e := range m.streams {
		m.resolve(e)
	}
	m.mu.Unlock()
}

// OnConfig applies a new config: mappings are re-resolved and every slider's
// current position is pushed to what it now controls.
func (m *Mixer) OnConfig(cfg config.Config) {
	m.mu.Lock()
	m.setConfig(cfg)
	for _, e := range m.streams {
		e.id = identify(e.s, m.procs) // app list may have been rescanned
		m.resolve(e)
	}
	m.mu.Unlock()
	m.Reapply()
}

// Reapply pushes every slider's last known position to what it controls
// (excluding the focused-window overlay).
func (m *Mixer) Reapply() {
	m.mu.Lock()
	var known []int
	for i := range m.applied {
		if !math.IsNaN(m.applied[i]) {
			known = append(known, i)
			m.applied[i] = m.values[i]
		}
	}
	vals := append([]float64(nil), m.values...)
	m.mu.Unlock()
	for _, i := range known {
		m.applySlider(i, vals[i], false)
	}
}

// Snapshot returns the state for the UI.
func (m *Mixer) Snapshot() Snapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.cfg.Sliders)
	if len(m.values) > n {
		n = len(m.values)
	}
	snap := Snapshot{Sliders: make([]SliderState, n), Streams: []StreamState{}}
	for i := 0; i < n; i++ {
		s := SliderState{Index: i, Targets: []string{}, Controls: []string{}}
		if i < len(m.cfg.Sliders) {
			s.Name = m.cfg.Sliders[i].Name
			s.Targets = append(s.Targets, m.cfg.Sliders[i].Targets...)
		}
		if i < len(m.values) {
			s.Value = m.values[i]
			s.Known = !math.IsNaN(m.applied[i])
		}
		snap.Sliders[i] = s
	}
	idxs := make([]uint32, 0, len(m.streams))
	for idx := range m.streams {
		idxs = append(idxs, idx)
	}
	sort.Slice(idxs, func(a, b int) bool { return idxs[a] < idxs[b] })
	for _, idx := range idxs {
		e := m.streams[idx]
		ss := StreamState{Stream: e.s, Exe: e.id.ExePath, Unit: e.id.Unit, Steam: e.id.SteamAppID, Sliders: append([]int{}, e.all...), Focused: e.focus}
		snap.Streams = append(snap.Streams, ss)
		for _, sl := range e.all {
			if sl < n && !hasStr(snap.Sliders[sl].Controls, e.s.Name) {
				snap.Sliders[sl].Controls = append(snap.Sliders[sl].Controls, e.s.Name)
			}
		}
	}
	return snap
}

func containsInt(list []int, n int) bool {
	for _, v := range list {
		if v == n {
			return true
		}
	}
	return false
}

func hasStr(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
