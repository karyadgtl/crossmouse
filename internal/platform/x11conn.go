//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type x11Conn struct {
	conn       net.Conn
	root       uint32
	resourceID uint32
	idMask     uint32
	minKeycode uint8
	maxKeycode uint8
	screenW    uint16
	screenH    uint16

	writeMu   sync.Mutex
	seq       atomic.Uint32
	pendingMu sync.Mutex
	pending   map[uint16]chan []byte
	events    chan []byte
	done      chan struct{}
	closed    atomic.Bool
}

func connectX11(display string) (*x11Conn, error) {
	num, host, err := parseDisplay(display)
	if err != nil {
		return nil, err
	}
	var conn net.Conn
	if host == "" || host == "localhost" || host == "unix" {
		conn, err = net.Dial("unix", fmt.Sprintf("/tmp/.X11-unix/X%d", num))
	} else {
		conn, err = net.Dial("tcp", fmt.Sprintf("%s:%d", host, 6000+num))
	}
	if err != nil {
		return nil, fmt.Errorf("connect X11 %s: %w", display, err)
	}
	c := &x11Conn{
		conn:    conn,
		pending: make(map[uint16]chan []byte),
		events:  make(chan []byte, 512),
		done:    make(chan struct{}),
	}
	if err := c.setup(xauthCookie()); err != nil {
		_ = conn.Close()
		return nil, err
	}
	go c.readLoop()
	return c, nil
}

func parseDisplay(display string) (int, string, error) {
	d := strings.TrimSpace(display)
	if d == "" {
		return 0, "", fmt.Errorf("empty DISPLAY")
	}
	host := ""
	if before, after, ok := strings.Cut(d, ":"); ok {
		host = before
		d = after
	}
	if h, rest, ok := strings.Cut(d, "."); ok {
		d = h
		_ = rest
	}
	var num int
	if _, err := fmt.Sscanf(d, "%d", &num); err != nil {
		return 0, "", fmt.Errorf("invalid DISPLAY %q", display)
	}
	return num, host, nil
}

func xauthCookie() []byte {
	path := os.Getenv("XAUTHORITY")
	if path == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil
		}
		path = filepath.Join(home, ".Xauthority")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	for offset := 0; offset+12 <= len(data); {
		family := binary.BigEndian.Uint16(data[offset : offset+2])
		addrLen := int(binary.BigEndian.Uint16(data[offset+2 : offset+4]))
		numLen := int(binary.BigEndian.Uint16(data[offset+4 : offset+6]))
		nameLen := int(binary.BigEndian.Uint16(data[offset+6 : offset+8]))
		dataLen := int(binary.BigEndian.Uint16(data[offset+8 : offset+10]))
		offset += 12
		if offset+addrLen+numLen+nameLen+dataLen > len(data) {
			return nil
		}
		name := string(data[offset+addrLen+numLen : offset+addrLen+numLen+nameLen])
		cookie := data[offset+addrLen+numLen+nameLen : offset+addrLen+numLen+nameLen+dataLen]
		offset += addrLen + numLen + nameLen + dataLen
		if name == "MIT-MAGIC-COOKIE-1" && (family == 256 || family == 0) {
			return cookie
		}
	}
	return nil
}

func (c *x11Conn) setup(cookie []byte) error {
	name := "MIT-MAGIC-COOKIE-1"
	if len(cookie) == 0 {
		name = ""
	}
	req := make([]byte, 12)
	req[0] = 'l'
	binary.LittleEndian.PutUint16(req[2:4], 11)
	binary.LittleEndian.PutUint16(req[4:6], 0)
	binary.LittleEndian.PutUint16(req[6:8], uint16(len(name)))
	binary.LittleEndian.PutUint16(req[8:10], uint16(len(cookie)))
	req = append(req, []byte(name)...)
	req = append(req, cookie...)
	for len(req)%4 != 0 {
		req = append(req, 0)
	}
	if _, err := c.conn.Write(req); err != nil {
		return err
	}
	head := make([]byte, 8)
	if _, err := io.ReadFull(c.conn, head); err != nil {
		return fmt.Errorf("X setup header: %w", err)
	}
	length := binary.LittleEndian.Uint32(head[4:8])
	extra := make([]byte, int(length)*4)
	if _, err := io.ReadFull(c.conn, extra); err != nil {
		return fmt.Errorf("X setup body: %w", err)
	}
	if head[0] == 0 {
		reason := ""
		if len(extra) > 0 {
			n := int(extra[0])
			if 1+n <= len(extra) {
				reason = string(extra[1 : 1+n])
			}
		}
		return fmt.Errorf("X setup rejected: %s", reason)
	}
	if len(extra) < 40 {
		return fmt.Errorf("short X setup reply")
	}
	c.resourceID = binary.LittleEndian.Uint32(extra[8:12])
	c.idMask = binary.LittleEndian.Uint32(extra[12:16])
	vendorLen := int(binary.LittleEndian.Uint16(extra[20:22]))
	numScreens := int(extra[24])
	c.minKeycode = extra[36]
	c.maxKeycode = extra[37]
	p := 32 + ((vendorLen + 3) / 4 * 4)
	p += 8 * int(extra[25])
	if numScreens < 1 || p+24 > len(extra) {
		return fmt.Errorf("X setup has no usable screen")
	}
	c.root = binary.LittleEndian.Uint32(extra[p : p+4])
	c.screenW = binary.LittleEndian.Uint16(extra[p+20 : p+22])
	c.screenH = binary.LittleEndian.Uint16(extra[p+22 : p+24])
	return nil
}

func (c *x11Conn) readLoop() {
	defer close(c.done)
	for {
		head := make([]byte, 32)
		if _, err := io.ReadFull(c.conn, head); err != nil {
			c.fail(err)
			return
		}
		if head[0] == 1 {
			extra := make([]byte, int(binary.LittleEndian.Uint32(head[4:8]))*4)
			if _, err := io.ReadFull(c.conn, extra); err != nil {
				c.fail(err)
				return
			}
			packet := append(head, extra...)
			seq := binary.LittleEndian.Uint16(head[2:4])
			c.pendingMu.Lock()
			ch := c.pending[seq]
			if ch != nil {
				delete(c.pending, seq)
			}
			c.pendingMu.Unlock()
			if ch != nil {
				ch <- packet
				close(ch)
			} else {
				c.pushEvent(packet)
			}
			continue
		}
		if head[0] == 0 && head[1] != 0 {
			seq := binary.LittleEndian.Uint16(head[2:4])
			c.pendingMu.Lock()
			ch := c.pending[seq]
			if ch != nil {
				delete(c.pending, seq)
			}
			c.pendingMu.Unlock()
			if ch != nil {
				ch <- head
				close(ch)
			}
			continue
		}
		c.pushEvent(head)
	}
}

func (c *x11Conn) pushEvent(packet []byte) {
	select {
	case c.events <- packet:
	default:
		select {
		case <-c.events:
		default:
		}
		select {
		case c.events <- packet:
		default:
		}
	}
}

func (c *x11Conn) fail(err error) {
	if !c.closed.CompareAndSwap(false, true) {
		return
	}
	c.pendingMu.Lock()
	for seq, ch := range c.pending {
		delete(c.pending, seq)
		_ = err
		close(ch)
	}
	c.pendingMu.Unlock()
}

func (c *x11Conn) newID() uint32 {
	return c.resourceID | (c.seq.Add(1) & c.idMask)
}

func (c *x11Conn) send(opcode, field byte, body []byte) uint16 {
	length := uint16((len(body) + 3) / 4)
	req := make([]byte, 4)
	req[0] = opcode
	req[1] = field
	binary.LittleEndian.PutUint16(req[2:4], length)
	req = append(req, body...)
	for len(req)%4 != 0 {
		req = append(req, 0)
	}
	c.writeMu.Lock()
	seq := uint16(c.seq.Add(1))
	binary.LittleEndian.PutUint16(req[2:4], seq)
	_, _ = c.conn.Write(req)
	c.writeMu.Unlock()
	return seq
}

func (c *x11Conn) call(ctx context.Context, opcode, field byte, body []byte) ([]byte, error) {
	ch := make(chan []byte, 1)
	c.pendingMu.Lock()
	seq := uint16(c.seq.Add(1))
	c.pending[seq] = ch
	c.pendingMu.Unlock()

	length := uint16((len(body) + 3) / 4)
	req := make([]byte, 4)
	req[0] = opcode
	req[1] = field
	binary.LittleEndian.PutUint16(req[2:4], length)
	req = append(req, body...)
	for len(req)%4 != 0 {
		req = append(req, 0)
	}
	c.writeMu.Lock()
	binary.LittleEndian.PutUint16(req[2:4], seq)
	_, err := c.conn.Write(req)
	c.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case packet, ok := <-ch:
		if !ok || len(packet) < 8 || packet[0] != 1 {
			return nil, fmt.Errorf("X request %d failed", opcode)
		}
		return packet, nil
	}
}

func (c *x11Conn) queryExtension(name string) (uint8, uint8, error) {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint16(body[0:2], uint16(len(name)))
	body = append(body, []byte(name)...)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, 98, 0, body)
	if err != nil {
		return 0, 0, err
	}
	if len(reply) < 12 || reply[8] == 0 {
		return 0, 0, fmt.Errorf("X extension %s is unavailable", name)
	}
	return reply[8], reply[9], nil
}

func (c *x11Conn) internAtom(name string) (uint32, error) {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint16(body[0:2], uint16(len(name)))
	body = append(body, []byte(name)...)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, 16, 0, body)
	if err != nil {
		return 0, err
	}
	if len(reply) < 12 {
		return 0, fmt.Errorf("short InternAtom reply")
	}
	return binary.LittleEndian.Uint32(reply[8:12]), nil
}

func (c *x11Conn) queryPointer() (float64, float64, uint16, error) {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint32(body, c.root)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, 23, 0, body)
	if err != nil {
		return 0, 0, 0, err
	}
	if len(reply) < 26 {
		return 0, 0, 0, fmt.Errorf("short QueryPointer reply")
	}
	x := int16(binary.LittleEndian.Uint16(reply[16:18]))
	y := int16(binary.LittleEndian.Uint16(reply[18:20]))
	mask := binary.LittleEndian.Uint16(reply[24:26])
	return float64(x), float64(y), mask, nil
}

func (c *x11Conn) fakeMotion(x, y int) error {
	op, _, err := c.queryExtension("XTEST")
	if err != nil {
		return err
	}
	body := make([]byte, 10)
	none := int16(-1)
	binary.LittleEndian.PutUint16(body[0:2], uint16(none))
	binary.LittleEndian.PutUint16(body[2:4], uint16(int16(x)))
	binary.LittleEndian.PutUint16(body[4:6], uint16(int16(y)))
	binary.LittleEndian.PutUint32(body[6:10], 0)
	c.send(op, 2, body)
	return nil
}

func (c *x11Conn) fakeButton(button uint8, pressed bool) error {
	op, _, err := c.queryExtension("XTEST")
	if err != nil {
		return err
	}
	body := make([]byte, 8)
	body[0] = button
	if pressed {
		body[1] = 1
	}
	binary.LittleEndian.PutUint32(body[4:8], 0)
	c.send(op, 3, body)
	return nil
}

func (c *x11Conn) fakeKey(keycode uint8, pressed bool) error {
	op, _, err := c.queryExtension("XTEST")
	if err != nil {
		return err
	}
	body := make([]byte, 8)
	body[0] = keycode
	if pressed {
		body[1] = 1
	}
	binary.LittleEndian.PutUint32(body[4:8], 0)
	c.send(op, 4, body)
	return nil
}

func (c *x11Conn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		return c.conn.Close()
	}
	return nil
}
