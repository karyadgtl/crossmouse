package topology

import (
	"fmt"
	"math"
	"strings"
)

// Edge is one side of a monitor. Neighbours are configured per monitor and
// per edge; there is no implicit geometry-based handoff.
type Edge string

const (
	EdgeLeft   Edge = "left"
	EdgeRight  Edge = "right"
	EdgeTop    Edge = "top"
	EdgeBottom Edge = "bottom"
)

var AllEdges = []Edge{EdgeLeft, EdgeRight, EdgeTop, EdgeBottom}

func (e Edge) Valid() bool {
	switch e {
	case EdgeLeft, EdgeRight, EdgeTop, EdgeBottom:
		return true
	default:
		return false
	}
}

func ParseEdge(s string) (Edge, error) {
	e := Edge(strings.ToLower(strings.TrimSpace(s)))
	if !e.Valid() {
		return "", fmt.Errorf("invalid edge %q: want left, right, top or bottom", s)
	}
	return e, nil
}

func (e Edge) Opposite() Edge {
	switch e {
	case EdgeLeft:
		return EdgeRight
	case EdgeRight:
		return EdgeLeft
	case EdgeTop:
		return EdgeBottom
	case EdgeBottom:
		return EdgeTop
	default:
		return ""
	}
}

// Point is in logical screen coordinates, matching the monitor rectangles.
type Point struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
}

// Monitor is a detected display. Width/Height and X/Y are logical pixels in
// the global screen coordinate space; scale and rotation are recorded for
// diagnostics and for edge fraction mapping.
type Monitor struct {
	ID       string  `json:"id"`
	X        int     `json:"x"`
	Y        int     `json:"y"`
	Width    int     `json:"width"`
	Height   int     `json:"height"`
	Scale    float64 `json:"scale"`
	Rotation int     `json:"rotation"`
}

func (m Monitor) Valid() error {
	if strings.TrimSpace(m.ID) == "" {
		return fmt.Errorf("monitor id is empty")
	}
	if m.Width <= 0 || m.Height <= 0 {
		return fmt.Errorf("monitor %q has invalid size %dx%d", m.ID, m.Width, m.Height)
	}
	if m.Scale <= 0 || math.IsNaN(m.Scale) || math.IsInf(m.Scale, 0) {
		return fmt.Errorf("monitor %q has invalid scale %v", m.ID, m.Scale)
	}
	if m.Rotation%90 != 0 || m.Rotation < 0 || m.Rotation >= 360 {
		return fmt.Errorf("monitor %q has invalid rotation %d: want 0, 90, 180 or 270", m.ID, m.Rotation)
	}
	return nil
}

// VisibleWidth/Height describe the rectangle as the user sees it after
// rotation. RandR reports the framebuffer size, which is swapped at 90/270.
func (m Monitor) VisibleWidth() int {
	if m.Rotation == 90 || m.Rotation == 270 {
		return m.Height
	}
	return m.Width
}

func (m Monitor) VisibleHeight() int {
	if m.Rotation == 90 || m.Rotation == 270 {
		return m.Width
	}
	return m.Height
}

func (m Monitor) Contains(p Point) bool {
	return p.X >= float64(m.X) && p.X < float64(m.X+m.VisibleWidth()) &&
		p.Y >= float64(m.Y) && p.Y < float64(m.Y+m.VisibleHeight())
}

// Neighbor is the monitor on the other side of a configured edge.
type Neighbor struct {
	DeviceID  string `json:"device_id"`
	MonitorID string `json:"monitor_id"`
}

// Map is keyed by local monitor ID, then by edge.
type Map map[string]map[Edge]Neighbor

// Layout is the multimonitor geometry and the explicit adjacency graph.
type Layout struct {
	Version   uint64    `json:"version"`
	Monitors  []Monitor `json:"monitors"`
	Neighbors Map       `json:"neighbors"`
}

func (l Layout) Monitor(id string) (Monitor, bool) {
	for _, m := range l.Monitors {
		if m.ID == id {
			return m, true
		}
	}
	return Monitor{}, false
}

func (l Layout) Neighbor(monitorID string, edge Edge) (Neighbor, bool) {
	byEdge, ok := l.Neighbors[monitorID]
	if !ok {
		return Neighbor{}, false
	}
	n, ok := byEdge[edge]
	return n, ok
}

func (l Layout) Validate(selfID string) error {
	if selfID == "" {
		return fmt.Errorf("device id is empty")
	}
	seen := make(map[string]bool, len(l.Monitors))
	for _, m := range l.Monitors {
		if err := m.Valid(); err != nil {
			return err
		}
		if seen[m.ID] {
			return fmt.Errorf("duplicate monitor id %q", m.ID)
		}
		seen[m.ID] = true
	}
	for monitorID, byEdge := range l.Neighbors {
		if !seen[monitorID] {
			return fmt.Errorf("neighbours refer to unknown local monitor %q", monitorID)
		}
		for edge, n := range byEdge {
			if !edge.Valid() {
				return fmt.Errorf("monitor %q has invalid edge %q", monitorID, edge)
			}
			if n.DeviceID == "" || n.MonitorID == "" {
				return fmt.Errorf("monitor %q edge %q has an incomplete neighbour", monitorID, edge)
			}
			if n.DeviceID == selfID {
				return fmt.Errorf("monitor %q edge %q points back at this device", monitorID, edge)
			}
			if seen[n.MonitorID] && n.DeviceID == selfID {
				return fmt.Errorf("monitor %q edge %q points at a local monitor", monitorID, edge)
			}
		}
	}
	return nil
}

// MapCrossing maps a point on the source edge onto the opposite edge of the
// destination monitor, preserving the fraction along the edge. Rotation is
// respected by using the visible rectangle on both sides.
func MapCrossing(src Monitor, edge Edge, p Point, dst Monitor) (Point, error) {
	if !edge.Valid() {
		return Point{}, fmt.Errorf("invalid edge %q", edge)
	}
	if err := src.Valid(); err != nil {
		return Point{}, err
	}
	if err := dst.Valid(); err != nil {
		return Point{}, err
	}
	var t float64
	switch edge {
	case EdgeLeft, EdgeRight:
		t = (p.Y - float64(src.Y)) / float64(src.VisibleHeight())
	default:
		t = (p.X - float64(src.X)) / float64(src.VisibleWidth())
	}
	t = math.Min(1, math.Max(0, t))

	switch edge.Opposite() {
	case EdgeLeft:
		return Point{X: float64(dst.X), Y: float64(dst.Y) + t*float64(dst.VisibleHeight())}, nil
	case EdgeRight:
		return Point{X: float64(dst.X + dst.VisibleWidth()), Y: float64(dst.Y) + t*float64(dst.VisibleHeight())}, nil
	case EdgeTop:
		return Point{X: float64(dst.X) + t*float64(dst.VisibleWidth()), Y: float64(dst.Y)}, nil
	default:
		return Point{X: float64(dst.X) + t*float64(dst.VisibleWidth()), Y: float64(dst.Y + dst.VisibleHeight())}, nil
	}
}

// Crossed reports whether a move from a to b leaves m through edge, and
// returns the exact crossing point on that edge.
func Crossed(m Monitor, edge Edge, from, to Point) (Point, bool) {
	if !m.Contains(from) || !edge.Valid() {
		return Point{}, false
	}
	var p Point
	var crossed bool
	switch edge {
	case EdgeLeft:
		crossed = to.X < float64(m.X)
		p = Point{X: float64(m.X)}
	case EdgeRight:
		crossed = to.X >= float64(m.X+m.VisibleWidth())
		p = Point{X: float64(m.X+m.VisibleWidth()) - 0.001}
	case EdgeTop:
		crossed = to.Y < float64(m.Y)
		p = Point{Y: float64(m.Y)}
	case EdgeBottom:
		crossed = to.Y >= float64(m.Y+m.VisibleHeight())
		p = Point{Y: float64(m.Y+m.VisibleHeight()) - 0.001}
	}
	if !crossed {
		return Point{}, false
	}
	// Interpolate the other coordinate at the edge crossing.
	dx, dy := to.X-from.X, to.Y-from.Y
	switch edge {
	case EdgeLeft:
		if dx < 0 {
			p.Y = from.Y + (p.X-from.X)*(dy/dx)
		}
	case EdgeRight:
		if dx > 0 {
			p.Y = from.Y + (p.X-from.X)*(dy/dx)
		}
	case EdgeTop:
		if dy < 0 {
			p.X = from.X + (p.Y-from.Y)*(dx/dy)
		}
	case EdgeBottom:
		if dy > 0 {
			p.X = from.X + (p.Y-from.Y)*(dx/dy)
		}
	}
	return p, true
}
