package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"faderd/internal/apps"
	"faderd/internal/config"
	"faderd/internal/serial"
)

type fakeBackend struct{ cfg config.Config }

func (f *fakeBackend) State() State { return State{Config: f.cfg} }
func (f *fakeBackend) SetConfig(c config.Config) error {
	if err := c.Validate(); err != nil {
		return err
	}
	_ = c.Normalize()
	f.cfg = c
	return nil
}
func (f *fakeBackend) Apps(bool) []*apps.App { return nil }
func (f *fakeBackend) App(string) *apps.App  { return nil }
func (f *fakeBackend) RescanApps()           {}
func (f *fakeBackend) Ports() []serial.Port  { return nil }

func do(h http.Handler, method, host, body string, hdr map[string]string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "http://"+host+"/api/config", strings.NewReader(body))
	r.Host = host
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestGuard(t *testing.T) {
	b := &fakeBackend{cfg: config.Default()}
	h := New(b, 47811).Handler()
	good := map[string]string{"X-Faderd": "1", "Content-Type": "application/json"}
	body := `{"serial":{"port":"/dev/ttyACM0","baud":9600,"adc_max":1023},"invert":false,"noise_reduction":"low","ui":{"port":47811,"browser":""},"sliders":[{"name":"A","targets":["master","app:x.desktop"]}]}`

	if w := do(h, "GET", "evil.example:47811", "", nil); w.Code != http.StatusForbidden {
		t.Errorf("DNS-rebinding host allowed: %d", w.Code)
	}
	if w := do(h, "PUT", "127.0.0.1:47811", body, map[string]string{"Content-Type": "application/json"}); w.Code != http.StatusForbidden {
		t.Errorf("PUT without X-Faderd allowed: %d", w.Code)
	}
	if w := do(h, "PUT", "127.0.0.1:47811", body, map[string]string{"X-Faderd": "1", "Content-Type": "text/plain"}); w.Code != http.StatusUnsupportedMediaType {
		t.Errorf("non-JSON PUT: %d", w.Code)
	}
	if w := do(h, "PUT", "127.0.0.1:47811", strings.Replace(body, "master", "bogus", 1), good); w.Code != http.StatusBadRequest {
		t.Errorf("invalid target accepted: %d", w.Code)
	}
	w := do(h, "PUT", "localhost:47811", body, good)
	if w.Code != http.StatusOK {
		t.Fatalf("good PUT: %d %s", w.Code, w.Body)
	}
	if b.cfg.Serial.Port != "/dev/ttyACM0" || b.cfg.Sliders[0].Targets[1] != "app:x" {
		t.Errorf("config not applied/normalized: %+v", b.cfg)
	}
	if w := do(h, "GET", "127.0.0.1:47811", "", nil); w.Code != http.StatusOK || w.Header().Get("Content-Security-Policy") == "" {
		t.Errorf("GET state: %d csp=%q", w.Code, w.Header().Get("Content-Security-Policy"))
	}
}
