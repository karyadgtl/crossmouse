//go:build linux && live_x11

package platform

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

func TestLiveX11InjectionAndCapture(t *testing.T) {
	display := os.Getenv("DISPLAY")
	if display == "" {
		t.Skip("DISPLAY is not set; start Xvfb or run scripts/live-x11.sh")
	}
	conn, err := connectX11(display)
	if err != nil {
		t.Skipf("cannot connect to X11 display %q: %v", display, err)
	}
	defer conn.Close()
	t.Logf("X11 root=0x%x screen=%dx%d resource=0x%x mask=0x%x", conn.root, conn.screenW, conn.screenH, conn.resourceID, conn.idMask)

	if op, ev, err := conn.queryExtension("XTEST"); err != nil || op == 0 {
		t.Fatalf("XTEST extension is unavailable: op=%d err=%v", op, err)
	} else {
		t.Logf("XTEST opcode=%d first-event=%d", op, ev)
	}
	recordOp, _, err := conn.queryExtension("RECORD")
	if err != nil || recordOp == 0 {
		t.Fatalf("RECORD extension is unavailable: op=%d err=%v", recordOp, err)
	}
	if err := conn.recordQueryVersion(context.Background(), recordOp); err != nil {
		t.Fatalf("RecordQueryVersion: %v", err)
	}

	p := &x11Platform{
		display: display,
		conn:    conn,
		keys:    map[uint8]string{38: "a"},
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := make(chan event.InputEvent, 64)
	if err := p.StartCapture(ctx, out); err != nil {
		t.Fatalf("StartCapture: %v", err)
	}
	defer p.StopCapture()

	injections := []event.InputEvent{
		{Kind: event.MoveRelative, DX: 12, DY: 8},
		{Kind: event.Button, Button: "left", Pressed: true},
		{Kind: event.Button, Button: "left", Pressed: false},
		{Kind: event.Key, Key: "a", Pressed: true},
		{Kind: event.Key, Key: "a", Pressed: false},
	}
	for _, e := range injections {
		if err := p.Inject(e); err != nil {
			t.Fatalf("Inject(%+v): %v", e, err)
		}
	}

	seen := make(map[event.Kind]int)
	deadline := time.After(5 * time.Second)
	for len(seen) < 3 {
		select {
		case e := <-out:
			seen[e.Kind]++
		case <-deadline:
			t.Fatalf("timed out waiting for captured events; got %v", seen)
		}
	}
	if seen[event.MoveAbsolute] == 0 || seen[event.Button] == 0 || seen[event.Key] == 0 {
		t.Fatalf("expected move, button and key events; got %v", seen)
	}
	t.Logf("captured %d move, %d button, %d key events", seen[event.MoveAbsolute], seen[event.Button], seen[event.Key])
}

func TestLiveX11ClipboardRoundTrip(t *testing.T) {
	display := os.Getenv("DISPLAY")
	if display == "" {
		t.Skip("DISPLAY is not set; start Xvfb or run scripts/live-x11.sh")
	}
	writer, err := newX11Clipboard(display)
	if err != nil {
		t.Skipf("cannot create clipboard owner on %q: %v", display, err)
	}
	defer writer.Close()
	reader, err := newX11Clipboard(display)
	if err != nil {
		t.Fatalf("cannot create clipboard reader: %v", err)
	}
	defer reader.Close()
	t.Logf("writer window=%d reader window=%d", writer.window, reader.window)

	const text = "crossmouse-live-clipboard"
	if err := writer.Write(text); err != nil {
		t.Fatalf("clipboard Write: %v", err)
	}
	got, err := reader.Read()
	if err != nil {
		t.Fatalf("clipboard Read: %v", err)
	}
	if got != text {
		t.Fatalf("clipboard round-trip: got %q, want %q", got, text)
	}
}
