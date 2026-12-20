// Package audio talks to PipeWire through its PulseAudio-compatible server
// (pipewire-pulse) in pure Go: listing app streams, watching for changes and
// setting volumes.
package audio

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jfreymuth/pulse/proto"
)

// Stream is one application playback stream (a "sink input").
type Stream struct {
	Index    uint32  `json:"index"`
	Name     string  `json:"name"` // best display name
	Media    string  `json:"media,omitempty"`
	Binary   string  `json:"binary,omitempty"`
	AppName  string  `json:"app_name,omitempty"`
	AppID    string  `json:"app_id,omitempty"`
	PID      int     `json:"pid,omitempty"`
	Channels int     `json:"-"`
	Volume   float64 `json:"volume"`
}

// Status describes the audio server connection.
type Status struct {
	Connected bool   `json:"connected"`
	Server    string `json:"server,omitempty"`
	Error     string `json:"error,omitempty"`
}

// Client keeps a connection to the audio server, reconnecting as needed.
type Client struct {
	mu      sync.Mutex
	c       *proto.Client
	streams []Stream
	status  Status
	sinkCh  int
	srcCh   int
	gen     uint64 // bumped on every successful (re)connect
	changed chan struct{}
}

// New returns an unconnected client; call Run.
func New() *Client {
	return &Client{changed: make(chan struct{}, 1), sinkCh: 2, srcCh: 1}
}

// Changed fires (coalesced) whenever the stream list may have changed.
func (a *Client) Changed() <-chan struct{} { return a.changed }

// Generation changes every time the connection is (re)established, so the
// mixer knows to push all slider positions again.
func (a *Client) Generation() uint64 {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.gen
}

// Streams returns the current streams.
func (a *Client) Streams() []Stream {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Stream(nil), a.streams...)
}

// Status returns the connection status.
func (a *Client) Status() Status {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.status
}

func (a *Client) signal() {
	select {
	case a.changed <- struct{}{}:
	default:
	}
}

// Run connects and keeps the stream list fresh until ctx is cancelled.
func (a *Client) Run(ctx context.Context) {
	for ctx.Err() == nil {
		err := a.session(ctx)
		a.mu.Lock()
		a.c = nil
		a.streams = nil
		a.status = Status{Error: errString(err)}
		a.mu.Unlock()
		a.signal()
		if ctx.Err() != nil {
			return
		}
		select {
		case <-ctx.Done():
		case <-time.After(2 * time.Second):
		}
	}
}

func errString(err error) string {
	if err == nil {
		return "disconnected"
	}
	return err.Error()
}

func (a *Client) session(ctx context.Context) error {
	c, conn, err := proto.Connect("")
	if err != nil {
		return fmt.Errorf("can't reach the audio server: %w", err)
	}
	defer conn.Close()
	c.SetTimeout(2 * time.Second)

	closed := make(chan struct{})
	var once sync.Once
	events := make(chan struct{}, 1)
	c.Callback = func(msg interface{}) {
		switch msg.(type) {
		case *proto.SubscribeEvent:
			select {
			case events <- struct{}{}:
			default:
			}
		case *proto.ConnectionClosed:
			once.Do(func() { close(closed) })
		}
	}

	if err := c.Request(&proto.SetClientName{Props: proto.PropList{
		"application.name": proto.PropListString("faderd"),
		"application.id":   proto.PropListString("faderd"),
	}}, &proto.SetClientNameReply{}); err != nil {
		return fmt.Errorf("handshake: %w", err)
	}
	mask := proto.SubscriptionMaskSinkInput | proto.SubscriptionMaskSink |
		proto.SubscriptionMaskSource | proto.SubscriptionMaskServer
	if err := c.Request(&proto.Subscribe{Mask: mask}, nil); err != nil {
		return fmt.Errorf("subscribe: %w", err)
	}

	server := "audio server"
	var info proto.GetServerInfoReply
	if err := c.Request(&proto.GetServerInfo{}, &info); err == nil {
		server = strings.TrimSpace(info.PackageName + " " + info.PackageVersion)
	}
	a.mu.Lock()
	a.c = c
	a.status = Status{Connected: true, Server: server}
	a.gen++
	a.mu.Unlock()

	if err := a.refresh(c); err != nil {
		return err
	}
	a.signal() // even with no streams, the mixer must re-push master/mic
	tick := time.NewTicker(5 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-closed:
			return fmt.Errorf("audio server closed the connection")
		case <-events:
			time.Sleep(40 * time.Millisecond) // let bursts settle
			select {
			case <-events:
			default:
			}
			if err := a.refresh(c); err != nil {
				return err
			}
		case <-tick.C:
			if err := a.refresh(c); err != nil {
				return err
			}
		}
	}
}

func (a *Client) refresh(c *proto.Client) error {
	var list proto.GetSinkInputInfoListReply
	if err := c.Request(&proto.GetSinkInputInfoList{}, &list); err != nil {
		return fmt.Errorf("list streams: %w", err)
	}
	streams := make([]Stream, 0, len(list))
	for _, si := range list {
		streams = append(streams, fromSinkInput(si))
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].Index < streams[j].Index })

	sinkCh, srcCh := 0, 0
	var sink proto.GetSinkInfoReply
	if err := c.Request(&proto.GetSinkInfo{SinkIndex: proto.Undefined, SinkName: "@DEFAULT_SINK@"}, &sink); err == nil {
		sinkCh = len(sink.ChannelVolumes)
	}
	var src proto.GetSourceInfoReply
	if err := c.Request(&proto.GetSourceInfo{SourceIndex: proto.Undefined, SourceName: "@DEFAULT_SOURCE@"}, &src); err == nil {
		srcCh = len(src.ChannelVolumes)
	}

	a.mu.Lock()
	changed := !sameStreams(a.streams, streams)
	a.streams = streams
	if sinkCh > 0 {
		a.sinkCh = sinkCh
	}
	if srcCh > 0 {
		a.srcCh = srcCh
	}
	a.mu.Unlock()
	if changed {
		a.signal()
	}
	return nil
}

func sameStreams(a, b []Stream) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Index != b[i].Index || a[i].PID != b[i].PID || a[i].Name != b[i].Name || a[i].Volume != b[i].Volume {
			return false
		}
	}
	return true
}

func prop(p proto.PropList, key string) string {
	if v, ok := p[key]; ok {
		return strings.TrimRight(v.String(), "\x00")
	}
	return ""
}

func fromSinkInput(si *proto.GetSinkInputInfoReply) Stream {
	p := si.Properties
	s := Stream{
		Index:    si.SinkInputIndex,
		Media:    prop(p, "media.name"),
		Binary:   prop(p, "application.process.binary"),
		AppName:  prop(p, "application.name"),
		AppID:    firstNonEmpty(prop(p, "pipewire.access.portal.app_id"), prop(p, "application.id")),
		Channels: len(si.ChannelVolumes),
	}
	if s.Media == "" {
		s.Media = si.MediaName
	}
	for _, key := range []string{"pipewire.sec.pid", "application.process.id"} {
		if n, err := strconv.Atoi(prop(p, key)); err == nil && n > 0 {
			s.PID = n
			break
		}
	}
	if len(si.ChannelVolumes) > 0 {
		s.Volume = si.ChannelVolumes[0].Norm()
	}
	s.Name = firstNonEmpty(s.AppName, s.Binary, s.Media, fmt.Sprintf("stream %d", s.Index))
	return s
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func volumes(ch int, v float64) proto.ChannelVolumes {
	if ch < 1 {
		ch = 2
	}
	vol := proto.NormVolume(v)
	out := make(proto.ChannelVolumes, ch)
	for i := range out {
		out[i] = vol
	}
	return out
}

func (a *Client) client() (*proto.Client, int, int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.c, a.sinkCh, a.srcCh
}

// ErrOffline is returned while the audio server is unreachable.
var ErrOffline = errors.New("audio server not connected")

// SetStreamVolume sets one stream's volume (0..1 = 0..100%).
func (a *Client) SetStreamVolume(index uint32, channels int, v float64) error {
	c, _, _ := a.client()
	if c == nil {
		return ErrOffline
	}
	return c.Request(&proto.SetSinkInputVolume{SinkInputIndex: index, ChannelVolumes: volumes(channels, v)}, nil)
}

// SetMaster sets the default output device volume.
func (a *Client) SetMaster(v float64) error {
	c, ch, _ := a.client()
	if c == nil {
		return ErrOffline
	}
	return c.Request(&proto.SetSinkVolume{SinkIndex: proto.Undefined, SinkName: "@DEFAULT_SINK@", ChannelVolumes: volumes(ch, v)}, nil)
}

// SetMic sets the default input device volume.
func (a *Client) SetMic(v float64) error {
	c, _, ch := a.client()
	if c == nil {
		return ErrOffline
	}
	return c.Request(&proto.SetSourceVolume{SourceIndex: proto.Undefined, SourceName: "@DEFAULT_SOURCE@", ChannelVolumes: volumes(ch, v)}, nil)
}
