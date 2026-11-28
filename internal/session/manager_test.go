package session

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/discovery"
)

type emptyDiscovery struct{ ch chan discovery.Peer }

func (d *emptyDiscovery) Start(context.Context) error  { return nil }
func (d *emptyDiscovery) Peers() <-chan discovery.Peer { return d.ch }
func (d *emptyDiscovery) Close() error                 { return nil }

func testPort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	_ = l.Close()
	return port
}

func await(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestDisconnectIsReversibleAndStaysDown(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ports := map[string]int{"a": testPort(t), "b": testPort(t)}
	managers := map[string]*Manager{}
	for _, id := range []string{"a", "b"} {
		m, err := New(id, []byte("shared-secret-at-least-16"), ports[id], &emptyDiscovery{ch: make(chan discovery.Peer, 4)})
		if err != nil {
			t.Fatal(err)
		}
		if err := m.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func(m *Manager) { _ = m.Close() }(m)
		managers[id] = m
	}
	a, b := managers["a"], managers["b"]
	address := fmt.Sprintf("127.0.0.1:%d", ports["b"])
	if err := a.ConnectToContext(ctx, "b", address); err != nil {
		t.Fatal(err)
	}
	await(t, "initial connection", func() bool { return a.Connected("b") && b.Connected("a") })

	if err := a.Disconnect(ctx); err != nil {
		t.Fatal(err)
	}
	await(t, "both sides disconnected", func() bool { return !a.Connected("b") && !b.Connected("a") })
	gotDisconnectEvent := false
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && !gotDisconnectEvent {
		select {
		case ev := <-a.PeerEvents():
			if !ev.Connected && ev.DeviceID == "b" {
				gotDisconnectEvent = true
			}
		case <-time.After(10 * time.Millisecond):
		}
	}
	if !gotDisconnectEvent {
		t.Fatal("missing disconnect peer event")
	}

	time.Sleep(1200 * time.Millisecond)
	if a.Connected("b") || b.Connected("a") {
		t.Fatal("retry loop reconnected while paused")
	}
	if err := a.ConnectToContext(ctx, "b", address); err != nil {
		t.Fatal(err)
	}
	await(t, "reconnect", func() bool { return a.Connected("b") && b.Connected("a") })
}
