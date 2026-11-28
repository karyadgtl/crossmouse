//go:build linux

package platform

import (
	"encoding/binary"
	"math"
	"net"
	"reflect"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

type eisMessage struct {
	object uint64
	opcode uint32
	args   []byte
}

func eisTestInject(t *testing.T, e event.InputEvent, setup func(*eisConn)) []eisMessage {
	t.Helper()
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	c := &eisConn{
		conn:      client,
		sender:    true,
		device:    1,
		serial:    7,
		events:    make(chan event.InputEvent, 4),
		emulating: true,
	}
	if setup != nil {
		setup(c)
	}
	frames := make(chan eisMessage, 8)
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
	if err := c.Inject(e); err != nil {
		t.Fatalf("Inject(%+v): %v", e, err)
	}
	var got []eisMessage
	for i := 0; i < 2; i++ {
		select {
		case msg, ok := <-frames:
			if !ok {
				t.Fatal("EIS connection closed before all frames arrived")
			}
			got = append(got, msg)
		case <-time.After(2 * time.Second):
			t.Fatal("timed out waiting for EIS frames")
		}
	}
	return got
}

func TestEISInjectNormalizedEvents(t *testing.T) {
	setup := func(c *eisConn) {
		c.pointer = 2
		c.pointerAbsolute = 3
		c.button = 4
		c.keyboard = 5
		c.scroll = 6
		c.regions = []eisRegion{{offsetX: 100, offsetY: 50, width: 1920, height: 1080}}
	}
	cases := []struct {
		name   string
		event  event.InputEvent
		object uint64
		opcode uint32
		args   []byte
	}{
		{"relative motion", event.InputEvent{Kind: event.MoveRelative, DX: 12, DY: -8}, 2, 1, eisFloatArgs(12, -8)},
		{"absolute motion", event.InputEvent{Kind: event.MoveAbsolute, X: 300, Y: 200}, 3, 1, eisFloatArgs(200, 150)},
		{"back button", event.InputEvent{Kind: event.Button, Button: "back", Pressed: true}, 4, 1, u32Args(0x113, 1)},
		{"f1 key", event.InputEvent{Kind: event.Key, Key: "f1", Pressed: true}, 5, 1, u32Args(59, 1)},
		{"punctuation key", event.InputEvent{Kind: event.Key, Key: "semicolon"}, 5, 1, u32Args(39, 0)},
		{"scroll", event.InputEvent{Kind: event.Scroll, DY: 1}, 6, 2, u32Args(0, 120)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			frames := eisTestInject(t, tc.event, setup)
			if frames[0].object != tc.object || frames[0].opcode != tc.opcode {
				t.Fatalf("first frame = object %d opcode %d; want object %d opcode %d", frames[0].object, frames[0].opcode, tc.object, tc.opcode)
			}
			if !reflect.DeepEqual(frames[0].args, tc.args) {
				t.Errorf("args = %v; want %v", frames[0].args, tc.args)
			}
			if frames[1].object != 1 || frames[1].opcode != 3 || len(frames[1].args) != 12 {
				t.Errorf("frame = %+v; want device frame on object 1", frames[1])
			}
		})
	}
}

func TestEISInjectRequiresAbsolutePointer(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	c := &eisConn{conn: client, sender: true, device: 1, pointer: 2, emulating: true}
	go func() {
		buf := make([]byte, 64)
		_, _ = server.Read(buf)
	}()
	err := c.Inject(event.InputEvent{Kind: event.MoveAbsolute, X: 10, Y: 10})
	if err != errEISAbsoluteUnavailable {
		t.Fatalf("Inject without absolute pointer = %v; want errEISAbsoluteUnavailable", err)
	}
}

func TestEISAbsolutePointTable(t *testing.T) {
	cases := []struct {
		name         string
		x, y         float64
		regions      []eisRegion
		wantX, wantY float64
	}{
		{"no region uses raw coordinates", 300, 200, nil, 300, 200},
		{"inside region", 300, 200, []eisRegion{{100, 50, 1920, 1080}}, 200, 150},
		{"outside region is clamped", 10, 10, []eisRegion{{100, 50, 1920, 1080}}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			x, y := eisAbsolutePoint(tc.x, tc.y, tc.regions)
			if x != tc.wantX || y != tc.wantY {
				t.Errorf("eisAbsolutePoint = %v, %v; want %v, %v", x, y, tc.wantX, tc.wantY)
			}
		})
	}
}

func TestEISReceiverEventNormalization(t *testing.T) {
	c := &eisConn{
		pointerAbsolute: 2,
		scroll:          3,
		button:          4,
		keyboard:        5,
		events:          make(chan event.InputEvent, 8),
	}
	calls := []struct {
		object uint64
		opcode uint32
		args   []byte
		want   event.InputEvent
	}{
		{2, 1, eisFloatArgs(640, 480), event.InputEvent{Kind: event.MoveAbsolute, X: 640, Y: 480}},
		{3, 2, u32Args(120, ^uint32(119)), event.InputEvent{Kind: event.Scroll, DX: 1, DY: -1}},
		{4, 1, u32Args(0x114, 1), event.InputEvent{Kind: event.Button, Button: "forward", Pressed: true}},
		{5, 2, u32Args(70, 0), event.InputEvent{Kind: event.Key, Key: "f12"}},
	}
	for _, call := range calls {
		c.handleEvent(eisHeader{object: call.object, opcode: call.opcode}, call.args)
	}
	for i, call := range calls {
		select {
		case got := <-c.events:
			got.Timestamp, call.want.Timestamp = 0, 0
			if got != call.want {
				t.Errorf("event %d = %+v; want %+v", i, got, call.want)
			}
		default:
			t.Fatalf("event %d was not emitted", i)
		}
	}
}

func TestEISHandshakeInterfaces(t *testing.T) {
	want := map[string]bool{
		"ei_pointer_absolute": true,
		"ei_scroll":           true,
		"ei_pointer":          true,
		"ei_button":           true,
		"ei_keyboard":         true,
	}
	for _, iface := range eisInterfaces {
		delete(want, iface)
	}
	if len(want) != 0 {
		t.Errorf("EIS handshake is missing interfaces: %v", want)
	}
}

func TestEISFloatArgsPreserveValue(t *testing.T) {
	args := eisFloatArgs(-12.5, 480)
	if len(args) != 8 {
		t.Fatalf("args length = %d; want 8", len(args))
	}
	x := math.Float32frombits(binary.LittleEndian.Uint32(args[:4]))
	y := math.Float32frombits(binary.LittleEndian.Uint32(args[4:]))
	if x != -12.5 || y != 480 {
		t.Errorf("decoded floats = %v, %v; want -12.5, 480", x, y)
	}
}
