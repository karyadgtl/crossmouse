package controller_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/karyadgtl/crossmouse/internal/controller"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
	"github.com/karyadgtl/crossmouse/internal/topology"
	"github.com/karyadgtl/crossmouse/internal/transport"
)

type meshSend struct {
	to      string
	type_   event.Type
	payload any
}

type fakeMesh struct {
	mu         sync.Mutex
	sends      []meshSend
	active     string
	handoffErr error
}

func (m *fakeMesh) Send(_ context.Context, to string, t event.Type, payload any) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if t == event.TypeHandoff && m.handoffErr != nil {
		return m.handoffErr
	}
	m.sends = append(m.sends, meshSend{to: to, type_: t, payload: payload})
	return nil
}

func (m *fakeMesh) Broadcast(context.Context, event.Type, any) error { return nil }

func (m *fakeMesh) SetActive(id string) {
	m.mu.Lock()
	m.active = id
	m.mu.Unlock()
}

func (m *fakeMesh) Active() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *fakeMesh) Handoffs() []event.Handoff {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []event.Handoff
	for _, send := range m.sends {
		if h, ok := send.payload.(event.Handoff); ok {
			out = append(out, h)
		}
	}
	return out
}

func handoffLayouts() (topology.Layout, topology.Layout) {
	a := topology.Layout{
		Version:   1,
		Monitors:  []topology.Monitor{{ID: "a", Width: 1920, Height: 1080, Scale: 1}},
		Neighbors: topology.Map{"a": {topology.EdgeRight: {DeviceID: "b", MonitorID: "b"}}},
	}
	b := topology.Layout{
		Version:  1,
		Monitors: []topology.Monitor{{ID: "b", Width: 1920, Height: 1080, Scale: 1}},
		Neighbors: topology.Map{"b": {
			topology.EdgeLeft:  {DeviceID: "a", MonitorID: "a"},
			topology.EdgeRight: {DeviceID: "c", MonitorID: "c"},
		}},
	}
	return a, b
}

func sendHandoff(t *testing.T, ctx context.Context, c *controller.Controller, from string, h event.Handoff) error {
	t.Helper()
	return c.HandleMessage(ctx, from, transport.Message{Type: event.TypeHandoff, Payload: &h})
}

func TestSenderOwnsGrabAndCursorReceiverDoesNot(t *testing.T) {
	ctx := context.Background()
	layoutA, layoutB := handoffLayouts()
	platA, platB := platform.NewFake(layoutA), platform.NewFake(layoutB)
	meshA, meshB := &fakeMesh{}, &fakeMesh{}
	cA, err := controller.New("a", layoutA, platA, meshA, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	cB, err := controller.New("b", layoutB, platB, meshB, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := platB.Grab(); err != nil {
		t.Fatal(err)
	}
	if err := platB.HideCursor(); err != nil {
		t.Fatal(err)
	}

	if err := cA.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if !platA.Grabbed() || !platA.CursorHidden() {
		t.Fatalf("sender grab=%v hidden=%v, want both true", platA.Grabbed(), platA.CursorHidden())
	}
	handoffs := meshA.Handoffs()
	if len(handoffs) != 1 {
		t.Fatalf("sender sent %d handoffs, want 1", len(handoffs))
	}
	if err := sendHandoff(t, ctx, cB, "a", handoffs[0]); err != nil {
		t.Fatal(err)
	}
	if platB.Grabbed() || platB.CursorHidden() {
		t.Fatalf("receiver grab=%v hidden=%v, want both false", platB.Grabbed(), platB.CursorHidden())
	}
	if state := cB.State(); state.Mode != "receiving" || state.Token != handoffs[0].Token {
		t.Fatalf("receiver state = %+v, want receiving token %s", state, handoffs[0].Token)
	}
}

func TestReceivingModeDoesNotStartNewHandoff(t *testing.T) {
	ctx := context.Background()
	layoutA, layoutB := handoffLayouts()
	platA, platB := platform.NewFake(layoutA), platform.NewFake(layoutB)
	meshA, meshB := &fakeMesh{}, &fakeMesh{}
	cA, err := controller.New("a", layoutA, platA, meshA, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	cB, err := controller.New("b", layoutB, platB, meshB, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := cA.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	h := meshA.Handoffs()[0]
	if err := sendHandoff(t, ctx, cB, "a", h); err != nil {
		t.Fatal(err)
	}
	token := cB.State().Token

	other := h
	other.Token = "different-token"
	if err := sendHandoff(t, ctx, cB, "a", other); err == nil {
		t.Fatal("second handoff while receiving was accepted")
	}
	if state := cB.State(); state.Mode != "receiving" || state.Token != token {
		t.Fatalf("second handoff changed state to %+v", state)
	}

	for _, point := range []topology.Point{{X: 1919, Y: 500}, {X: 1920, Y: 500}} {
		if err := cB.HandleLocal(ctx, event.InputEvent{Kind: event.MoveAbsolute, X: point.X, Y: point.Y}); err != nil {
			t.Fatal(err)
		}
	}
	if sends := meshB.Handoffs(); len(sends) != 0 {
		t.Fatalf("local crossing while receiving sent %d handoffs", len(sends))
	}
	if state := cB.State(); state.Mode != "receiving" || state.Token != token {
		t.Fatalf("local crossing changed state to %+v", state)
	}
}

func TestCyclicPathRejected(t *testing.T) {
	ctx := context.Background()
	layoutA, layoutB := handoffLayouts()
	layoutB.Neighbors["b"][topology.EdgeRight] = topology.Neighbor{DeviceID: "a", MonitorID: "a"}
	platA, platB := platform.NewFake(layoutA), platform.NewFake(layoutB)
	meshA, meshB := &fakeMesh{}, &fakeMesh{}
	cA, err := controller.New("a", layoutA, platA, meshA, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	cB, err := controller.New("b", layoutB, platB, meshB, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := cA.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := sendHandoff(t, ctx, cB, "a", meshA.Handoffs()[0]); err != nil {
		t.Fatal(err)
	}
	token := cB.State().Token

	err = cB.HandleMessage(ctx, "a", transport.Message{
		Type: event.TypeInput,
		Payload: &event.Input{Token: token, Events: []event.InputEvent{
			{Kind: event.MoveAbsolute, X: 1919, Y: 500},
			{Kind: event.MoveAbsolute, X: 1920, Y: 500},
		}},
	})
	if err == nil || !strings.Contains(err.Error(), "cyclic") {
		t.Fatalf("cyclic path error = %v, want cyclic path rejection", err)
	}
	if sends := meshB.Handoffs(); len(sends) != 0 {
		t.Fatalf("cyclic path sent %d handoffs", len(sends))
	}
	if state := cB.State(); state.Mode != "receiving" || state.Token != token {
		t.Fatalf("cyclic path changed state to %+v", state)
	}
}

func TestHandoffSendFailureReturnsToIdle(t *testing.T) {
	ctx := context.Background()
	layoutA, _ := handoffLayouts()
	plat := platform.NewFake(layoutA)
	mesh := &fakeMesh{handoffErr: errors.New("send failed")}
	c, err := controller.New("a", layoutA, plat, mesh, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RequestHandoff(ctx, "b"); err == nil {
		t.Fatal("handoff send error was not returned")
	}
	if state := c.State(); state.Mode != "idle" || state.Token != "" || state.Target != "" || len(state.Path) != 0 {
		t.Fatalf("state after send failure = %+v, want idle", state)
	}
	if plat.Grabbed() || plat.CursorHidden() {
		t.Fatalf("grab=%v hidden=%v after send failure, want both false", plat.Grabbed(), plat.CursorHidden())
	}
	if mesh.Active() != "" {
		t.Fatalf("active controller after send failure = %q, want empty", mesh.Active())
	}
}

func TestReleaseForPeerClearsOnlyMatchingHandoff(t *testing.T) {
	ctx := context.Background()
	layoutA, _ := handoffLayouts()
	plat := platform.NewFake(layoutA)
	mesh := &fakeMesh{}
	c, err := controller.New("a", layoutA, plat, mesh, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := c.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	c.ReleaseForPeer("other")
	if state := c.State(); state.Mode != "sending" {
		t.Fatalf("unrelated peer release changed state to %+v", state)
	}
	c.ReleaseForPeer("b")
	if state := c.State(); state.Mode != "idle" || state.Token != "" {
		t.Fatalf("state after release = %+v, want idle", state)
	}
	if plat.Grabbed() || plat.CursorHidden() {
		t.Fatalf("grab=%v hidden=%v after release, want both false", plat.Grabbed(), plat.CursorHidden())
	}
	if mesh.Active() != "" {
		t.Fatalf("active controller after release = %q, want empty", mesh.Active())
	}
}

func TestReleaseForPeerDuringReceiving(t *testing.T) {
	ctx := context.Background()
	layoutA, layoutB := handoffLayouts()
	platA, platB := platform.NewFake(layoutA), platform.NewFake(layoutB)
	meshA, meshB := &fakeMesh{}, &fakeMesh{}
	cA, err := controller.New("a", layoutA, platA, meshA, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	cB, err := controller.New("b", layoutB, platB, meshB, nil, "none")
	if err != nil {
		t.Fatal(err)
	}
	if err := cA.RequestHandoff(ctx, "b"); err != nil {
		t.Fatal(err)
	}
	if err := sendHandoff(t, ctx, cB, "a", meshA.Handoffs()[0]); err != nil {
		t.Fatal(err)
	}
	if state := cB.State(); state.Mode != "receiving" {
		t.Fatalf("receiver mode = %q, want receiving", state.Mode)
	}

	cB.ReleaseForPeer("a")
	if state := cB.State(); state.Mode != "idle" || state.Token != "" || len(state.Path) != 0 {
		t.Fatalf("state after source disconnect = %+v, want idle", state)
	}
	if meshB.Active() != "" {
		t.Fatalf("active controller after source disconnect = %q, want empty", meshB.Active())
	}
}
