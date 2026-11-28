package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/config"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

const testSecret = "a-very-long-shared-secret-value"

type fakeBackend struct {
	status      Status
	cfg         *config.Config
	peers       []Peer
	lines       []string
	setErr      error
	handoffErr  error
	saved       []byte
	handoffTo   string
	handoffCall int
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		status: Status{
			DeviceID:         "cm-test-self",
			Platform:         "fake",
			ActiveController: "cm-test-self",
			ConnectedPeers:   1,
			LinkState:        "up",
			HandoffMode:      "idle",
			LayoutVersion:    3,
			Monitors:         []topology.Monitor{{ID: "m1", X: 0, Y: 0, Width: 1920, Height: 1080, Scale: 1}},
		},
		cfg: &config.Config{
			DeviceID:      "cm-test-self",
			Secret:        testSecret,
			ListenPort:    52800,
			LayoutVersion: 3,
			Monitors:      []topology.Monitor{{ID: "m1", X: 0, Y: 0, Width: 1920, Height: 1080, Scale: 1}},
			Neighbors:     topology.Map{},
			Clipboard:     true,
			PanicHotkey:   "ctrl+alt+shift+q",
		},
		peers: []Peer{{DeviceID: "cm-test-peer", Address: "127.0.0.1:52801", Connected: true, Discovered: true, LayoutVersion: 4, LastSeen: time.Unix(1, 0).UTC()}},
		lines: []string{"2026-01-01T00:00:00Z started as cm-test-self", "2026-01-01T00:00:01Z secret " + testSecret},
	}
}

func (f *fakeBackend) Status() Status { return f.status }

func (f *fakeBackend) Config() (*config.Config, error) {
	clone := *f.cfg
	return &clone, nil
}

func (f *fakeBackend) SetConfig(data []byte) error {
	if f.setErr != nil {
		return f.setErr
	}
	var next config.Config
	if err := json.Unmarshal(data, &next); err != nil {
		return err
	}
	if next.Secret == "" || next.Secret == Redacted {
		next.Secret = f.cfg.Secret
	}
	if err := next.Validate(); err != nil {
		return err
	}
	f.cfg = &next
	f.saved = append([]byte(nil), data...)
	return nil
}

func (f *fakeBackend) Peers() []Peer { return f.peers }
func (f *fakeBackend) Log(int) []string {
	return redactLines(append([]string(nil), f.lines...), f.cfg.Secret)
}

func (f *fakeBackend) Handoff(_ context.Context, deviceID string) error {
	f.handoffCall++
	f.handoffTo = deviceID
	return f.handoffErr
}

func newTestServer(t *testing.T, backend Backend) *Server {
	t.Helper()
	s, err := New(backend, "2.0.0-test")
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func request(s *Server, method, path, body, token string) *httptest.ResponseRecorder {
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, path, reader)
	req.Host = "127.0.0.1:52800"
	if token != "" {
		req.Header.Set(TokenHeader, token)
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestApplyConfigUpdatePreservesMaskedSecret(t *testing.T) {
	backend := newFakeBackend()
	body, err := json.Marshal(map[string]any{
		"device_id":      backend.cfg.DeviceID,
		"secret":         Redacted,
		"listen_port":    52800,
		"layout_version": 3,
		"monitors":       backend.cfg.Monitors,
		"neighbors":      backend.cfg.Neighbors,
		"clipboard":      false,
		"panic_hotkey":   "ctrl+alt+shift+q",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	next, err := applyConfigUpdate(backend.cfg, body)
	if err != nil {
		t.Fatalf("apply: %v", err)
	}
	if next.Secret != testSecret || next.Clipboard {
		t.Fatalf("unexpected update: secret=%q clipboard=%t", next.Secret, next.Clipboard)
	}

	invalid := []byte(`{"device_id":"bad id","secret":"` + Redacted + `"}`)
	if _, err := applyConfigUpdate(backend.cfg, invalid); err == nil {
		t.Fatal("expected validation error")
	}
}

func TestRedactLines(t *testing.T) {
	lines := redactLines([]string{"before " + testSecret + " after", "clean"}, testSecret)
	if lines[0] != "before "+Redacted+" after" || lines[1] != "clean" {
		t.Fatalf("unexpected redaction: %v", lines)
	}
	if got := redactLines([]string{"clean"}, ""); len(got) != 1 || got[0] != "clean" {
		t.Fatalf("empty secret changed lines: %v", got)
	}
}

func TestIndexSetsTokenCookieAndServesFrontend(t *testing.T) {
	s := newTestServer(t, newFakeBackend())
	rec := request(s, http.MethodGet, "/", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "CrossMouse") {
		t.Fatal("index does not contain dashboard markup")
	}
	found := false
	for _, cookie := range rec.Result().Cookies() {
		if cookie.Name == TokenCookie && cookie.Value == s.token && cookie.SameSite == http.SameSiteStrictMode {
			found = true
		}
	}
	if !found {
		t.Fatalf("token cookie not set correctly: %v", rec.Result().Cookies())
	}
	css := request(s, http.MethodGet, "/static/style.css", "", "")
	if css.Code != http.StatusOK {
		t.Fatalf("css status = %d, want 200", css.Code)
	}
	js := request(s, http.MethodGet, "/static/app.js", "", "")
	if js.Code != http.StatusOK {
		t.Fatalf("js status = %d, want 200", js.Code)
	}
}

func TestTokenRejectedOnEveryEndpoint(t *testing.T) {
	cases := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/api/status", ""},
		{http.MethodGet, "/api/config", ""},
		{http.MethodPost, "/api/config", `{"device_id":"cm-test-self"}`},
		{http.MethodGet, "/api/peers", ""},
		{http.MethodGet, "/api/log", ""},
		{http.MethodPost, "/api/handoff", `{"device_id":"cm-test-peer"}`},
	}
	for _, tc := range cases {
		for _, token := range []string{"", "wrong-token"} {
			rec := request(newTestServer(t, newFakeBackend()), tc.method, tc.path, tc.body, token)
			if rec.Code != http.StatusUnauthorized {
				t.Errorf("%s %s token %q: status = %d, want 401", tc.method, tc.path, token, rec.Code)
			}
		}
	}
}

func TestStatusEndpoint(t *testing.T) {
	s := newTestServer(t, newFakeBackend())
	rec := request(s, http.MethodGet, "/api/status", "", s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var got Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.DeviceID != "cm-test-self" || got.ActiveController != "cm-test-self" || got.ConnectedPeers != 1 || got.LinkState != "up" {
		t.Fatalf("unexpected status: %+v", got)
	}
	if len(got.Monitors) != 1 || got.LayoutVersion != 3 {
		t.Fatalf("unexpected layout: %+v", got)
	}
}

func TestConfigEndpoints(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	get := request(s, http.MethodGet, "/api/config", "", s.token)
	if get.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", get.Code, get.Body.String())
	}
	body := get.Body.String()
	if strings.Contains(body, testSecret) {
		t.Fatalf("config get leaked secret: %s", body)
	}
	var view ConfigView
	if err := json.Unmarshal(get.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if view.Secret != Redacted || !view.RestartRequired {
		t.Fatalf("unexpected config view: %+v", view)
	}

	post := request(s, http.MethodPost, "/api/config", body, s.token)
	if post.Code != http.StatusOK {
		t.Fatalf("post status = %d: %s", post.Code, post.Body.String())
	}
	if backend.cfg.Secret != testSecret {
		t.Fatalf("secret changed after masked save: %q", backend.cfg.Secret)
	}

	invalid := `{"device_id":"bad id","listen_port":52800,"secret":"` + Redacted + `"}`
	bad := request(s, http.MethodPost, "/api/config", invalid, s.token)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid config status = %d: %s", bad.Code, bad.Body.String())
	}
	if !strings.Contains(bad.Body.String(), "error") {
		t.Fatalf("validation error not surfaced: %s", bad.Body.String())
	}
}

func TestPeersEndpoint(t *testing.T) {
	s := newTestServer(t, newFakeBackend())
	rec := request(s, http.MethodGet, "/api/peers", "", s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Peers []Peer `json:"peers"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Peers) != 1 || !got.Peers[0].Connected || got.Peers[0].LayoutVersion != 4 {
		t.Fatalf("unexpected peers: %+v", got.Peers)
	}
}

func TestLogEndpointRedactsSecret(t *testing.T) {
	s := newTestServer(t, newFakeBackend())
	rec := request(s, http.MethodGet, "/api/log?limit=20", "", s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), testSecret) {
		t.Fatalf("log leaked secret: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), Redacted) {
		t.Fatalf("log did not mark redaction: %s", rec.Body.String())
	}
	bad := request(s, http.MethodGet, "/api/log?limit=0", "", s.token)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("bad limit status = %d", bad.Code)
	}
}

func TestHandoffEndpoint(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	rec := request(s, http.MethodPost, "/api/handoff", `{"device_id":"cm-test-peer"}`, s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	if backend.handoffCall != 1 || backend.handoffTo != "cm-test-peer" {
		t.Fatalf("handoff not forwarded: calls=%d target=%q", backend.handoffCall, backend.handoffTo)
	}

	backend.handoffErr = fmt.Errorf("peer is not connected")
	failed := request(s, http.MethodPost, "/api/handoff", `{"device_id":"cm-test-peer"}`, s.token)
	if failed.Code != http.StatusBadRequest {
		t.Fatalf("failed handoff status = %d: %s", failed.Code, failed.Body.String())
	}

	invalid := request(s, http.MethodPost, "/api/handoff", `{"device_id":"  "}`, s.token)
	if invalid.Code != http.StatusBadRequest {
		t.Fatalf("invalid handoff status = %d", invalid.Code)
	}
}

func TestLoopbackHostAndOriginChecks(t *testing.T) {
	s := newTestServer(t, newFakeBackend())
	for _, host := range []string{"example.com", "192.168.1.10", "example.com:8080"} {
		req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
		req.Host = host
		req.Header.Set(TokenHeader, s.token)
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("host %q: status = %d, want 403", host, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/api/status", nil)
	req.Host = "127.0.0.1:52800"
	req.Header.Set(TokenHeader, s.token)
	req.Header.Set("Origin", "http://evil.example")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", rec.Code)
	}
}

func TestListenBindsLoopbackOnly(t *testing.T) {
	listener, err := Listen(0)
	if err != nil {
		t.Fatalf("Listen: %v", err)
	}
	defer listener.Close()
	addr, ok := listener.Addr().(*net.TCPAddr)
	if !ok || !addr.IP.IsLoopback() {
		t.Fatalf("listener address is not loopback: %v", listener.Addr())
	}
	if addr.IP.To4() == nil {
		t.Fatalf("listener is not IPv4 loopback: %v", addr.IP)
	}
}
