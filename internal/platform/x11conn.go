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

	writeMu     sync.Mutex
	seq         atomic.Uint32
	resourceSeq atomic.Uint32
	pendingMu   sync.Mutex
	pending     map[uint16]chan []byte
	events      chan []byte
	done        chan struct{}
	closed      atomic.Bool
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
	length := binary.LittleEndian.Uint16(head[6:8])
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
	c.resourceID = binary.LittleEndian.Uint32(extra[4:8])
	c.idMask = binary.LittleEndian.Uint32(extra[8:12])
	vendorLen := int(binary.LittleEndian.Uint16(extra[16:18]))
	numScreens := int(extra[20])
	numFormats := int(extra[21])
	c.minKeycode = extra[26]
	c.maxKeycode = extra[27]
	p := 32 + ((vendorLen + 3) / 4 * 4)
	p += 8 * numFormats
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
	return c.resourceID | (c.resourceSeq.Add(1) & c.idMask)
}

func (c *x11Conn) send(opcode, field byte, body []byte) uint16 {
	length := uint16(1 + (len(body)+3)/4)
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
	_, _ = c.conn.Write(req)
	c.writeMu.Unlock()
	return seq
}

func (c *x11Conn) sendChecked(opcode, field byte, body []byte) error {
	ch := make(chan []byte, 1)
	c.pendingMu.Lock()
	seq := uint16(c.seq.Add(1))
	c.pending[seq] = ch
	c.pendingMu.Unlock()

	length := uint16(1 + (len(body)+3)/4)
	req := make([]byte, 4)
	req[0] = opcode
	req[1] = field
	binary.LittleEndian.PutUint16(req[2:4], length)
	req = append(req, body...)
	for len(req)%4 != 0 {
		req = append(req, 0)
	}
	c.writeMu.Lock()
	_, err := c.conn.Write(req)
	c.writeMu.Unlock()
	if err != nil {
		c.pendingMu.Lock()
		delete(c.pending, seq)
		c.pendingMu.Unlock()
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if _, err := c.call(ctx, 43, 0, nil); err != nil {
		select {
		case packet := <-ch:
			return fmt.Errorf("X request %d failed: error code %d (barrier: %v)", opcode, packet[1], err)
		default:
			return err
		}
	}
	select {
	case packet := <-ch:
		if len(packet) > 1 && packet[0] == 0 {
			return fmt.Errorf("X request %d failed: error code %d", opcode, packet[1])
		}
	default:
	}
	return nil
}

func (c *x11Conn) call(ctx context.Context, opcode, field byte, body []byte) ([]byte, error) {
	ch := make(chan []byte, 1)
	c.pendingMu.Lock()
	seq := uint16(c.seq.Add(1))
	c.pending[seq] = ch
	c.pendingMu.Unlock()

	length := uint16(1 + (len(body)+3)/4)
	req := make([]byte, 4)
	req[0] = opcode
	req[1] = field
	binary.LittleEndian.PutUint16(req[2:4], length)
	req = append(req, body...)
	for len(req)%4 != 0 {
		req = append(req, 0)
	}
	c.writeMu.Lock()
	_, err := c.conn.Write(req)
	c.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case packet, ok := <-ch:
		if !ok || len(packet) < 8 {
			return nil, fmt.Errorf("X request %d failed: no reply", opcode)
		}
		if packet[0] != 1 {
			return nil, fmt.Errorf("X request %d failed: error code %d", opcode, packet[1])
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
	return reply[9], reply[10], nil
}

func (c *x11Conn) recordQueryVersion(ctx context.Context, op uint8) error {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint16(body[0:2], 1)
	binary.LittleEndian.PutUint16(body[2:4], 13)
	reply, err := c.call(ctx, op, 0, body)
	if err != nil {
		return err
	}
	if len(reply) < 12 {
		return fmt.Errorf("short RecordQueryVersion reply")
	}
	return nil
}

func (c *x11Conn) createInputWindow() (uint32, error) {
	id := c.newID()
	body := make([]byte, 28)
	binary.LittleEndian.PutUint32(body[0:4], id)
	binary.LittleEndian.PutUint32(body[4:8], c.root)
	binary.LittleEndian.PutUint16(body[12:14], 1)
	binary.LittleEndian.PutUint16(body[14:16], 1)
	binary.LittleEndian.PutUint16(body[18:20], 2)
	if err := c.sendChecked(1, 0, body); err != nil {
		return 0, err
	}
	mask := make([]byte, 12)
	binary.LittleEndian.PutUint32(mask[0:4], id)
	binary.LittleEndian.PutUint32(mask[4:8], 1<<11)
	binary.LittleEndian.PutUint32(mask[8:12], 1<<16|1<<19)
	if err := c.sendChecked(2, 0, mask); err != nil {
		return 0, err
	}
	return id, nil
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
	reply, err := c.call(ctx, 38, 0, body)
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
	body := make([]byte, 32)
	body[0] = 6
	binary.LittleEndian.PutUint16(body[20:22], uint16(int16(x)))
	binary.LittleEndian.PutUint16(body[22:24], uint16(int16(y)))
	return c.sendChecked(op, 2, body)
}

func (c *x11Conn) fakeButton(button uint8, pressed bool) error {
	op, _, err := c.queryExtension("XTEST")
	if err != nil {
		return err
	}
	body := make([]byte, 32)
	if pressed {
		body[0] = 4
	} else {
		body[0] = 5
	}
	body[1] = button
	return c.sendChecked(op, 2, body)
}

func (c *x11Conn) fakeKey(keycode uint8, pressed bool) error {
	op, _, err := c.queryExtension("XTEST")
	if err != nil {
		return err
	}
	body := make([]byte, 32)
	if pressed {
		body[0] = 2
	} else {
		body[0] = 3
	}
	body[1] = keycode
	return c.sendChecked(op, 2, body)
}

func (c *x11Conn) grabPointer() error {
	body := make([]byte, 20)
	binary.LittleEndian.PutUint32(body[0:4], c.root)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, 26, 0, body)
	if err != nil {
		return err
	}
	if len(reply) > 1 && reply[1] != 0 {
		return fmt.Errorf("grab pointer status %d", reply[1])
	}
	return nil
}

func (c *x11Conn) ungrabPointer() error {
	return c.sendChecked(27, 0, make([]byte, 4))
}

func (c *x11Conn) grabKeyboard() error {
	body := make([]byte, 12)
	binary.LittleEndian.PutUint32(body[0:4], c.root)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, 31, 0, body)
	if err != nil {
		return err
	}
	if len(reply) > 1 && reply[1] != 0 {
		return fmt.Errorf("grab keyboard status %d", reply[1])
	}
	return nil
}

func (c *x11Conn) ungrabKeyboard() error {
	return c.sendChecked(32, 0, make([]byte, 4))
}

func (c *x11Conn) xfixesCursor() (byte, bool, error) {
	op, _, err := c.queryExtension("XFixes")
	if err != nil || op == 0 {
		return 0, false, err
	}
	body := make([]byte, 4)
	binary.LittleEndian.PutUint16(body[0:2], 4)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := c.call(ctx, op, 0, body)
	if err != nil {
		return op, false, err
	}
	if len(reply) < 12 {
		return op, false, fmt.Errorf("short XFixes QueryVersion reply")
	}
	return op, binary.LittleEndian.Uint32(reply[8:12]) >= 4, nil
}

func (c *x11Conn) hideCursor(op byte) error {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint32(body, c.root)
	return c.sendChecked(op, 29, body)
}

func (c *x11Conn) showCursor(op byte) error {
	body := make([]byte, 4)
	binary.LittleEndian.PutUint32(body, c.root)
	return c.sendChecked(op, 30, body)
}

func (c *x11Conn) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		return c.conn.Close()
	}
	return nil
}
