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
	status        Status
	cfg           *config.Config
	peers         []Peer
	lines         []string
	setErr        error
	handoffErr    error
	connectErr    error
	debugErr      error
	secretErr     error
	saved         []byte
	handoffTo     string
	handoffCall   int
	connectionOps []string
	role          string
	connected     bool
	debug         bool
}

func newFakeBackend() *fakeBackend {
	return &fakeBackend{
		status: Status{
			DeviceID:         "cm-test-self",
			Platform:         "fake",
			ActiveController: "cm-test-self",
			Connected:        true,
			ConnectedPeers:   1,
			Role:             RoleController,
			Debug:            false,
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

func (f *fakeBackend) Connect(_ context.Context, role string) error {
	f.connectionOps = append(f.connectionOps, "connect:"+role)
	if f.connectErr != nil {
		return f.connectErr
	}
	f.role = role
	f.connected = true
	return nil
}

func (f *fakeBackend) Disconnect(context.Context) error {
	f.connectionOps = append(f.connectionOps, "disconnect")
	f.connected = false
	return nil
}

func (f *fakeBackend) Role() string { return f.role }

func (f *fakeBackend) SetDebug(_ context.Context, enabled bool) error {
	if f.debugErr != nil {
		return f.debugErr
	}
	f.debug = enabled
	return nil
}

func (f *fakeBackend) Debug() bool { return f.debug }

func (f *fakeBackend) Secret() (string, error) {
	if f.secretErr != nil {
		return "", f.secretErr
	}
	return f.cfg.Secret, nil
}

type noExtrasBackend struct{ Backend }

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
		{http.MethodPost, "/api/connection", `{"action":"connect","role":"listener"}`},
		{http.MethodPost, "/api/debug", `{"enabled":true}`},
		{http.MethodGet, "/api/secret", ""},
		{http.MethodGet, "/api/topology", ""},
		{http.MethodPut, "/api/topology", `{"version":3,"monitors":[],"neighbors":{}}`},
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
	if !got.Connected || got.Role != RoleController || got.Debug {
		t.Fatalf("unexpected connection status: %+v", got)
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

func TestConnectionEndpoint(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	connect := request(s, http.MethodPost, "/api/connection", `{"action":"CONNECT","role":"controller"}`, s.token)
	if connect.Code != http.StatusOK {
		t.Fatalf("connect status = %d: %s", connect.Code, connect.Body.String())
	}
	if !strings.Contains(connect.Body.String(), `"connected":true`) {
		t.Fatalf("connect response = %s", connect.Body.String())
	}
	if len(backend.connectionOps) != 1 || backend.connectionOps[0] != "connect:controller" || !backend.connected || backend.role != RoleController {
		t.Fatalf("connect not forwarded: ops=%v connected=%t role=%q", backend.connectionOps, backend.connected, backend.role)
	}
	disconnect := request(s, http.MethodPost, "/api/connection", `{"action":"disconnect"}`, s.token)
	if disconnect.Code != http.StatusOK {
		t.Fatalf("disconnect status = %d: %s", disconnect.Code, disconnect.Body.String())
	}
	if len(backend.connectionOps) != 2 || backend.connectionOps[1] != "disconnect" || backend.connected {
		t.Fatalf("disconnect not forwarded: ops=%v connected=%t", backend.connectionOps, backend.connected)
	}

	for _, body := range []string{`{"action":"connect","role":"admin"}`, `{"action":"pause"}`, `{"action":"connect"}`} {
		bad := request(s, http.MethodPost, "/api/connection", body, s.token)
		if bad.Code != http.StatusBadRequest {
			t.Errorf("body %s status = %d, want 400", body, bad.Code)
		}
	}
	unsupported := newTestServer(t, noExtrasBackend{Backend: newFakeBackend()})
	rec := request(unsupported, http.MethodPost, "/api/connection", `{"action":"connect","role":"listener"}`, unsupported.token)
	if rec.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported connection status = %d: %s", rec.Code, rec.Body.String())
	}
	backend.connectErr = fmt.Errorf("peer is offline")
	failed := request(s, http.MethodPost, "/api/connection", `{"action":"connect","role":"listener"}`, s.token)
	if failed.Code != http.StatusBadRequest {
		t.Fatalf("failed connect status = %d: %s", failed.Code, failed.Body.String())
	}
}

func TestDebugEndpoint(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	rec := request(s, http.MethodPost, "/api/debug", `{"enabled":true}`, s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("debug status = %d: %s", rec.Code, rec.Body.String())
	}
	if !backend.debug || strings.Contains(rec.Body.String(), `"restart_required":true`) {
		t.Fatalf("debug not applied live: debug=%t body=%s", backend.debug, rec.Body.String())
	}

	plain := newFakeBackend()
	fallback := newTestServer(t, noExtrasBackend{Backend: plain})
	rec = request(fallback, http.MethodPost, "/api/debug", `{"enabled":true}`, fallback.token)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"restart_required":true`) {
		t.Fatalf("debug fallback status = %d: %s", rec.Code, rec.Body.String())
	}
	if !plain.cfg.Debug {
		t.Fatal("debug fallback did not persist the setting")
	}

	missing := request(s, http.MethodPost, "/api/debug", `{}`, s.token)
	if missing.Code != http.StatusBadRequest {
		t.Fatalf("missing enabled status = %d", missing.Code)
	}
	backend.debugErr = fmt.Errorf("logger is unavailable")
	failed := request(s, http.MethodPost, "/api/debug", `{"enabled":false}`, s.token)
	if failed.Code != http.StatusBadRequest {
		t.Fatalf("failed debug status = %d: %s", failed.Code, failed.Body.String())
	}
}

func TestSecretEndpoint(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	rec := request(s, http.MethodGet, "/api/secret", "", s.token)
	if rec.Code != http.StatusOK {
		t.Fatalf("secret status = %d: %s", rec.Code, rec.Body.String())
	}
	var got struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Secret != testSecret {
		t.Fatalf("secret = %q, want %q", got.Secret, testSecret)
	}
	unsupported := newTestServer(t, noExtrasBackend{Backend: backend})
	notImplemented := request(unsupported, http.MethodGet, "/api/secret", "", unsupported.token)
	if notImplemented.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported secret status = %d: %s", notImplemented.Code, notImplemented.Body.String())
	}
	backend.secretErr = fmt.Errorf("config is unavailable")
	failed := request(s, http.MethodGet, "/api/secret", "", s.token)
	if failed.Code != http.StatusBadRequest {
		t.Fatalf("failed secret status = %d: %s", failed.Code, failed.Body.String())
	}
}

func TestTopologyEndpoint(t *testing.T) {
	backend := newFakeBackend()
	s := newTestServer(t, backend)
	get := request(s, http.MethodGet, "/api/topology", "", s.token)
	if get.Code != http.StatusOK {
		t.Fatalf("get status = %d: %s", get.Code, get.Body.String())
	}
	var current topology.Layout
	if err := json.Unmarshal(get.Body.Bytes(), &current); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if current.Version != 3 || len(current.Monitors) != 1 {
		t.Fatalf("unexpected layout: %+v", current)
	}

	body := `{"version":4,"monitors":[{"id":"m2","x":0,"y":0,"width":1280,"height":720,"scale":1,"rotation":0}],"neighbors":{"m2":{"right":{"device_id":"cm-test-peer","monitor_id":"display-1"}}}}`
	put := request(s, http.MethodPut, "/api/topology", body, s.token)
	if put.Code != http.StatusOK {
		t.Fatalf("put status = %d: %s", put.Code, put.Body.String())
	}
	if backend.cfg.LayoutVersion != 4 || len(backend.cfg.Monitors) != 1 || backend.cfg.Monitors[0].ID != "m2" {
		t.Fatalf("topology not saved: %+v", backend.cfg)
	}
	neighbor, ok := backend.cfg.Neighbors["m2"][topology.EdgeRight]
	if !ok || neighbor.DeviceID != "cm-test-peer" {
		t.Fatalf("neighbour not saved: %+v", backend.cfg.Neighbors)
	}

	invalid := `{"version":4,"monitors":[{"id":"m2","x":0,"y":0,"width":1280,"height":720,"scale":1,"rotation":0}],"neighbors":{"m2":{"right":{"device_id":"cm-test-self","monitor_id":"display-1"}}}}`
	bad := request(s, http.MethodPut, "/api/topology", invalid, s.token)
	if bad.Code != http.StatusBadRequest {
		t.Fatalf("invalid topology status = %d: %s", bad.Code, bad.Body.String())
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
