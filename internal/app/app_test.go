package app

import (
	"context"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/config"
	"github.com/karyadgtl/crossmouse/internal/controller"
	"github.com/karyadgtl/crossmouse/internal/debuglog"
	"github.com/karyadgtl/crossmouse/internal/discovery"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
	"github.com/karyadgtl/crossmouse/internal/session"
	"github.com/karyadgtl/crossmouse/internal/topology"
	"github.com/karyadgtl/crossmouse/internal/transport"
)

type fakeSession struct {
	mu              sync.Mutex
	inbound         chan session.Inbound
	peerEvents      chan session.PeerEvent
	active          string
	closeCalls      int
	connected       map[string]bool
	connectCalls    []string
	disconnectCalls int
	startCalls      int
}

func newFakeSession() *fakeSession {
	return &fakeSession{
		inbound:    make(chan session.Inbound, 8),
		peerEvents: make(chan session.PeerEvent, 8),
		connected:  make(map[string]bool),
	}
}

func (f *fakeSession) Start(context.Context) error {
	f.mu.Lock()
	f.startCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeSession) ConnectToContext(ctx context.Context, id, address string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.connectCalls = append(f.connectCalls, id+"@"+address)
	f.connected[id] = true
	return nil
}

func (f *fakeSession) Disconnect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disconnectCalls++
	f.connected = make(map[string]bool)
	return nil
}

func (f *fakeSession) Close() error {
	f.mu.Lock()
	f.closeCalls++
	f.mu.Unlock()
	return nil
}

func (f *fakeSession) SetActive(id string) {
	f.mu.Lock()
	f.active = id
	f.mu.Unlock()
}

func (f *fakeSession) ActiveController() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.active
}

func (f *fakeSession) Connected(id string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.connected[id]
}

func (f *fakeSession) Peers() []session.PeerState {
	f.mu.Lock()
	defer f.mu.Unlock()
	states := make([]session.PeerState, 0, len(f.connected))
	for id := range f.connected {
		states = append(states, session.PeerState{DeviceID: id})
	}
	sort.Slice(states, func(i, j int) bool { return states[i].DeviceID < states[j].DeviceID })
	return states
}

func (f *fakeSession) Send(context.Context, string, event.Type, any) error { return nil }

func (f *fakeSession) Broadcast(context.Context, event.Type, any) error { return nil }

func (f *fakeSession) Inbound() <-chan session.Inbound { return f.inbound }

func (f *fakeSession) PeerEvents() <-chan session.PeerEvent { return f.peerEvents }

func (f *fakeSession) CloseCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closeCalls
}

func (f *fakeSession) ConnectCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.connectCalls...)
}

func (f *fakeSession) DisconnectCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.disconnectCalls
}

func (f *fakeSession) StartCalls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.startCalls
}

type fakeFinder struct {
	peers []discovery.Peer
}

func (f *fakeFinder) Start(context.Context) error  { return nil }
func (f *fakeFinder) Peers() <-chan discovery.Peer { return nil }
func (f *fakeFinder) Close() error                 { return nil }
func (f *fakeFinder) Snapshot() []discovery.Peer   { return append([]discovery.Peer(nil), f.peers...) }

type countingPlatform struct {
	platform.Platform
	mu        sync.Mutex
	releases  int
	ungrabs   int
	closeCall int
}

func (p *countingPlatform) ReleaseAllKeys() error {
	p.mu.Lock()
	p.releases++
	p.mu.Unlock()
	return p.Platform.ReleaseAllKeys()
}

func (p *countingPlatform) Grab() error {
	if g, ok := p.Platform.(platform.Grabber); ok {
		return g.Grab()
	}
	return nil
}

func (p *countingPlatform) Ungrab() error {
	p.mu.Lock()
	p.ungrabs++
	p.mu.Unlock()
	if g, ok := p.Platform.(platform.Grabber); ok {
		return g.Ungrab()
	}
	return nil
}

func (p *countingPlatform) HideCursor() error {
	if v, ok := p.Platform.(platform.CursorVisibility); ok {
		return v.HideCursor()
	}
	return nil
}

func (p *countingPlatform) ShowCursor() error {
	if v, ok := p.Platform.(platform.CursorVisibility); ok {
		return v.ShowCursor()
	}
	return nil
}

func (p *countingPlatform) Close() error {
	p.mu.Lock()
	p.closeCall++
	p.mu.Unlock()
	return p.Platform.Close()
}

func (p *countingPlatform) counts() (int, int, int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.releases, p.ungrabs, p.closeCall
}

func newTestApp(t *testing.T) (*App, *countingPlatform, *fakeSession, *controller.Controller) {
	t.Helper()
	layout := topology.Layout{
		Version:   1,
		Monitors:  []topology.Monitor{{ID: "a", Width: 1920, Height: 1080, Scale: 1}},
		Neighbors: topology.Map{"a": {topology.EdgeRight: {DeviceID: "b", MonitorID: "b"}}},
	}
	underlying := platform.NewFake(layout)
	plat := &countingPlatform{Platform: underlying}
	mesh := newFakeSession()
	ctrl, err := controller.New("a", layout, plat, mesh, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	a := &App{
		cfg: &config.Config{
			DeviceID:      "a",
			Secret:        "0123456789abcdef",
			ListenPort:    52800,
			LayoutVersion: 1,
			Monitors:      layout.Monitors,
			Neighbors:     layout.Neighbors,
		},
		platform:   plat,
		session:    mesh,
		controller: ctrl,
		finder: &fakeFinder{peers: []discovery.Peer{
			{DeviceID: "a", Addr: "127.0.0.1", Port: 52800},
			{DeviceID: "b", Addr: "127.0.0.1", Port: 52801},
		}},
	}
	return a, plat, mesh, ctrl
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestPeerLoopReleasesOnLinkLoss(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, plat, mesh, ctrl := newTestApp(t)
	if err := ctrl.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	fake := plat.Platform.(*platform.Fake)
	if !fake.Grabbed() || !fake.CursorHidden() {
		t.Fatalf("handoff did not grab sender: grab=%v hidden=%v", fake.Grabbed(), fake.CursorHidden())
	}

	done := make(chan struct{})
	go func() { a.peerLoop(ctx); close(done) }()
	mesh.peerEvents <- session.PeerEvent{DeviceID: "b", Connected: false}
	waitFor(t, "link-loss release", func() bool {
		return ctrl.State().Mode == "idle" && !fake.Grabbed() && !fake.CursorHidden() && mesh.ActiveController() == ""
	})
	cancel()
	<-done
	_, ungrabs, _ := plat.counts()
	if ungrabs < 1 {
		t.Fatalf("ungrab calls after link loss = %d, want at least 1", ungrabs)
	}
}

func TestContextCancellationAndCloseReleaseOnce(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	a, plat, mesh, ctrl := newTestApp(t)
	if err := ctrl.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}

	done := make(chan struct{})
	go func() { a.peerLoop(ctx); close(done) }()
	cancel()
	<-done
	waitFor(t, "cancellation release", func() bool { return ctrl.State().Mode == "idle" })
	_, ungrabsAfterCancel, _ := plat.counts()

	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	_, ungrabsAfterClose, platformCloses := plat.counts()
	if ungrabsAfterClose != ungrabsAfterCancel {
		t.Fatalf("ungrabs after Close = %d, want %d (exactly once)", ungrabsAfterClose, ungrabsAfterCancel)
	}
	if platformCloses != 1 {
		t.Fatalf("platform Close calls = %d, want 1", platformCloses)
	}
	if mesh.CloseCalls() != 1 {
		t.Fatalf("session Close calls = %d, want 1", mesh.CloseCalls())
	}
}

func TestCloseReleasesActiveHandoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, plat, mesh, ctrl := newTestApp(t)
	if err := ctrl.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	if state := ctrl.State(); state.Mode != "idle" || state.Token != "" || state.Target != "" {
		t.Fatalf("state after Close = %+v, want idle", state)
	}
	fake := plat.Platform.(*platform.Fake)
	if fake.Grabbed() || fake.CursorHidden() {
		t.Fatalf("grab=%v hidden=%v after Close, want both false", fake.Grabbed(), fake.CursorHidden())
	}
	releases, ungrabs, _ := plat.counts()
	if releases < 1 || ungrabs != 1 {
		t.Fatalf("release=%d ungrab=%d after Close, want >=1 and 1", releases, ungrabs)
	}
	if mesh.CloseCalls() != 1 {
		t.Fatalf("session Close calls = %d, want 1", mesh.CloseCalls())
	}
}

func TestConnectUsesDiscoveredPeer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, _, mesh, _ := newTestApp(t)
	if err := a.Connect(ctx, "unknown"); err == nil {
		t.Fatal("Connect with invalid role succeeded")
	}
	if err := a.Connect(ctx, "listener"); err != nil {
		t.Fatal(err)
	}
	calls := mesh.ConnectCalls()
	if len(calls) != 1 || calls[0] != "b@127.0.0.1:52801" {
		t.Fatalf("Connect calls = %v, want [b@127.0.0.1:52801]", calls)
	}
	if !a.session.Connected("b") {
		t.Fatal("peer b is not connected after Connect")
	}
	if mesh.StartCalls() != 1 {
		t.Fatalf("session Start calls = %d, want 1", mesh.StartCalls())
	}
	if err := a.Connect(ctx, "controller"); err != nil {
		t.Fatal(err)
	}
	if got := len(mesh.ConnectCalls()); got != 1 {
		t.Fatalf("second Connect added %d calls, want none", got-1)
	}
}

func TestRoleReflectsControllerMode(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, _, _, ctrl := newTestApp(t)
	if got := a.Role(); got != "idle" {
		t.Fatalf("Role at rest = %q, want idle", got)
	}
	if err := ctrl.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if got := a.Role(); got != "sender" {
		t.Fatalf("Role while sending = %q, want sender", got)
	}
	ctrl.Release()
	msg := transport.Message{Type: event.TypeHandoff, Payload: &event.Handoff{
		Token: "accept-token", From: "b", To: "a", MonitorID: "a",
		X: 1920, Y: 500, Path: []string{"b", "a"},
	}}
	if err := ctrl.HandleMessage(ctx, "b", msg); err != nil {
		t.Fatal(err)
	}
	if got := a.Role(); got != "receiver" {
		t.Fatalf("Role while receiving = %q, want receiver", got)
	}
}

func TestDisconnectReleasesHandoffAndReconnects(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, plat, mesh, ctrl := newTestApp(t)
	if err := ctrl.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := a.Connect(ctx, "listener"); err != nil {
		t.Fatal(err)
	}
	if err := a.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	if state := ctrl.State(); state.Mode != "idle" || state.Token != "" || state.Target != "" {
		t.Fatalf("state after Disconnect = %+v, want idle", state)
	}
	if got := a.Role(); got != "idle" {
		t.Fatalf("Role after Disconnect = %q, want idle", got)
	}
	if got := a.session.ActiveController(); got != "" {
		t.Fatalf("active controller after Disconnect = %q, want empty", got)
	}
	if got := mesh.DisconnectCalls(); got != 1 {
		t.Fatalf("session disconnect calls = %d, want 1", got)
	}
	if a.session.Connected("b") {
		t.Fatal("peer b still connected after Disconnect")
	}
	fake := plat.Platform.(*platform.Fake)
	if fake.Grabbed() || fake.CursorHidden() {
		t.Fatalf("grab=%v hidden=%v after Disconnect, want both false", fake.Grabbed(), fake.CursorHidden())
	}
	if err := a.Connect(ctx, "controller"); err != nil {
		t.Fatal(err)
	}
	if !a.session.Connected("b") {
		t.Fatal("peer b is not connected after reconnect")
	}
}

func TestSetDebugTogglesLoggerWithoutLosingLines(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a, _, _, _ := newTestApp(t)
	dir := t.TempDir()
	a.cfgPath = filepath.Join(dir, "config.json")
	if err := config.Save(a.cfgPath, a.cfg); err != nil {
		t.Fatal(err)
	}
	l, err := debuglog.New("")
	if err != nil {
		t.Fatal(err)
	}
	a.SetLogger(l)
	l.Printf("before toggle")
	if err := a.SetDebug(ctx, true); err != nil {
		t.Fatal(err)
	}
	if !a.Debug() || !a.cfg.Debug {
		t.Fatal("Debug is false after SetDebug(true)")
	}
	logPath := filepath.Join(dir, "debug.log")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "before toggle") {
		t.Fatalf("debug.log lost earlier line: %q", data)
	}
	l.Printf("while on")
	if err := a.SetDebug(ctx, false); err != nil {
		t.Fatal(err)
	}
	if a.Debug() || a.cfg.Debug {
		t.Fatal("Debug is true after SetDebug(false)")
	}
	l.Printf("while off")
	data, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "while off") {
		t.Fatalf("debug.log kept writing after SetDebug(false): %q", data)
	}
	if lines := l.Lines(10); len(lines) != 3 {
		t.Fatalf("in-memory lines = %d, want 3", len(lines))
	}
	if cfg, err := config.Load(a.cfgPath); err != nil {
		t.Fatal(err)
	} else if cfg.Debug {
		t.Fatal("config debug is true after SetDebug(false)")
	}
	if err := a.SetDebug(ctx, true); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"before toggle", "while on", "while off"} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("debug.log lost %q after re-enable: %q", want, data)
		}
	}
	if cfg, err := config.Load(a.cfgPath); err != nil {
		t.Fatal(err)
	} else if !cfg.Debug {
		t.Fatal("config debug is false after SetDebug(true)")
	}
}
