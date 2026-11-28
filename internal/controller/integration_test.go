package controller_test

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/clipboard"
	"github.com/karyadgtl/crossmouse/internal/controller"
	"github.com/karyadgtl/crossmouse/internal/discovery"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
	"github.com/karyadgtl/crossmouse/internal/session"
	"github.com/karyadgtl/crossmouse/internal/topology"
	"github.com/karyadgtl/crossmouse/internal/transport"
)

type staticDiscovery struct {
	self  string
	peers []discovery.Peer
	ch    chan discovery.Peer
}

func (d *staticDiscovery) Start(ctx context.Context) error {
	for _, peer := range d.peers {
		select {
		case d.ch <- peer:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (d *staticDiscovery) Peers() <-chan discovery.Peer { return d.ch }
func (d *staticDiscovery) Close() error                 { close(d.ch); return nil }

func freePort(t *testing.T) int {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := listener.Addr().(*net.TCPAddr).Port
	_ = listener.Close()
	return port
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestThreeDeviceHandoffPathAndClipboard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	ids := []string{"a", "b", "c"}
	ports := []int{freePort(t), freePort(t), freePort(t)}
	layouts := map[string]topology.Layout{
		"a": {
			Version:   1,
			Monitors:  []topology.Monitor{{ID: "a", Width: 1920, Height: 1080, Scale: 1}},
			Neighbors: topology.Map{"a": {topology.EdgeRight: {DeviceID: "b", MonitorID: "b"}}},
		},
		"b": {
			Version:  1,
			Monitors: []topology.Monitor{{ID: "b", Width: 1920, Height: 1080, Scale: 1}},
			Neighbors: topology.Map{"b": {
				topology.EdgeLeft:  {DeviceID: "a", MonitorID: "a"},
				topology.EdgeRight: {DeviceID: "c", MonitorID: "c"},
			}},
		},
		"c": {
			Version:   1,
			Monitors:  []topology.Monitor{{ID: "c", Width: 1920, Height: 1080, Scale: 1}},
			Neighbors: topology.Map{"c": {topology.EdgeLeft: {DeviceID: "b", MonitorID: "b"}}},
		},
	}

	managers := map[string]*session.Manager{}
	platforms := map[string]*platform.Fake{}
	clips := map[string]*clipboard.Manager{}
	controllers := map[string]*controller.Controller{}
	secret := []byte("shared-secret-at-least-16")

	for i, id := range ids {
		var peers []discovery.Peer
		for j, other := range ids {
			if i != j {
				peers = append(peers, discovery.Peer{DeviceID: other, Addr: "127.0.0.1", Port: ports[j], LayoutVersion: 1})
			}
		}
		d := &staticDiscovery{self: id, peers: peers, ch: make(chan discovery.Peer, len(peers))}
		manager, err := session.New(id, secret, ports[i], d)
		if err != nil {
			t.Fatal(err)
		}
		if err := manager.Start(ctx); err != nil {
			t.Fatal(err)
		}
		managers[id] = manager
	}

	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if err := managers[ids[i]].ConnectTo(ids[j], fmt.Sprintf("127.0.0.1:%d", ports[j])); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, id := range ids {
		waitFor(t, id+" to see both peers", func() bool { return len(managers[id].Peers()) == 2 })
	}

	for _, id := range ids {
		plat := platform.NewFake(layouts[id])
		clip := clipboard.New(id, true, plat.Clipboard(), managers[id])
		ctrl, err := controller.New(id, layouts[id], plat, managers[id], clip, "none")
		if err != nil {
			t.Fatal(err)
		}
		platforms[id] = plat
		clips[id] = clip
		controllers[id] = ctrl
	}

	for _, id := range ids {
		defer func(id string) { _ = managers[id].Close() }(id)
	}

	for _, id := range ids {
		capture := make(chan event.InputEvent, 32)
		if err := platforms[id].StartCapture(ctx, capture); err != nil {
			t.Fatal(err)
		}
		go func(id string, capture <-chan event.InputEvent) {
			for {
				select {
				case <-ctx.Done():
					return
				case e := <-capture:
					if err := controllers[id].HandleLocal(ctx, e); err != nil {
						t.Errorf("%s failed to handle local event: %v", id, err)
					}
				}
			}
		}(id, capture)
	}

	for _, id := range ids {
		go func(id string) {
			for {
				select {
				case <-ctx.Done():
					return
				case in := <-managers[id].Inbound():
					if in.Message.Type == event.TypeClipboard {
						if payload, ok := in.Message.Payload.(*event.Clipboard); ok {
							_ = clips[id].Handle(payload)
						}
					}
					if err := controllers[id].HandleMessage(ctx, in.From, in.Message); err != nil {
						t.Errorf("%s failed to handle %s from %s: %v", id, in.Message.Type, in.From, err)
					}
				}
			}
		}(id)
	}

	clips["a"].SetLocal("hello from a")
	if err := platforms["a"].Move(topology.Point{X: 1919, Y: 500}); err != nil {
		t.Fatal(err)
	}
	if err := platforms["a"].Move(topology.Point{X: 1920, Y: 500}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "b to receive handoff", func() bool { return controllers["b"].State().Mode == "receiving" })

	bToken := controllers["b"].State().Token
	for _, point := range []topology.Point{{X: 1919, Y: 500}, {X: 1920, Y: 500}} {
		msg := transport.Message{
			Type: event.TypeInput,
			Payload: &event.Input{Token: bToken, Events: []event.InputEvent{
				{Kind: event.MoveAbsolute, X: point.X, Y: point.Y},
			}},
		}
		if err := controllers["b"].HandleMessage(ctx, "a", msg); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "c to receive handoff", func() bool { return controllers["c"].State().Mode == "receiving" })

	state := controllers["c"].State()
	wantPath := []string{"a", "b", "c"}
	if len(state.Path) != len(wantPath) {
		t.Fatalf("path = %v, want %v", state.Path, wantPath)
	}
	for i := range wantPath {
		if state.Path[i] != wantPath[i] {
			t.Fatalf("path = %v, want %v", state.Path, wantPath)
		}
	}
	waitFor(t, "clipboard to reach c", func() bool {
		text, _ := platforms["c"].Clipboard().Read()
		return text == "hello from a"
	})

	for _, id := range ids {
		waitFor(t, "encrypted heartbeats from "+id, func() bool {
			for _, other := range ids {
				if other == id {
					continue
				}
				if !managers[other].Connected(id) {
					return false
				}
			}
			return true
		})
	}
	if len(managers["a"].Peers()) != 2 || len(managers["b"].Peers()) != 2 || len(managers["c"].Peers()) != 2 {
		t.Fatal("mesh is not fully connected")
	}
	_ = transport.Version
}

func TestControllerGrabberIsWrappedByFiltered(t *testing.T) {
	layout := topology.Layout{
		Version:  1,
		Monitors: []topology.Monitor{{ID: "a", Width: 100, Height: 100, Scale: 1}},
	}
	plat := platform.NewFake(layout)
	filtered := platform.NewFiltered(plat)
	grabber, ok := any(filtered).(platform.Grabber)
	if !ok {
		t.Fatal("Filtered does not expose Grabber")
	}
	if err := grabber.Grab(); err != nil {
		t.Fatal(err)
	}
	if !plat.Grabbed() {
		t.Fatal("grab did not reach the fake platform")
	}
}
