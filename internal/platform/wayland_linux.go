//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

const (
	portalDestination = "org.freedesktop.portal.Desktop"
	portalPath        = "/org/freedesktop/portal/desktop"
	requestInterface  = "org.freedesktop.portal.Request"
	clipboardMIME     = "text/plain;charset=utf-8"
)

type waylandPlatform struct {
	dbus          *dbusConn
	inputSession  string
	remoteSession string
	zoneSet       uint32
	zones         []topology.Monitor
	sender        *eisConn
	receiver      *eisConn
	clip          *portalClipboard
	mu            sync.Mutex
	cursor        topology.Point
	active        bool
	running       bool
	out           chan<- event.InputEvent
	held          map[string]bool
	closeOnce     sync.Once
}

func newWaylandPlatform() (Platform, error) {
	conn, err := newDBusConnection()
	if err != nil {
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: err.Error()}
	}
	cleanup := func() {
		_ = conn.Close()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if _, err := conn.Call(ctx, "org.freedesktop.DBus", "/org/freedesktop/dbus", "org.freedesktop.DBus", "Hello", "", nil, nil); err != nil {
		cleanup()
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: "D-Bus Hello failed: " + err.Error()}
	}
	icVersion := portalVersion(ctx, conn, "org.freedesktop.portal.InputCapture")
	if icVersion < 1 {
		cleanup()
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: "InputCapture portal is unavailable"}
	}
	p := &waylandPlatform{dbus: conn, held: make(map[string]bool)}
	if err := p.setupInputCapture(ctx, icVersion); err != nil {
		cleanup()
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: err.Error()}
	}
	if err := p.setupRemoteDesktop(ctx); err != nil {
		cleanup()
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: err.Error()}
	}
	if len(p.zones) == 0 {
		cleanup()
		return nil, &UnsupportedCompositorError{Compositor: "wayland", Detail: "InputCapture portal returned no zones"}
	}
	p.cursor = topology.Point{X: float64(p.zones[0].X + p.zones[0].VisibleWidth()/2), Y: float64(p.zones[0].Y + p.zones[0].VisibleHeight()/2)}
	return NewFiltered(p), nil
}

func portalVersion(ctx context.Context, conn *dbusConn, iface string) uint32 {
	body := append(marshalDBusString(iface), marshalDBusString("version")...)
	reply, err := conn.Call(ctx, portalDestination, portalPath, "org.freedesktop.DBus.Properties", "Get", "ss", body, nil)
	if err != nil {
		return 0
	}
	value, _, err := decodeDBusValue(reply.Body, 0, "v")
	if err != nil {
		return 0
	}
	version, _ := value.(uint32)
	return version
}

func (p *waylandPlatform) setupInputCapture(ctx context.Context, version uint32) error {
	const iface = "org.freedesktop.portal.InputCapture"
	var results map[string]any
	if version >= 2 {
		reply, err := p.dbus.Call(ctx, portalDestination, portalPath, iface, "CreateSession2", "a{sv}", dbusEmptyDict(), nil)
		if err != nil {
			return fmt.Errorf("create input capture session: %w", err)
		}
		value, _, err := decodeDBusValue(reply.Body, 0, "a{sv}")
		if err != nil {
			return err
		}
		results = value.(map[string]any)
	} else {
		options := marshalDBusDict([]dbusEntry{{Key: "capabilities", Sig: "u", Value: marshalDBusUint32(3)}})
		body := append(marshalDBusString(""), options...)
		response, err := p.request(ctx, iface, "CreateSession", "sa{sv}", body)
		if err != nil {
			return err
		}
		results = response.results
	}
	session, _ := results["session_handle"].(string)
	if session == "" {
		return fmt.Errorf("input capture session handle is missing")
	}
	p.inputSession = session

	if version >= 2 {
		_ = p.clipboardRequest(ctx, session)
		options := marshalDBusDict([]dbusEntry{
			{Key: "capabilities", Sig: "u", Value: marshalDBusUint32(3)},
			{Key: "persist_mode", Sig: "u", Value: marshalDBusUint32(1)},
		})
		body := append(append(marshalDBusString(session), marshalDBusString("")...), options...)
		response, err := p.request(ctx, iface, "Start", "osa{sv}", body)
		if err != nil {
			return err
		}
		p.clip = &portalClipboard{platform: p, session: session, enabled: response.results["clipboard_enabled"] == true}
		go p.watchClipboardTransfers(ctx, session)
	} else {
		p.clip = &portalClipboard{platform: p, session: session}
	}

	zones, zoneSet, err := p.getZones(ctx, session)
	if err != nil {
		return err
	}
	p.zones = zones
	p.zoneSet = zoneSet
	if err := p.setBarriers(ctx, session, zoneSet, zones); err != nil {
		return err
	}
	receiver, err := p.connectEIS(ctx, iface, session, false)
	if err != nil {
		return err
	}
	p.receiver = receiver
	if version >= 2 {
		body := append(marshalDBusString(session), dbusEmptyDict()...)
		if _, err := p.dbus.Call(ctx, portalDestination, portalPath, iface, "Enable", "oa{sv}", body, nil); err != nil {
			return fmt.Errorf("enable input capture: %w", err)
		}
	}
	go p.watchActivation(ctx, session)
	return nil
}

func (p *waylandPlatform) setupRemoteDesktop(ctx context.Context) error {
	const iface = "org.freedesktop.portal.RemoteDesktop"
	response, err := p.request(ctx, iface, "CreateSession", "a{sv}", dbusEmptyDict())
	if err != nil {
		return err
	}
	session, _ := response.results["session_handle"].(string)
	if session == "" {
		return fmt.Errorf("remote desktop session handle is missing")
	}
	p.remoteSession = session
	body := append(marshalDBusString(session), marshalDBusUint32(3)...)
	if _, err := p.dbus.Call(ctx, portalDestination, portalPath, iface, "SelectDevices", "ou", body, nil); err != nil {
		return fmt.Errorf("select remote desktop devices: %w", err)
	}
	startBody := append(append(marshalDBusString(session), marshalDBusString("")...), dbusEmptyDict()...)
	if _, err := p.request(ctx, iface, "Start", "osa{sv}", startBody); err != nil {
		return err
	}
	sender, err := p.connectEIS(ctx, iface, session, true)
	if err != nil {
		return err
	}
	p.sender = sender
	return nil
}

type portalResponse struct {
	code    uint32
	results map[string]any
}

func (p *waylandPlatform) request(ctx context.Context, iface, member, signature string, body []byte) (portalResponse, error) {
	reply, err := p.dbus.Call(ctx, portalDestination, portalPath, iface, member, signature, body, nil)
	if err != nil {
		return portalResponse{}, err
	}
	handle, _, err := decodeDBusValue(reply.Body, 0, "o")
	if err != nil {
		return portalResponse{}, err
	}
	return p.waitResponse(ctx, handle.(string))
}

func (p *waylandPlatform) waitResponse(ctx context.Context, handle string) (portalResponse, error) {
	msg, err := p.dbus.WaitSignal(ctx, requestInterface, "Response", handle)
	if err != nil {
		return portalResponse{}, err
	}
	if len(msg.Body) < 4 {
		return portalResponse{}, fmt.Errorf("short portal response")
	}
	code := binary.LittleEndian.Uint32(msg.Body[:4])
	results, _, err := decodeDBusValue(msg.Body[4:], 0, "a{sv}")
	if err != nil {
		return portalResponse{}, err
	}
	if code != 0 {
		return portalResponse{code: code}, fmt.Errorf("portal %s failed with response %d", handle, code)
	}
	return portalResponse{code: code, results: results.(map[string]any)}, nil
}

func (p *waylandPlatform) connectEIS(ctx context.Context, iface, session string, sender bool) (*eisConn, error) {
	body := append(marshalDBusString(session), dbusEmptyDict()...)
	reply, err := p.dbus.Call(ctx, portalDestination, portalPath, iface, "ConnectToEIS", "oa{sv}", body, nil)
	if err != nil {
		return nil, fmt.Errorf("connect to EIS: %w", err)
	}
	index, _, err := decodeDBusValue(reply.Body, 0, "u")
	if err != nil {
		return nil, err
	}
	fdIndex := int(index.(uint32))
	if fdIndex >= len(reply.FDs) {
		return nil, fmt.Errorf("portal returned an invalid EIS fd index")
	}
	return newEISConn(reply.FDs[fdIndex], sender)
}

func (p *waylandPlatform) getZones(ctx context.Context, session string) ([]topology.Monitor, uint32, error) {
	body := append(marshalDBusString(session), dbusEmptyDict()...)
	response, err := p.request(ctx, "org.freedesktop.portal.InputCapture", "GetZones", "oa{sv}", body)
	if err != nil {
		return nil, 0, err
	}
	zoneSet := uint32(0)
	if value, ok := response.results["zone_set"].(uint32); ok {
		zoneSet = value
	}
	raw, _ := response.results["zones"].([][4]uint32)
	monitors := make([]topology.Monitor, 0, len(raw))
	for i, zone := range raw {
		monitors = append(monitors, topology.Monitor{
			ID:     fmt.Sprintf("zone-%d", i),
			X:      int(int32(zone[2])),
			Y:      int(int32(zone[3])),
			Width:  int(zone[0]),
			Height: int(zone[1]),
			Scale:  1,
		})
	}
	return monitors, zoneSet, nil
}

func (p *waylandPlatform) setBarriers(ctx context.Context, session string, zoneSet uint32, zones []topology.Monitor) error {
	positions := make([][4]int32, 0, len(zones)*4)
	for _, zone := range zones {
		x, y := int32(zone.X), int32(zone.Y)
		w, h := int32(zone.VisibleWidth()), int32(zone.VisibleHeight())
		if outerEdge(zones, zone, edgeLeft) {
			positions = append(positions, [4]int32{x, y, x, y + h - 1})
		}
		if outerEdge(zones, zone, edgeRight) {
			positions = append(positions, [4]int32{x + w, y, x + w, y + h - 1})
		}
		if outerEdge(zones, zone, edgeTop) {
			positions = append(positions, [4]int32{x, y, x + w - 1, y})
		}
		if outerEdge(zones, zone, edgeBottom) {
			positions = append(positions, [4]int32{x, y + h, x + w - 1, y + h})
		}
	}
	body := append(append(marshalDBusString(session), dbusEmptyDict()...), marshalDBusBarrierArray(positions)...)
	body = append(body, marshalDBusUint32(zoneSet)...)
	_, err := p.request(ctx, "org.freedesktop.portal.InputCapture", "SetPointerBarriers", "oa{sv}aa{sv}u", body)
	return err
}

type zoneEdge int

const (
	edgeLeft zoneEdge = iota
	edgeRight
	edgeTop
	edgeBottom
)

func outerEdge(zones []topology.Monitor, zone topology.Monitor, edge zoneEdge) bool {
	for _, other := range zones {
		if other.ID == zone.ID {
			continue
		}
		switch edge {
		case edgeLeft:
			if other.X+other.VisibleWidth() == zone.X && rangesOverlap(other.Y, other.Y+other.VisibleHeight(), zone.Y, zone.Y+zone.VisibleHeight()) {
				return false
			}
		case edgeRight:
			if zone.X+zone.VisibleWidth() == other.X && rangesOverlap(other.Y, other.Y+other.VisibleHeight(), zone.Y, zone.Y+zone.VisibleHeight()) {
				return false
			}
		case edgeTop:
			if other.Y+other.VisibleHeight() == zone.Y && rangesOverlap(other.X, other.X+other.VisibleWidth(), zone.X, zone.X+zone.VisibleWidth()) {
				return false
			}
		case edgeBottom:
			if zone.Y+zone.VisibleHeight() == other.Y && rangesOverlap(other.X, other.X+other.VisibleWidth(), zone.X, zone.X+zone.VisibleWidth()) {
				return false
			}
		}
	}
	return true
}

func rangesOverlap(a1, a2, b1, b2 int) bool {
	return a1 < b2 && b1 < a2
}

func (p *waylandPlatform) watchActivation(ctx context.Context, session string) {
	for {
		msg, err := p.dbus.WaitSignal(ctx, "org.freedesktop.portal.InputCapture", "Activated", "")
		if err != nil {
			return
		}
		handle, next, err := decodeDBusValue(msg.Body, 0, "o")
		if err != nil || handle.(string) != session {
			continue
		}
		options, _, err := decodeDBusValue(msg.Body, next, "a{sv}")
		if err == nil {
			if point, ok := portalCursorPosition(options.(map[string]any)); ok {
				p.mu.Lock()
				p.cursor = point
				p.mu.Unlock()
			}
		}
		p.mu.Lock()
		p.active = true
		p.mu.Unlock()
		for {
			deactivated, err := p.dbus.WaitSignal(ctx, "org.freedesktop.portal.InputCapture", "Deactivated", "")
			if err != nil {
				return
			}
			handle, _, err := decodeDBusValue(deactivated.Body, 0, "o")
			if err == nil && handle.(string) == session {
				break
			}
		}
		p.mu.Lock()
		p.active = false
		p.mu.Unlock()
	}
}

func portalCursorPosition(values map[string]any) (topology.Point, bool) {
	raw, ok := values["cursor_position"].([]float64)
	if !ok || len(raw) < 2 {
		return topology.Point{}, false
	}
	return topology.Point{X: raw[0], Y: raw[1]}, true
}

func (p *waylandPlatform) Name() string { return "wayland" }

func (p *waylandPlatform) ScreenLayout() (topology.Layout, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return topology.Layout{Version: uint64(p.zoneSet + 1), Monitors: append([]topology.Monitor(nil), p.zones...)}, nil
}

func (p *waylandPlatform) CursorPosition() (topology.Point, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.cursor, nil
}

func (p *waylandPlatform) SetCursor(position topology.Point) error {
	p.mu.Lock()
	p.cursor = position
	p.mu.Unlock()
	options := marshalDBusDict([]dbusEntry{{Key: "cursor_position", Sig: "(dd)", Value: append(marshalDBusDouble(position.X), marshalDBusDouble(position.Y)...)}})
	body := append(marshalDBusString(p.inputSession), options...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := p.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.InputCapture", "Release", "oa{sv}", body, nil)
	return err
}

func (p *waylandPlatform) StartCapture(ctx context.Context, out chan<- event.InputEvent) error {
	p.mu.Lock()
	p.out = out
	p.running = true
	p.mu.Unlock()
	go p.forwardEvents(ctx)
	return nil
}

func (p *waylandPlatform) forwardEvents(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case e := <-p.receiver.events:
			p.mu.Lock()
			switch e.Kind {
			case event.MoveAbsolute:
				p.cursor = topology.Point{X: e.X, Y: e.Y}
			case event.MoveRelative:
				p.cursor.X += e.DX
				p.cursor.Y += e.DY
			}
			out, active, running := p.out, p.active, p.running
			p.mu.Unlock()
			if running && active && out != nil {
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}
}

func (p *waylandPlatform) StopCapture() error {
	p.mu.Lock()
	p.running = false
	p.mu.Unlock()
	body := append(marshalDBusString(p.inputSession), dbusEmptyDict()...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = p.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.InputCapture", "Disable", "oa{sv}", body, nil)
	return nil
}

func (p *waylandPlatform) Inject(e event.InputEvent) error {
	if e.Kind == event.MoveAbsolute {
		p.mu.Lock()
		from := p.cursor
		p.cursor = topology.Point{X: e.X, Y: e.Y}
		p.mu.Unlock()
		// The RemoteDesktop portal usually exposes only a relative pointer.
		// Walk the cursor to the handoff point when no absolute device exists.
		if !p.sender.hasAbsolutePointer() {
			e = event.InputEvent{Kind: event.MoveRelative, DX: e.X - from.X, DY: e.Y - from.Y, Timestamp: e.Timestamp}
		}
	}
	err := p.sender.Inject(e)
	if err != nil {
		return err
	}
	p.mu.Lock()
	if e.Kind == event.Key {
		if e.Pressed {
			p.held[e.Key] = true
		} else {
			delete(p.held, e.Key)
		}
	}
	p.mu.Unlock()
	return nil
}

func (p *waylandPlatform) ReleaseAllKeys() error {
	p.mu.Lock()
	keys := make([]string, 0, len(p.held))
	for key := range p.held {
		keys = append(keys, key)
	}
	p.held = make(map[string]bool)
	p.mu.Unlock()
	for _, key := range keys {
		_ = p.sender.Inject(event.InputEvent{Kind: event.Key, Key: key, Pressed: false})
	}
	return nil
}

func (p *waylandPlatform) Grab() error   { return nil }
func (p *waylandPlatform) Ungrab() error { return nil }

func (p *waylandPlatform) Clipboard() Clipboard { return p.clip }

func (p *waylandPlatform) Close() error {
	p.closeOnce.Do(func() {
		if p.receiver != nil {
			_ = p.receiver.Close()
		}
		if p.sender != nil {
			_ = p.sender.Close()
		}
		if p.dbus != nil {
			_ = p.dbus.Close()
		}
	})
	return nil
}

func (p *waylandPlatform) clipboardRequest(ctx context.Context, session string) error {
	body := append(marshalDBusString(session), dbusEmptyDict()...)
	_, err := p.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.Clipboard", "RequestClipboard", "oa{sv}", body, nil)
	return err
}

func (p *waylandPlatform) watchClipboardTransfers(ctx context.Context, session string) {
	for {
		msg, err := p.dbus.WaitSignal(ctx, "org.freedesktop.portal.Clipboard", "SelectionTransfer", "")
		if err != nil {
			return
		}
		if len(msg.Body) < 8 {
			continue
		}
		pos := 0
		pathValue, next, err := decodeDBusValue(msg.Body, pos, "o")
		if err != nil || pathValue.(string) != session {
			continue
		}
		_, next, err = decodeDBusValue(msg.Body, next, "s")
		if err != nil {
			continue
		}
		serialValue, _, err := decodeDBusValue(msg.Body, next, "u")
		if err != nil {
			continue
		}
		serial := serialValue.(uint32)
		reply, err := p.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.Clipboard", "SelectionWrite", "ou", append(marshalDBusString(session), marshalDBusUint32(serial)...), nil)
		if err != nil {
			continue
		}
		index, _, err := decodeDBusValue(reply.Body, 0, "u")
		if err != nil || int(index.(uint32)) >= len(reply.FDs) {
			continue
		}
		file := os.NewFile(uintptr(reply.FDs[index.(uint32)]), "clipboard-write")
		p.mu.Lock()
		text := p.clip.text
		p.mu.Unlock()
		_, _ = io.WriteString(file, text)
		_ = file.Close()
		done := append(append(marshalDBusString(session), marshalDBusUint32(serial)...), marshalDBusUint32(1)...)
		_, _ = p.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.Clipboard", "SelectionWriteDone", "oub", done, nil)
	}
}

type portalClipboard struct {
	platform *waylandPlatform
	session  string
	enabled  bool
	text     string
}

func (c *portalClipboard) Read() (string, error) {
	if c == nil || !c.enabled {
		return "", fmt.Errorf("portal clipboard is unavailable on this session")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	body := append(marshalDBusString(c.session), marshalDBusString(clipboardMIME)...)
	reply, err := c.platform.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.Clipboard", "SelectionRead", "os", body, nil)
	if err != nil {
		return "", err
	}
	index, _, err := decodeDBusValue(reply.Body, 0, "u")
	if err != nil {
		return "", err
	}
	fdIndex := int(index.(uint32))
	if fdIndex >= len(reply.FDs) {
		return "", fmt.Errorf("portal returned an invalid clipboard fd")
	}
	file := os.NewFile(uintptr(reply.FDs[fdIndex]), "clipboard-read")
	defer func() { _ = file.Close() }()
	data, err := io.ReadAll(file)
	if err != nil {
		return "", err
	}
	return strings.TrimSuffix(string(data), "\x00"), nil
}

func (c *portalClipboard) Write(value string) error {
	if c == nil || !c.enabled {
		return fmt.Errorf("portal clipboard is unavailable on this session")
	}
	c.platform.mu.Lock()
	c.text = value
	c.platform.mu.Unlock()
	options := marshalDBusDict([]dbusEntry{{Key: "mime_types", Sig: "as", Value: marshalDBusStringArray([]string{clipboardMIME})}})
	body := append(marshalDBusString(c.session), options...)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := c.platform.dbus.Call(ctx, portalDestination, portalPath, "org.freedesktop.portal.Clipboard", "SetSelection", "oa{sv}", body, nil)
	return err
}
