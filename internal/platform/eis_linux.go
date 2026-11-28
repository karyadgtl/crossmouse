//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"math"
	"net"
	"os"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

type eisConn struct {
	conn       net.Conn
	sender     bool
	mu         sync.Mutex
	stateMu    sync.Mutex
	connection uint64
	seat       uint64
	device     uint64
	pointer    uint64
	button     uint64
	keyboard   uint64
	serial     uint32
	sequence   uint32
	bound      map[string]uint64
	emulating  bool
	events     chan event.InputEvent
	closed     bool
}

var eisEpoch = time.Now()

func eisTimestamp() uint64 { return uint64(time.Since(eisEpoch).Microseconds()) }

func newEISConn(fd int, sender bool) (*eisConn, error) {
	file := os.NewFile(uintptr(fd), "eis")
	if file == nil {
		return nil, fmt.Errorf("invalid EIS file descriptor")
	}
	conn, err := net.FileConn(file)
	_ = file.Close()
	if err != nil {
		return nil, fmt.Errorf("adopt EIS fd: %w", err)
	}
	c := &eisConn{conn: conn, sender: sender, bound: make(map[string]uint64), events: make(chan event.InputEvent, 128)}
	if err := c.handshake(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	go c.readLoop()
	return c, nil
}

func (c *eisConn) handshake() error {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	version, err := c.readHandshakeVersion(ctx)
	if err != nil {
		return err
	}
	if version < 1 {
		version = 1
	}
	c.write(0, 0, u32Args(uint32(version))...)
	contextType := uint32(1)
	if c.sender {
		contextType = 2
	}
	c.write(0, 2, u32Args(contextType)...)
	c.writeString(0, 3, "crossmouse")
	for _, iface := range []string{"ei_connection", "ei_callback", "ei_seat", "ei_device", "ei_pointer", "ei_button", "ei_keyboard"} {
		args := u32Args(1)
		args = append(lengthPrefixed(iface), args...)
		c.write(0, 4, args...)
	}
	c.write(0, 1)
	return nil
}

func (c *eisConn) readHandshakeVersion(ctx context.Context) (uint32, error) {
	_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	defer func() { _ = c.conn.SetReadDeadline(time.Time{}) }()
	header, args, err := c.readMessage()
	if err != nil {
		return 0, err
	}
	_ = ctx
	if header.object != 0 || header.opcode != 0 || len(args) < 4 {
		return 0, fmt.Errorf("EIS handshake did not start with handshake_version")
	}
	return binary.LittleEndian.Uint32(args[:4]), nil
}

type eisHeader struct {
	object uint64
	length uint32
	opcode uint32
}

func (c *eisConn) readMessage() (eisHeader, []byte, error) {
	head := make([]byte, 16)
	if err := readFull(c.conn, head); err != nil {
		return eisHeader{}, nil, err
	}
	h := eisHeader{
		object: binary.LittleEndian.Uint64(head[0:8]),
		length: binary.LittleEndian.Uint32(head[8:12]),
		opcode: binary.LittleEndian.Uint32(head[12:16]),
	}
	if h.length < 16 || h.length > 1<<20 {
		return eisHeader{}, nil, fmt.Errorf("invalid EIS message length %d", h.length)
	}
	args := make([]byte, int(h.length)-16)
	if err := readFull(c.conn, args); err != nil {
		return eisHeader{}, nil, err
	}
	return h, args, nil
}

func readFull(conn net.Conn, buf []byte) error {
	read := 0
	for read < len(buf) {
		n, err := conn.Read(buf[read:])
		if err != nil {
			return err
		}
		read += n
	}
	return nil
}

func (c *eisConn) readLoop() {
	for {
		h, args, err := c.readMessage()
		if err != nil {
			return
		}
		c.handleEvent(h, args)
	}
}

func (c *eisConn) handleEvent(h eisHeader, args []byte) {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	switch {
	case h.object == 0 && h.opcode == 2 && len(args) >= 12:
		c.serial = binary.LittleEndian.Uint32(args[:4])
		c.connection = binary.LittleEndian.Uint64(args[4:12])
	case h.object == c.connection && c.connection != 0 && h.opcode == 1 && len(args) >= 12:
		c.seat = binary.LittleEndian.Uint64(args[:8])
	case h.object == c.seat && c.seat != 0:
		switch h.opcode {
		case 2:
			if len(args) < 12 {
				return
			}
			mask := binary.LittleEndian.Uint64(args[:8])
			name, _, err := readLengthString(args[8:])
			if err != nil {
				return
			}
			c.bound[name] |= mask
		case 3:
			var mask uint64
			for _, name := range []string{"ei_pointer", "ei_button", "ei_keyboard"} {
				mask |= c.bound[name]
			}
			if mask != 0 {
				c.write(c.seat, 1, u64Args(mask)...)
			}
		case 4:
			if len(args) >= 8 {
				c.device = binary.LittleEndian.Uint64(args[:8])
			}
		}
	case h.object == c.device && c.device != 0:
		switch h.opcode {
		case 5:
			if len(args) < 12 {
				return
			}
			id := binary.LittleEndian.Uint64(args[:8])
			name, _, err := readLengthString(args[8:])
			if err != nil {
				return
			}
			switch name {
			case "ei_pointer":
				c.pointer = id
			case "ei_button":
				c.button = id
			case "ei_keyboard":
				c.keyboard = id
			}
		case 7:
			if len(args) >= 4 {
				c.serial = binary.LittleEndian.Uint32(args[:4])
			}
			if c.sender {
				c.write(c.device, 1, u32Args(c.serial, c.sequence)...)
				c.sequence++
				c.emulating = true
			}
		case 8, 10:
			c.emulating = false
		}
	case h.object == c.pointer && c.pointer != 0 && h.opcode == 1 && len(args) >= 8:
		x := math.Float32frombits(binary.LittleEndian.Uint32(args[:4]))
		y := math.Float32frombits(binary.LittleEndian.Uint32(args[4:8]))
		c.emit(event.InputEvent{Kind: event.MoveRelative, DX: float64(x), DY: float64(y), Timestamp: time.Now().UnixMilli()})
	case h.object == c.button && c.button != 0 && h.opcode == 1 && len(args) >= 8:
		button := binary.LittleEndian.Uint32(args[:4])
		pressed := binary.LittleEndian.Uint32(args[4:8]) == 1
		c.emit(event.InputEvent{Kind: event.Button, Button: eISButtonName(button), Pressed: pressed, Timestamp: time.Now().UnixMilli()})
	case h.object == c.keyboard && c.keyboard != 0 && h.opcode == 2 && len(args) >= 8:
		code := binary.LittleEndian.Uint32(args[:4])
		pressed := binary.LittleEndian.Uint32(args[4:8]) == 1
		c.emit(event.InputEvent{Kind: event.Key, Key: eISKeyName(code), Pressed: pressed, Timestamp: time.Now().UnixMilli()})
	}
}

func eISButtonName(code uint32) string {
	switch code {
	case 0x110:
		return "left"
	case 0x111:
		return "right"
	case 0x112:
		return "middle"
	default:
		return fmt.Sprintf("button-%d", code)
	}
}

func (c *eisConn) emit(e event.InputEvent) {
	select {
	case c.events <- e:
	default:
	}
}

func (c *eisConn) write(object uint64, opcode uint32, args ...byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return
	}
	packet := make([]byte, 16, 16+len(args))
	binary.LittleEndian.PutUint64(packet[0:8], object)
	binary.LittleEndian.PutUint32(packet[8:12], uint32(16+len(args)))
	binary.LittleEndian.PutUint32(packet[12:16], opcode)
	packet = append(packet, args...)
	_, _ = c.conn.Write(packet)
}

func (c *eisConn) writeString(object uint64, opcode uint32, value string) {
	c.write(object, opcode, lengthPrefixed(value)...)
}

func (c *eisConn) Inject(e event.InputEvent) error {
	if !c.sender {
		return fmt.Errorf("EIS connection is not a sender")
	}
	c.stateMu.Lock()
	device, serial := c.device, c.serial
	pointer, button, keyboard := c.pointer, c.button, c.keyboard
	start := !c.emulating
	if start {
		c.sequence++
		c.emulating = true
	}
	sequence := c.sequence
	c.stateMu.Unlock()
	if device == 0 {
		return fmt.Errorf("EIS device is unavailable")
	}
	if start {
		c.write(device, 1, u32Args(serial, sequence)...)
	}
	switch e.Kind {
	case event.MoveRelative:
		if pointer == 0 {
			return fmt.Errorf("EIS pointer is unavailable")
		}
		args := make([]byte, 8)
		binary.LittleEndian.PutUint32(args[0:4], math.Float32bits(float32(e.DX)))
		binary.LittleEndian.PutUint32(args[4:8], math.Float32bits(float32(e.DY)))
		c.write(pointer, 1, args...)
	case event.Button:
		if button == 0 {
			return fmt.Errorf("EIS button device is unavailable")
		}
		code := map[string]uint32{"left": 0x110, "middle": 0x112, "right": 0x111}[e.Button]
		if code == 0 {
			return fmt.Errorf("unknown button %q", e.Button)
		}
		state := uint32(0)
		if e.Pressed {
			state = 1
		}
		c.write(button, 1, u32Args(code, state)...)
	case event.Key:
		if keyboard == 0 {
			return fmt.Errorf("EIS keyboard is unavailable")
		}
		code, ok := eISKeyCode(e.Key)
		if !ok {
			return fmt.Errorf("unknown key %q", e.Key)
		}
		state := uint32(0)
		if e.Pressed {
			state = 1
		}
		c.write(keyboard, 1, u32Args(code, state)...)
	default:
		return fmt.Errorf("unsupported EIS event %q", e.Kind)
	}
	frame := append(u32Args(serial), u64Args(eisTimestamp())...)
	c.write(device, 3, frame...)
	return nil
}

func (c *eisConn) Close() error {
	c.mu.Lock()
	c.closed = true
	c.mu.Unlock()
	return c.conn.Close()
}

func u32Args(values ...uint32) []byte {
	out := make([]byte, 4*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint32(out[i*4:i*4+4], v)
	}
	return out
}

func u64Args(values ...uint64) []byte {
	out := make([]byte, 8*len(values))
	for i, v := range values {
		binary.LittleEndian.PutUint64(out[i*8:i*8+8], v)
	}
	return out
}

func lengthPrefixed(value string) []byte {
	out := make([]byte, 4+len(value)+1)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(value)))
	copy(out[4:], value)
	for len(out)%4 != 0 {
		out = append(out, 0)
	}
	return out
}

func readLengthString(data []byte) (string, int, error) {
	if len(data) < 4 {
		return "", 0, fmt.Errorf("short EIS string")
	}
	n := int(binary.LittleEndian.Uint32(data[:4]))
	if 4+n > len(data) {
		return "", 0, fmt.Errorf("short EIS string body")
	}
	return string(data[4 : 4+n]), 4 + ((n + 3) / 4 * 4), nil
}

var eisKeyCodes = map[string]uint32{
	"a": 30, "b": 48, "c": 46, "d": 32, "e": 18, "f": 33, "g": 34, "h": 35,
	"i": 23, "j": 36, "k": 37, "l": 38, "m": 50, "n": 49, "o": 24, "p": 25,
	"q": 16, "r": 19, "s": 31, "t": 20, "u": 22, "v": 47, "w": 17, "x": 45, "y": 21, "z": 44,
	"0": 11, "1": 2, "2": 3, "3": 4, "4": 5, "5": 6, "6": 7, "7": 8, "8": 9, "9": 10,
	"space": 57, "enter": 28, "escape": 1, "shift": 42, "ctrl": 29, "alt": 56, "super": 125,
	"left": 105, "up": 103, "right": 106, "down": 108,
}

func eISKeyCode(name string) (uint32, bool) {
	code, ok := eisKeyCodes[name]
	return code, ok
}

func eISKeyName(code uint32) string {
	names := map[uint32]string{
		1: "escape", 28: "enter", 29: "ctrl", 42: "shift", 56: "alt", 57: "space", 125: "super",
		103: "up", 105: "left", 106: "right", 108: "down",
	}
	if name, ok := names[code]; ok {
		return name
	}
	for name, value := range eisKeyCodes {
		if value == code {
			return name
		}
	}
	return fmt.Sprintf("key-%d", code)
}
