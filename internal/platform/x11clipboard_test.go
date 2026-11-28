//go:build linux

package platform

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"strings"
	"testing"
	"time"
)

type capturedXRequest struct {
	opcode byte
	body   []byte
}

func testX11Clipboard(t *testing.T) (*x11Clipboard, <-chan capturedXRequest, func()) {
	t.Helper()
	client, server := net.Pipe()
	conn := &x11Conn{
		conn:    client,
		pending: make(map[uint16]chan []byte),
		events:  make(chan []byte, 16),
		done:    make(chan struct{}),
	}
	go conn.readLoop()
	requests := make(chan capturedXRequest, 16)
	go func() {
		defer close(requests)
		var seq uint16
		for {
			head := make([]byte, 4)
			if _, err := io.ReadFull(server, head); err != nil {
				return
			}
			seq++
			length := int(binary.LittleEndian.Uint16(head[2:4])) * 4
			body := make([]byte, length-4)
			if _, err := io.ReadFull(server, body); err != nil {
				return
			}
			requests <- capturedXRequest{opcode: head[0], body: body}
			reply := make([]byte, 32)
			reply[0] = 1
			binary.LittleEndian.PutUint16(reply[2:4], seq)
			if _, err := server.Write(reply); err != nil {
				return
			}
		}
	}()
	c := &x11Clipboard{conn: conn, clipboard: 90, utf8: 1, stringAtom: 31, targets: 2, incr: 3}
	return c, requests, func() { _ = server.Close(); _ = conn.Close() }
}

func collectXRequests(t *testing.T, requests <-chan capturedXRequest, opcodes ...byte) map[byte]capturedXRequest {
	t.Helper()
	want := make(map[byte]bool, len(opcodes))
	for _, op := range opcodes {
		want[op] = true
	}
	got := make(map[byte]capturedXRequest, len(opcodes))
	for len(got) < len(want) {
		select {
		case req, ok := <-requests:
			if !ok {
				t.Fatal("X request channel closed")
			}
			if want[req.opcode] {
				got[req.opcode] = req
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("timed out waiting for X requests %v, got %v", opcodes, got)
		}
	}
	return got
}

func selectionRequest(target uint32) []byte {
	packet := make([]byte, 32)
	packet[0] = 30
	binary.LittleEndian.PutUint32(packet[4:8], 7)
	binary.LittleEndian.PutUint32(packet[8:12], 0x55)
	binary.LittleEndian.PutUint32(packet[12:16], 90)
	binary.LittleEndian.PutUint32(packet[16:20], 90)
	binary.LittleEndian.PutUint32(packet[20:24], target)
	binary.LittleEndian.PutUint32(packet[24:28], 0x66)
	return packet
}

func TestX11TargetsAdvertisement(t *testing.T) {
	c, requests, cleanup := testX11Clipboard(t)
	defer cleanup()
	c.mu.Lock()
	c.text = "hello"
	c.mu.Unlock()
	c.handleSelectionRequest(selectionRequest(c.targets))

	got := collectXRequests(t, requests, 18, 25)
	change := got[18]
	if len(change.body) < 32 {
		t.Fatalf("short ChangeProperty body: %d bytes", len(change.body))
	}
	if propertyType := binary.LittleEndian.Uint32(change.body[8:12]); propertyType != atomATOM {
		t.Fatalf("TARGETS type = %d, want %d", propertyType, atomATOM)
	}
	if format := change.body[12]; format != 32 {
		t.Fatalf("TARGETS format = %d, want 32", format)
	}
	if count := binary.LittleEndian.Uint32(change.body[16:20]); count != 3 {
		t.Fatalf("TARGETS count = %d, want 3", count)
	}
	atoms := []uint32{c.utf8, c.stringAtom, c.targets}
	for i, atom := range atoms {
		if gotAtom := binary.LittleEndian.Uint32(change.body[20+i*4 : 24+i*4]); gotAtom != atom {
			t.Fatalf("TARGETS[%d] = %d, want %d", i, gotAtom, atom)
		}
	}
	notify := got[25]
	if len(notify.body) < 40 {
		t.Fatalf("short SendEvent body: %d bytes", len(notify.body))
	}
	if notify.body[8] != 31 {
		t.Fatalf("notify event type = %d, want SelectionNotify", notify.body[8])
	}
	if target := binary.LittleEndian.Uint32(notify.body[24:28]); target != c.targets {
		t.Fatalf("notify target = %d, want %d", target, c.targets)
	}
	if property := binary.LittleEndian.Uint32(notify.body[28:32]); property != 0x66 {
		t.Fatalf("notify property = %d, want 0x66", property)
	}
}

func TestX11OversizedSelectionRejected(t *testing.T) {
	c, requests, cleanup := testX11Clipboard(t)
	defer cleanup()
	c.mu.Lock()
	c.text = strings.Repeat("x", MaxSelectionBytes+1)
	c.mu.Unlock()
	c.handleSelectionRequest(selectionRequest(c.utf8))

	notify := collectXRequests(t, requests, 25)[25]
	if len(notify.body) < 32 {
		t.Fatalf("short SendEvent body: %d bytes", len(notify.body))
	}
	if property := binary.LittleEndian.Uint32(notify.body[28:32]); property != atomNONE {
		t.Fatalf("notify property = %d, want None", property)
	}
	for {
		select {
		case req, ok := <-requests:
			if !ok {
				return
			}
			if req.opcode == 18 {
				t.Fatal("ChangeProperty sent for oversized selection")
			}
		default:
			return
		}
	}
}

func TestX11SelectionLimitsAndINCRRejection(t *testing.T) {
	c := &x11Clipboard{}
	err := c.Write(strings.Repeat("x", MaxSelectionBytes+1))
	if !errors.Is(err, ErrSelectionTooLarge) {
		t.Fatalf("Write error = %v, want %v", err, ErrSelectionTooLarge)
	}
	if c.text != "" {
		t.Fatal("oversized text was stored")
	}
	if err := checkSelectionSize(MaxSelectionBytes); err != nil {
		t.Fatalf("limit boundary rejected: %v", err)
	}
	if _, err := selectionText(32, 3, make([]byte, 4), 3); !errors.Is(err, ErrSelectionUnsupported) {
		t.Fatalf("INCR error = %v, want %v", err, ErrSelectionUnsupported)
	}
	text, err := selectionText(8, 31, []byte("ok"), 3)
	if err != nil || text != "ok" {
		t.Fatalf("plain selection = %q, %v", text, err)
	}
}
