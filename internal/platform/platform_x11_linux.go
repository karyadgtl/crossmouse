//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

type x11Platform struct {
	display       string
	conn          *x11Conn
	clip          *x11Clipboard
	keys          map[uint8]string
	mu            sync.Mutex
	captureCancel context.CancelFunc
	close         sync.Once
}

func newX11Platform() (Platform, error) {
	display := strings.TrimSpace(os.Getenv("DISPLAY"))
	if display == "" {
		return nil, &UnsupportedCompositorError{Detail: "DISPLAY is not set; X11 backend unavailable"}
	}
	conn, err := connectX11(display)
	if err != nil {
		return nil, err
	}
	clip, err := newX11Clipboard(display)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	p := &x11Platform{display: display, conn: conn, clip: clip, keys: map[uint8]string{}}
	p.loadKeymap()
	return NewFiltered(p), nil
}

func (p *x11Platform) Name() string { return "x11" }

func (p *x11Platform) ScreenLayout() (topology.Layout, error) {
	layout := topology.Layout{Version: 1}
	monitors, err := p.randrMonitors()
	if err == nil && len(monitors) > 0 {
		layout.Monitors = monitors
	} else {
		layout.Monitors = []topology.Monitor{{
			ID: "x11-screen", X: 0, Y: 0,
			Width: int(p.conn.screenW), Height: int(p.conn.screenH), Scale: 1,
		}}
	}
	return layout, nil
}

func (p *x11Platform) randrMonitors() ([]topology.Monitor, error) {
	op, _, err := p.conn.queryExtension("RANDR")
	if err != nil {
		return nil, err
	}
	body := make([]byte, 12)
	binary.LittleEndian.PutUint32(body[0:4], p.conn.root)
	body[4] = 1
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := p.conn.call(ctx, op, 42, body)
	if err != nil {
		return nil, err
	}
	if len(reply) < 32 {
		return nil, fmt.Errorf("short RandR GetMonitors reply")
	}
	n := int(binary.LittleEndian.Uint32(reply[12:16]))
	data := reply[32:]
	monitors := make([]topology.Monitor, 0, n)
	for i := 0; i < n; i++ {
		off := i * 24
		if off+24 > len(data) {
			break
		}
		x := int(int16(binary.LittleEndian.Uint16(data[off+8 : off+10])))
		y := int(int16(binary.LittleEndian.Uint16(data[off+10 : off+12])))
		w := int(binary.LittleEndian.Uint16(data[off+12 : off+14]))
		h := int(binary.LittleEndian.Uint16(data[off+14 : off+16]))
		mmW := int(binary.LittleEndian.Uint32(data[off+16 : off+20]))
		scale := 1.0
		if mmW > 0 && w > 0 {
			scale = float64(w) / (float64(mmW) / 25.4)
			scale = float64(int(scale*100+0.5)) / 100
		}
		name := fmt.Sprintf("x11-%d-%d-%dx%d", x, y, w, h)
		monitors = append(monitors, topology.Monitor{ID: name, X: x, Y: y, Width: w, Height: h, Scale: scale, Rotation: 0})
	}
	sort.Slice(monitors, func(i, j int) bool {
		if monitors[i].Y != monitors[j].Y {
			return monitors[i].Y < monitors[j].Y
		}
		return monitors[i].X < monitors[j].X
	})
	return monitors, nil
}

func (p *x11Platform) CursorPosition() (topology.Point, error) {
	x, y, _, err := p.conn.queryPointer()
	return topology.Point{X: x, Y: y}, err
}

func (p *x11Platform) SetCursor(point topology.Point) error {
	return p.conn.fakeMotion(int(point.X), int(point.Y))
}

func (p *x11Platform) Inject(e event.InputEvent) error {
	switch e.Kind {
	case event.MoveAbsolute:
		return p.conn.fakeMotion(int(e.X), int(e.Y))
	case event.MoveRelative:
		x, y, _, err := p.conn.queryPointer()
		if err != nil {
			return err
		}
		return p.conn.fakeMotion(int(x+e.DX), int(y+e.DY))
	case event.Button:
		button := map[string]uint8{"left": 1, "middle": 2, "right": 3, "up": 4, "down": 5}[e.Button]
		if button == 0 {
			return fmt.Errorf("unknown button %q", e.Button)
		}
		return p.conn.fakeButton(button, e.Pressed)
	case event.Key:
		keycode, ok := p.keycode(e.Key)
		if !ok {
			return fmt.Errorf("unknown key %q", e.Key)
		}
		return p.conn.fakeKey(keycode, e.Pressed)
	case event.Scroll:
		button := uint8(4)
		if e.DY < 0 || e.DX < 0 {
			button = 5
		}
		_ = p.conn.fakeButton(button, true)
		return p.conn.fakeButton(button, false)
	default:
		return fmt.Errorf("unsupported input kind %q", e.Kind)
	}
}

func (p *x11Platform) ReleaseAllKeys() error {
	for _, code := range p.keycodes() {
		_ = p.conn.fakeKey(code, false)
	}
	return nil
}

func (p *x11Platform) Grab() error   { return nil }
func (p *x11Platform) Ungrab() error { return nil }

func (p *x11Platform) Clipboard() Clipboard { return p.clip }

func (p *x11Platform) StartCapture(ctx context.Context, out chan<- event.InputEvent) error {
	captureCtx, cancel := context.WithCancel(ctx)
	p.mu.Lock()
	p.captureCancel = cancel
	p.mu.Unlock()

	op, _, err := p.conn.queryExtension("RECORD")
	if err != nil {
		fmt.Fprintln(os.Stderr, "crossmouse: X11 RECORD is unavailable; falling back to pointer polling (keys and buttons are not captured)")
		go p.pollPointer(captureCtx, out)
		return nil
	}
	if err := p.conn.recordQueryVersion(captureCtx, op); err != nil {
		cancel()
		return fmt.Errorf("query RECORD version: %w", err)
	}
	dataConn, err := connectX11(p.display)
	if err != nil {
		cancel()
		return fmt.Errorf("open X11 record data connection: %w", err)
	}
	contextID := p.conn.newID()
	rangeBytes := make([]byte, 24)
	rangeBytes[18] = 2
	rangeBytes[19] = 6
	body := make([]byte, 16)
	binary.LittleEndian.PutUint32(body[0:4], contextID)
	binary.LittleEndian.PutUint32(body[8:12], 1)
	binary.LittleEndian.PutUint32(body[12:16], 1)
	body = append(body, 3, 0, 0, 0)
	body = append(body, rangeBytes...)
	if err := p.conn.sendChecked(op, 1, body); err != nil {
		_ = dataConn.Close()
		cancel()
		return fmt.Errorf("create RECORD context: %w", err)
	}

	enable := make([]byte, 4)
	binary.LittleEndian.PutUint32(enable, contextID)
	dataConn.send(op, 5, enable)
	select {
	case packet := <-dataConn.events:
		if len(packet) < 32 || packet[0] != 1 || packet[1] != 4 {
			_ = dataConn.Close()
			cancel()
			return fmt.Errorf("enable RECORD context: unexpected reply %v", packet)
		}
	case <-time.After(3 * time.Second):
		_ = dataConn.Close()
		cancel()
		return fmt.Errorf("enable RECORD context: timed out waiting for StartOfData")
	}
	go p.recordLoop(captureCtx, dataConn, out)
	go func() {
		<-captureCtx.Done()
		_ = p.conn.sendChecked(op, 6, enable)
		_ = p.conn.sendChecked(op, 7, enable)
		_ = dataConn.Close()
	}()
	return nil
}

func (p *x11Platform) StopCapture() error {
	p.mu.Lock()
	cancel := p.captureCancel
	p.captureCancel = nil
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	return nil
}

func (p *x11Platform) recordLoop(ctx context.Context, dataConn *x11Conn, out chan<- event.InputEvent) {
	for {
		select {
		case <-ctx.Done():
			return
		case packet := <-dataConn.events:
			if len(packet) < 32 || packet[0] != 1 {
				continue
			}
			if packet[1] == 5 {
				return
			}
			if packet[1] != 0 || len(packet) <= 32 {
				continue
			}
			length := int(binary.LittleEndian.Uint32(packet[4:8])) * 4
			payload := packet[32:]
			if length >= 0 && length < len(payload) {
				payload = payload[:length]
			}
			for i := 0; i+32 <= len(payload); i += 32 {
				e, ok := parseX11InputEvent(payload[i:i+32], p.keys, p.keycodes())
				if !ok {
					continue
				}
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (p *x11Platform) pollPointer(ctx context.Context, out chan<- event.InputEvent) {
	ticker := time.NewTicker(16 * time.Millisecond)
	defer ticker.Stop()
	var last topology.Point
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			point, err := p.CursorPosition()
			if err != nil || point == last {
				continue
			}
			last = point
			select {
			case out <- event.InputEvent{Kind: event.MoveAbsolute, X: point.X, Y: point.Y, Timestamp: time.Now().UnixMilli()}:
			case <-ctx.Done():
				return
			}
		}
	}
}

func parseX11InputEvent(data []byte, keys map[uint8]string, allCodes []uint8) (event.InputEvent, bool) {
	detail := data[1]
	rootX := int16(binary.LittleEndian.Uint16(data[20:22]))
	rootY := int16(binary.LittleEndian.Uint16(data[22:24]))
	pressed := data[0] == 2 || data[0] == 4
	switch data[0] {
	case 2, 3:
		name := keys[detail]
		if name == "" {
			name = fmt.Sprintf("key-%d", detail)
		}
		return event.InputEvent{Kind: event.Key, Key: name, Pressed: pressed, Timestamp: time.Now().UnixMilli()}, true
	case 4, 5:
		button := "unknown"
		switch detail {
		case 1:
			button = "left"
		case 2:
			button = "middle"
		case 3:
			button = "right"
		}
		return event.InputEvent{Kind: event.Button, Button: button, Pressed: pressed, X: float64(rootX), Y: float64(rootY), Timestamp: time.Now().UnixMilli()}, true
	case 6:
		return event.InputEvent{Kind: event.MoveAbsolute, X: float64(rootX), Y: float64(rootY), Timestamp: time.Now().UnixMilli()}, true
	default:
		_ = allCodes
		return event.InputEvent{}, false
	}
}

func (p *x11Platform) loadKeymap() {
	count := int(p.conn.maxKeycode) - int(p.conn.minKeycode) + 1
	if count <= 0 {
		return
	}
	body := []byte{p.conn.minKeycode, uint8(count), 0, 0}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	reply, err := p.conn.call(ctx, 101, 0, body)
	if err != nil || len(reply) < 32 {
		return
	}
	perKey := int(reply[8])
	if perKey <= 0 {
		return
	}
	data := reply[32:]
	for i := 0; i < count && (i+1)*perKey*4 <= len(data); i++ {
		sym := binary.LittleEndian.Uint32(data[i*perKey*4 : i*perKey*4+4])
		p.keys[uint8(int(p.conn.minKeycode)+i)] = keyName(sym)
	}
}

func (p *x11Platform) keycodes() []uint8 {
	codes := make([]uint8, 0, len(p.keys))
	for code := range p.keys {
		codes = append(codes, code)
	}
	return codes
}

func (p *x11Platform) keycode(name string) (uint8, bool) {
	for code, key := range p.keys {
		if key == name {
			return code, true
		}
	}
	return 0, false
}

func keyName(sym uint32) string {
	switch {
	case sym >= 'a' && sym <= 'z', sym >= 'A' && sym <= 'Z', sym >= '0' && sym <= '9':
		return strings.ToLower(string(rune(sym)))
	case sym == 0x20:
		return "space"
	case sym == 0xff0d:
		return "enter"
	case sym == 0xff1b:
		return "escape"
	case sym == 0xffe1 || sym == 0xffe2:
		return "shift"
	case sym == 0xffe3 || sym == 0xffe4:
		return "ctrl"
	case sym == 0xffe9 || sym == 0xffea:
		return "alt"
	case sym == 0xffeb || sym == 0xffec:
		return "super"
	case sym >= 0xff51 && sym <= 0xff54:
		return map[uint32]string{0xff51: "left", 0xff52: "up", 0xff53: "right", 0xff54: "down"}[sym]
	default:
		return fmt.Sprintf("key-%x", sym)
	}
}

func (p *x11Platform) Close() error {
	var err error
	p.close.Do(func() {
		if p.clip != nil {
			_ = p.clip.Close()
		}
		if p.conn != nil {
			err = p.conn.Close()
		}
	})
	return err
}
