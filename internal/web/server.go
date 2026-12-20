// Package web serves the settings UI and its JSON API on localhost only.
package web

import (
	"bytes"
	"embed"
	"encoding/json"
	"io"
	"io/fs"
	"mime"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"faderd/internal/apps"
	"faderd/internal/audio"
	"faderd/internal/config"
	"faderd/internal/focus"
	"faderd/internal/mixer"
	"faderd/internal/serial"
)

//go:embed static
var static embed.FS

// State is everything the UI renders, sent on load and streamed over SSE.
type State struct {
	Version string         `json:"version"`
	Serial  serial.Status  `json:"serial"`
	Audio   audio.Status   `json:"audio"`
	Focus   focus.Status   `json:"focus"`
	Mixer   mixer.Snapshot `json:"mixer"`
	Config  config.Config  `json:"config"`
}

// Backend is implemented by the daemon.
type Backend interface {
	State() State
	SetConfig(config.Config) error
	Apps(all bool) []*apps.App
	App(id string) *apps.App
	RescanApps()
	Ports() []serial.Port
}

// Server is the HTTP server.
type Server struct {
	b    Backend
	port int
	mux  *http.ServeMux
}

// New builds the server for 127.0.0.1:port.
func New(b Backend, port int) *Server {
	s := &Server{b: b, port: port, mux: http.NewServeMux()}
	sub, _ := fs.Sub(static, "static")
	s.mux.Handle("/", http.FileServer(http.FS(sub)))
	s.mux.HandleFunc("/api/ping", func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "faderd\n") })
	s.mux.HandleFunc("/api/state", s.state)
	s.mux.HandleFunc("/api/events", s.events)
	s.mux.HandleFunc("/api/apps", s.apps)
	s.mux.HandleFunc("/api/icon", s.icon)
	s.mux.HandleFunc("/api/config", s.config)
	s.mux.HandleFunc("/api/rescan", s.rescan)
	s.mux.HandleFunc("/api/ports", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, s.b.Ports()) })
	return s
}

// ListenAndServe blocks serving on 127.0.0.1.
func (s *Server) ListenAndServe() error {
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.port)))
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 5 * time.Second}
	return srv.Serve(ln)
}

// Handler returns the guarded handler (exported for tests).
func (s *Server) Handler() http.Handler { return s.guard(s.mux) }

// guard blocks DNS rebinding (Host must be the loopback address) and
// cross-site writes (mutations need a custom header a page on another origin
// can't send without a CORS preflight, which is never granted).
func (s *Server) guard(next http.Handler) http.Handler {
	port := strconv.Itoa(s.port)
	allowed := map[string]bool{"127.0.0.1:" + port: true, "localhost:" + port: true, "[::1]:" + port: true}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !allowed[r.Host] {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data:; style-src 'self'; script-src 'self'; connect-src 'self'; frame-ancestors 'none'")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			if r.Header.Get("X-Faderd") != "1" {
				http.Error(w, "missing X-Faderd header", http.StatusForbidden)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeJSON(w http.ResponseWriter, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.b.State())
}

// events streams the state whenever it changes (checked 10x a second).
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-store")
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	var last []byte
	lastSent := time.Time{}
	for {
		data, err := json.Marshal(s.b.State())
		if err == nil && (!bytes.Equal(data, last) || time.Since(lastSent) > 15*time.Second) {
			if _, err := w.Write([]byte("data: ")); err != nil {
				return
			}
			w.Write(data)
			w.Write([]byte("\n\n"))
			fl.Flush()
			last, lastSent = data, time.Now()
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}

func (s *Server) apps(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, s.b.Apps(r.URL.Query().Get("all") == "1"))
}

func (s *Server) icon(w http.ResponseWriter, r *http.Request) {
	app := s.b.App(r.URL.Query().Get("id"))
	if app == nil || app.IconPath == "" {
		http.NotFound(w, r)
		return
	}
	ct := mime.TypeByExtension(strings.ToLower(filepath.Ext(app.IconPath)))
	if ct == "" || !strings.HasPrefix(ct, "image/") {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "max-age=3600")
	if ct == "image/svg+xml" {
		// SVGs are images here, never documents: no scripts, no external loads
		w.Header().Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; sandbox")
	}
	http.ServeFile(w, r, app.IconPath)
}

func (s *Server) config(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		writeJSON(w, s.b.State().Config)
	case http.MethodPut:
		if !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			http.Error(w, "expected JSON", http.StatusUnsupportedMediaType)
			return
		}
		var cfg config.Config
		dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&cfg); err != nil {
			http.Error(w, "bad config: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.b.SetConfig(cfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, s.b.State().Config)
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) rescan(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.b.RescanApps()
	writeJSON(w, map[string]bool{"ok": true})
}

func init() {
	_ = mime.AddExtensionType(".svg", "image/svg+xml")
	_ = mime.AddExtensionType(".js", "text/javascript")
}
