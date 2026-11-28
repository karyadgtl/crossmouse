//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"sync"
	"time"
)

type x11Clipboard struct {
	conn       *x11Conn
	window     uint32
	clipboard  uint32
	utf8       uint32
	stringAtom uint32
	targets    uint32
	mu         sync.Mutex
	text       string
	pending    chan string
	closed     sync.Once
}

func newX11Clipboard(display string) (*x11Clipboard, error) {
	conn, err := connectX11(display)
	if err != nil {
		return nil, err
	}
	clipboard, err := conn.internAtom("CLIPBOARD")
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	utf8, err := conn.internAtom("UTF8_STRING")
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	stringAtom, err := conn.internAtom("STRING")
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	targets, err := conn.internAtom("TARGETS")
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	window, err := conn.createInputWindow()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	c := &x11Clipboard{conn: conn, window: window, clipboard: clipboard, utf8: utf8, stringAtom: stringAtom, targets: targets}
	go c.eventLoop()
	return c, nil
}

func (c *x11Clipboard) eventLoop() {
	for {
		select {
		case <-c.conn.done:
			return
		case event := <-c.conn.events:
			if len(event) < 32 {
				continue
			}
			switch event[0] {
			case 31, 159:
				c.handleSelectionNotify(event)
			case 30:
				c.handleSelectionRequest(event)
			}
		}
	}
}

func (c *x11Clipboard) handleSelectionNotify(event []byte) {
	property := binary.LittleEndian.Uint32(event[20:24])
	c.mu.Lock()
	pending := c.pending
	c.pending = nil
	c.mu.Unlock()
	if pending == nil {
		return
	}
	if property == 0 {
		pending <- ""
		return
	}
	text, err := c.getProperty(property, c.utf8)
	if err != nil {
		pending <- ""
		return
	}
	pending <- text
}

func (c *x11Clipboard) handleSelectionRequest(event []byte) {
	requestor := binary.LittleEndian.Uint32(event[12:16])
	selection := binary.LittleEndian.Uint32(event[16:20])
	target := binary.LittleEndian.Uint32(event[20:24])
	property := binary.LittleEndian.Uint32(event[24:28])
	if selection != c.clipboard || property == 0 {
		return
	}
	c.mu.Lock()
	text := c.text
	c.mu.Unlock()
	if target == c.targets {
		return
	}
	if target != c.utf8 && target != c.stringAtom {
		property = 0
	} else {
		c.changeProperty(requestor, property, target, []byte(text))
	}
	c.sendSelectionNotify(requestor, selection, target, property, binary.LittleEndian.Uint32(event[4:8]))
}

func (c *x11Clipboard) Read() (string, error) {
	pending := make(chan string, 1)
	c.mu.Lock()
	c.pending = pending
	c.mu.Unlock()
	body := make([]byte, 20)
	binary.LittleEndian.PutUint32(body[0:4], c.window)
	binary.LittleEndian.PutUint32(body[4:8], c.clipboard)
	binary.LittleEndian.PutUint32(body[8:12], c.utf8)
	binary.LittleEndian.PutUint32(body[12:16], c.clipboard)
	if err := c.conn.sendChecked(24, 0, body); err != nil {
		return "", err
	}
	select {
	case text := <-pending:
		return text, nil
	case <-time.After(2 * time.Second):
		c.mu.Lock()
		if c.pending == pending {
			c.pending = nil
		}
		c.mu.Unlock()
		return "", fmt.Errorf("clipboard selection timed out")
	}
}

func (c *x11Clipboard) Write(text string) error {
	c.mu.Lock()
	c.text = text
	c.mu.Unlock()
	body := make([]byte, 12)
	binary.LittleEndian.PutUint32(body[0:4], c.window)
	binary.LittleEndian.PutUint32(body[4:8], c.clipboard)
	return c.conn.sendChecked(22, 0, body)
}

func (c *x11Clipboard) getProperty(property, target uint32) (string, error) {
	body := make([]byte, 20)
	binary.LittleEndian.PutUint32(body[0:4], c.window)
	binary.LittleEndian.PutUint32(body[4:8], property)
	binary.LittleEndian.PutUint32(body[8:12], target)
	binary.LittleEndian.PutUint32(body[12:16], 0)
	binary.LittleEndian.PutUint32(body[16:20], 0x1fffffff)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	reply, err := c.conn.call(ctx, 20, 0, body)
	if err != nil {
		return "", err
	}
	if len(reply) < 32 {
		return "", fmt.Errorf("short GetProperty reply")
	}
	format := reply[1]
	length := int(binary.LittleEndian.Uint32(reply[16:20]))
	if format != 8 || length < 0 || 32+length > len(reply) {
		return "", nil
	}
	return string(reply[32 : 32+length]), nil
}

func (c *x11Clipboard) changeProperty(window, property, target uint32, data []byte) {
	body := make([]byte, 20)
	binary.LittleEndian.PutUint32(body[0:4], window)
	binary.LittleEndian.PutUint32(body[4:8], property)
	binary.LittleEndian.PutUint32(body[8:12], target)
	body[12] = 8
	binary.LittleEndian.PutUint32(body[16:20], uint32(len(data)))
	body = append(body, data...)
	_ = c.conn.sendChecked(18, 0, body)
}

func (c *x11Clipboard) sendSelectionNotify(requestor, selection, target, property, timestamp uint32) {
	event := make([]byte, 32)
	event[0] = 31
	binary.LittleEndian.PutUint32(event[4:8], timestamp)
	binary.LittleEndian.PutUint32(event[8:12], requestor)
	binary.LittleEndian.PutUint32(event[12:16], selection)
	binary.LittleEndian.PutUint32(event[16:20], target)
	binary.LittleEndian.PutUint32(event[20:24], property)
	body := make([]byte, 8)
	binary.LittleEndian.PutUint32(body[0:4], requestor)
	binary.LittleEndian.PutUint32(body[4:8], 0)
	body = append(body, event...)
	_ = c.conn.sendChecked(25, 0, body)
}

func (c *x11Clipboard) Close() error {
	var err error
	c.closed.Do(func() { err = c.conn.Close() })
	return err
}
