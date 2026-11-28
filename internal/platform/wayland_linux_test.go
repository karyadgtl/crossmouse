//go:build linux

package platform

import (
	"encoding/binary"
	"math"
	"net"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

func TestWaylandAbsoluteFallbackToRelative(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	sender := &eisConn{conn: client, sender: true, device: 1, pointer: 2, serial: 7, emulating: true}
	p := &waylandPlatform{sender: sender, held: map[string]bool{}, cursor: topology.Point{X: 100, Y: 100}}

	frames := make(chan eisMessage, 4)
	go func() {
		probe := &eisConn{conn: server}
		for {
			h, args, err := probe.readMessage()
			if err != nil {
				close(frames)
				return
			}
			frames <- eisMessage{object: h.object, opcode: h.opcode, args: args}
		}
	}()

	if err := p.Inject(event.InputEvent{Kind: event.MoveAbsolute, X: 140, Y: 90}); err != nil {
		t.Fatalf("Inject(MoveAbsolute): %v", err)
	}
	select {
	case msg := <-frames:
		if msg.object != 2 || msg.opcode != 1 {
			t.Fatalf("first frame = object %d opcode %d; want relative pointer motion", msg.object, msg.opcode)
		}
		x, y := decodeEISFloatArgs(t, msg.args)
		if x != 40 || y != -10 {
			t.Errorf("relative delta = %v, %v; want 40, -10", x, y)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for relative motion")
	}
	position, err := p.CursorPosition()
	if err != nil {
		t.Fatalf("CursorPosition: %v", err)
	}
	if position.X != 140 || position.Y != 90 {
		t.Errorf("cursor = %+v; want {140 90}", position)
	}
}

func decodeEISFloatArgs(t *testing.T, args []byte) (float64, float64) {
	t.Helper()
	if len(args) != 8 {
		t.Fatalf("float args length = %d; want 8", len(args))
	}
	x := math.Float32frombits(binary.LittleEndian.Uint32(args[:4]))
	y := math.Float32frombits(binary.LittleEndian.Uint32(args[4:]))
	return float64(x), float64(y)
}
