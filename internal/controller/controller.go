// Package controller owns monitor-edge barriers, handoff tokens and input
// forwarding for the current handoff path.
package controller

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/clipboard"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
	"github.com/karyadgtl/crossmouse/internal/topology"
	"github.com/karyadgtl/crossmouse/internal/transport"
)

// Mesh is the subset of the session used by the controller.
type Mesh interface {
	Send(ctx context.Context, to string, t event.Type, payload any) error
	Broadcast(ctx context.Context, t event.Type, payload any) error
	SetActive(id string)
}

// State is a snapshot for diagnostics.
type State struct {
	Mode       string
	Target     string
	Token      string
	Path       []string
	Position   topology.Point
	MonitorID  string
	RemoteSeen map[string]string
}

type Controller struct {
	selfID string
	plat   platform.Platform
	mesh   Mesh
	clip   *clipboard.Manager
	hotkey []string
	debugf func(string, ...any)

	mu           sync.Mutex
	layout       topology.Layout
	mode         string // idle, sending, receiving
	target       string
	token        string
	path         []string
	position     topology.Point
	lastStep     topology.Point
	monitorID    string
	held         map[string]bool
	seenTokens   map[string]time.Time
	remoteActive map[string]string
	remoteLayout map[string]map[string]topology.Monitor
	captureDone  chan struct{}
}

func New(selfID string, layout topology.Layout, plat platform.Platform, mesh Mesh, clip *clipboard.Manager, hotkey string) (*Controller, error) {
	if selfID == "" {
		return nil, fmt.Errorf("device id is required")
	}
	if plat == nil || mesh == nil {
		return nil, fmt.Errorf("platform and mesh are required")
	}
	if err := layout.Validate(selfID); err != nil {
		return nil, fmt.Errorf("invalid layout: %w", err)
	}
	pos, err := plat.CursorPosition()
	if err != nil {
		return nil, fmt.Errorf("cursor position: %w", err)
	}
	c := &Controller{
		selfID:       selfID,
		plat:         plat,
		mesh:         mesh,
		clip:         clip,
		hotkey:       parseHotkey(hotkey),
		layout:       layout,
		mode:         "idle",
		position:     pos,
		monitorID:    monitorIDAt(layout, pos, ""),
		held:         make(map[string]bool),
		seenTokens:   make(map[string]time.Time),
		remoteActive: make(map[string]string),
		remoteLayout: make(map[string]map[string]topology.Monitor),
		captureDone:  make(chan struct{}),
	}
	c.debugf = func(string, ...any) {}
	return c, nil
}

func (c *Controller) SetDebugLogger(f func(string, ...any)) {
	c.mu.Lock()
	c.debugf = f
	c.mu.Unlock()
}

func (c *Controller) debug(format string, args ...any) {
	c.mu.Lock()
	f := c.debugf
	c.mu.Unlock()
	if f != nil {
		f(format, args...)
	}
}

// Run captures local input until ctx is done.
func (c *Controller) Run(ctx context.Context) error {
	events := make(chan event.InputEvent, 128)
	if err := c.plat.StartCapture(ctx, events); err != nil {
		return fmt.Errorf("start capture: %w", err)
	}
	defer close(c.captureDone)
	for {
		select {
		case <-ctx.Done():
			return c.plat.StopCapture()
		case e, ok := <-events:
			if !ok {
				return nil
			}
			if err := c.HandleLocal(ctx, e); err != nil {
				c.debug("local input error: %v", err)
			}
		}
	}
}

func (c *Controller) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	remote := make(map[string]string, len(c.remoteActive))
	for id, mode := range c.remoteActive {
		remote[id] = mode
	}
	return State{
		Mode:       c.mode,
		Target:     c.target,
		Token:      c.token,
		Path:       append([]string(nil), c.path...),
		Position:   c.position,
		MonitorID:  c.monitorID,
		RemoteSeen: remote,
	}
}

func (c *Controller) RequestHandoff(ctx context.Context, deviceID string) error {
	if deviceID == "" || deviceID == c.selfID {
		return fmt.Errorf("invalid handoff target %q", deviceID)
	}
	c.mu.Lock()
	if c.mode != "idle" {
		c.mu.Unlock()
		return fmt.Errorf("handoff already in progress")
	}
	layout := c.layout
	monitorID := c.monitorID
	if id := monitorIDAt(layout, c.position, monitorID); id != "" {
		monitorID = id
	}
	m, ok := layout.Monitor(monitorID)
	c.mu.Unlock()
	if !ok {
		return fmt.Errorf("unknown monitor %q", monitorID)
	}
	for _, edge := range topology.AllEdges {
		n, ok := layout.Neighbor(monitorID, edge)
		if !ok || n.DeviceID != deviceID {
			continue
		}
		return c.takeHandoff(ctx, monitorID, edge, edgePoint(m, edge))
	}
	return fmt.Errorf("no configured edge from %s to %s", monitorID, deviceID)
}

func edgePoint(m topology.Monitor, edge topology.Edge) topology.Point {
	centerX := float64(m.X) + float64(m.VisibleWidth())/2
	centerY := float64(m.Y) + float64(m.VisibleHeight())/2
	switch edge {
	case topology.EdgeLeft:
		return topology.Point{X: float64(m.X), Y: centerY}
	case topology.EdgeRight:
		return topology.Point{X: float64(m.X + m.VisibleWidth()), Y: centerY}
	case topology.EdgeTop:
		return topology.Point{X: centerX, Y: float64(m.Y)}
	default:
		return topology.Point{X: centerX, Y: float64(m.Y + m.VisibleHeight())}
	}
}

// HandleLocal processes one captured input event.
func (c *Controller) HandleLocal(ctx context.Context, e event.InputEvent) error {
	c.mu.Lock()
	c.trackEventLocked(e)
	c.updateKeyLocked(e)
	panicking := c.panicHitLocked()
	c.mu.Unlock()

	if panicking {
		return c.panicRelease(ctx)
	}
	if crossing, monitorID, edge, crossingPoint := c.findCrossing(); crossing {
		return c.takeHandoff(ctx, monitorID, edge, crossingPoint)
	}

	c.mu.Lock()
	mode, target, token := c.mode, c.target, c.token
	c.mu.Unlock()
	if mode == "sending" && target != "" {
		return c.mesh.Send(ctx, target, event.TypeInput, event.Input{Token: token, Events: []event.InputEvent{e}})
	}
	return nil
}

// HandleMessage processes a message received from a peer.
func (c *Controller) HandleMessage(ctx context.Context, from string, msg transport.Message) error {
	switch p := msg.Payload.(type) {
	case *event.Handoff:
		return c.acceptHandoff(ctx, from, p)
	case *event.Input:
		return c.injectInput(ctx, from, p)
	case *event.Release:
		c.releaseForToken(p.Token)
		return nil
	case *event.Heartbeat:
		c.mu.Lock()
		c.remoteActive[from] = p.ActiveController
		c.mu.Unlock()
		return nil
	case *event.Layout:
		c.UpdateRemoteLayout(from, p.Layout)
		return nil
	}
	return nil
}

func (c *Controller) findCrossing() (bool, string, topology.Edge, topology.Point) {
	c.mu.Lock()
	current := c.position
	prev := c.lastStep
	monitorID := c.monitorID
	layout := c.layout
	c.mu.Unlock()
	if id := monitorIDAt(layout, current, monitorID); id != "" {
		monitorID = id
	}
	m, ok := layout.Monitor(monitorID)
	if !ok {
		return false, "", "", topology.Point{}
	}
	for _, edge := range topology.AllEdges {
		p, crossed := topology.Crossed(m, edge, prev, current)
		if crossed {
			return true, monitorID, edge, p
		}
	}
	return false, "", "", topology.Point{}
}

func (c *Controller) trackEventLocked(e event.InputEvent) {
	prev := c.position
	switch e.Kind {
	case event.MoveAbsolute:
		c.position = topology.Point{X: e.X, Y: e.Y}
	case event.MoveRelative:
		c.position.X += e.DX
		c.position.Y += e.DY
	}
	c.lastStep = prev
	c.monitorID = monitorIDAt(c.layout, c.position, c.monitorID)
}

func (c *Controller) updateKeyLocked(e event.InputEvent) {
	if e.Kind != event.Key {
		return
	}
	if e.Pressed {
		c.held[normalizeKey(e.Key)] = true
	} else {
		delete(c.held, normalizeKey(e.Key))
	}
}

func (c *Controller) panicHitLocked() bool {
	if len(c.hotkey) == 0 {
		return false
	}
	for _, key := range c.hotkey {
		if !c.held[key] {
			return false
		}
	}
	return true
}

func (c *Controller) panicRelease(ctx context.Context) error {
	c.mu.Lock()
	target, token := c.target, c.token
	c.mode, c.target, c.token, c.path = "idle", "", "", nil
	c.held = make(map[string]bool)
	c.mu.Unlock()
	c.plat.ReleaseAllKeys()
	if grabber, ok := c.plat.(platform.Grabber); ok {
		_ = grabber.Ungrab()
	}
	if target != "" {
		_ = c.mesh.Send(ctx, target, event.TypeRelease, event.Release{Token: token})
	}
	c.mesh.SetActive("")
	return nil
}

func (c *Controller) takeHandoff(ctx context.Context, monitorID string, edge topology.Edge, p topology.Point) error {
	c.mu.Lock()
	n, ok := c.layout.Neighbor(monitorID, edge)
	if !ok {
		c.mu.Unlock()
		if grabber, ok := c.plat.(platform.Grabber); ok {
			_ = grabber.Grab()
		}
		return nil
	}
	src, ok := c.layout.Monitor(monitorID)
	if !ok {
		c.mu.Unlock()
		return fmt.Errorf("unknown source monitor %q", monitorID)
	}
	path := append([]string(nil), c.path...)
	if len(path) == 0 || path[len(path)-1] != c.selfID {
		path = []string{c.selfID}
	}
	path = append(path, n.DeviceID)
	token, err := newToken()
	if err != nil {
		c.mu.Unlock()
		return err
	}
	c.mode, c.target, c.token, c.path = "sending", n.DeviceID, token, path
	c.mu.Unlock()

	c.plat.ReleaseAllKeys()
	if grabber, ok := c.plat.(platform.Grabber); ok {
		_ = grabber.Ungrab()
	}
	c.mu.Lock()
	dst, known := c.remoteLayout[n.DeviceID][n.MonitorID]
	c.mu.Unlock()
	if !known {
		dst = topology.Monitor{ID: n.MonitorID, Scale: 1, Width: int(src.VisibleWidth()), Height: int(src.VisibleHeight())}
	}
	entry, err := topology.MapCrossing(src, edge, p, dst)
	if err != nil {
		return err
	}
	msg := event.Handoff{Token: token, From: c.selfID, To: n.DeviceID, MonitorID: n.MonitorID, X: entry.X, Y: entry.Y, Path: path}
	if err := c.mesh.Send(ctx, n.DeviceID, event.TypeHandoff, msg); err != nil {
		c.mu.Lock()
		c.mode, c.target, c.token, c.path = "idle", "", "", nil
		c.mu.Unlock()
		return err
	}
	c.mesh.SetActive(n.DeviceID)
	if c.clip != nil {
		if err := c.clip.Propagate(path); err != nil {
			c.debug("clipboard propagation failed: %v", err)
		}
	}
	c.debug("handoff %s -> %s (%s:%s) token=%s", c.selfID, n.DeviceID, n.MonitorID, edge, token)
	return nil
}

func (c *Controller) acceptHandoff(ctx context.Context, from string, h *event.Handoff) error {
	if h == nil || h.To != c.selfID || h.Token == "" || len(h.Path) == 0 {
		return fmt.Errorf("invalid handoff")
	}
	c.mu.Lock()
	if _, seen := c.seenTokens[h.Token]; seen {
		c.mu.Unlock()
		return nil
	}
	c.seenTokens[h.Token] = time.Now()
	_, monitorOK := c.layout.Monitor(h.MonitorID)
	if !monitorOK {
		c.mu.Unlock()
		return fmt.Errorf("handoff targets unknown monitor %q", h.MonitorID)
	}
	c.mode, c.target, c.token, c.path = "receiving", from, h.Token, append([]string(nil), h.Path...)
	c.position = topology.Point{X: h.X, Y: h.Y}
	c.monitorID = monitorIDAt(c.layout, c.position, h.MonitorID)
	c.mu.Unlock()

	_ = c.plat.SetCursor(c.position)
	if grabber, ok := c.plat.(platform.Grabber); ok {
		_ = grabber.Grab()
	}
	c.mesh.SetActive(c.selfID)
	_ = c.mesh.Send(ctx, from, event.TypeRelease, event.Release{Token: h.Token})
	c.debug("accepted handoff from %s token=%s at %.1f,%.1f", from, h.Token, h.X, h.Y)
	return nil
}

func (c *Controller) injectInput(ctx context.Context, from string, in *event.Input) error {
	if in == nil {
		return nil
	}
	c.mu.Lock()
	receiving := c.mode == "receiving" && in.Token == c.token && from == c.target
	c.mu.Unlock()
	if !receiving {
		return nil
	}
	var crossed bool
	var monitorID string
	var edge topology.Edge
	var point topology.Point
	for _, e := range in.Events {
		c.mu.Lock()
		c.trackEventLocked(e)
		c.mu.Unlock()
		if err := c.plat.Inject(e); err != nil {
			return err
		}
		c.mu.Lock()
		prev := c.lastStep
		current := c.position
		id := c.monitorID
		layout := c.layout
		c.mu.Unlock()
		if id := monitorIDAt(layout, current, id); id != "" {
			monitorID = id
		}
		for _, candidate := range topology.AllEdges {
			m, ok := layout.Monitor(monitorID)
			if !ok {
				continue
			}
			if p, ok := topology.Crossed(m, candidate, prev, current); ok {
				crossed, edge, point = true, candidate, p
				break
			}
		}
		if crossed {
			break
		}
	}
	if crossed {
		return c.takeHandoff(ctx, monitorID, edge, point)
	}
	return nil
}

// UpdateRemoteLayout records a peer's monitor geometry, which is needed to
// map a crossing onto the configured neighbour monitor by fraction.
func (c *Controller) UpdateRemoteLayout(deviceID string, layout topology.Layout) {
	if deviceID == "" || deviceID == c.selfID {
		return
	}
	monitors := make(map[string]topology.Monitor, len(layout.Monitors))
	for _, m := range layout.Monitors {
		monitors[m.ID] = m
	}
	c.mu.Lock()
	c.remoteLayout[deviceID] = monitors
	c.mu.Unlock()
}

func (c *Controller) releaseForToken(token string) {
	c.mu.Lock()
	if token != "" && token != c.token {
		c.mu.Unlock()
		return
	}
	c.mode, c.target, c.token, c.path = "idle", "", "", nil
	c.mu.Unlock()
	c.plat.ReleaseAllKeys()
	if grabber, ok := c.plat.(platform.Grabber); ok {
		_ = grabber.Ungrab()
	}
}

// InvalidateLayout drops any in-flight handoff after a local geometry change.
func (c *Controller) InvalidateLayout(layout topology.Layout) error {
	if err := layout.Validate(c.selfID); err != nil {
		return err
	}
	c.mu.Lock()
	c.layout = layout
	c.mode, c.target, c.token, c.path = "idle", "", "", nil
	c.position, _ = c.plat.CursorPosition()
	c.monitorID = monitorIDAt(layout, c.position, "")
	c.mu.Unlock()
	c.plat.ReleaseAllKeys()
	if grabber, ok := c.plat.(platform.Grabber); ok {
		_ = grabber.Ungrab()
	}
	c.mesh.SetActive("")
	return nil
}

func monitorIDAt(layout topology.Layout, p topology.Point, fallback string) string {
	for _, m := range layout.Monitors {
		if m.Contains(p) {
			return m.ID
		}
	}
	return fallback
}

func newToken() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return hex.EncodeToString(buf), nil
}

func parseHotkey(s string) []string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" || s == "none" {
		return nil
	}
	parts := strings.Split(s, "+")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, normalizeKey(part))
		}
	}
	return out
}

func normalizeKey(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	aliases := map[string]string{
		"control": "ctrl", "controlleft": "ctrl", "controlright": "ctrl",
		"altleft": "alt", "altright": "alt", "option": "alt",
		"shiftleft": "shift", "shiftright": "shift",
		"superleft": "super", "superright": "super", "meta": "super", "win": "super",
	}
	if v, ok := aliases[k]; ok {
		return v
	}
	return k
}
