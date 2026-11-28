// Package event defines input events and the typed v2 control messages.
// Wire payloads are JSON inside encrypted frames; nothing here is compatible
// with the Python v1 protocol.
package event

import (
	"encoding/json"
	"fmt"

	"github.com/karyadgtl/crossmouse/internal/topology"
)

type Type uint8

const (
	TypeHello     Type = 1
	TypeHandoff   Type = 2
	TypeInput     Type = 3
	TypeClipboard Type = 4
	TypeLayout    Type = 5
	TypeHeartbeat Type = 6
	TypeRelease   Type = 7
)

func (t Type) Valid() bool { return t >= TypeHello && t <= TypeRelease }

func (t Type) String() string {
	switch t {
	case TypeHello:
		return "HELLO"
	case TypeHandoff:
		return "HANDOFF"
	case TypeInput:
		return "INPUT"
	case TypeClipboard:
		return "CLIPBOARD"
	case TypeLayout:
		return "LAYOUT"
	case TypeHeartbeat:
		return "HEARTBEAT"
	case TypeRelease:
		return "RELEASE"
	default:
		return fmt.Sprintf("TYPE(%d)", uint8(t))
	}
}

// Kind is the kind of a local input event.
type Kind string

const (
	MoveAbsolute Kind = "move_absolute"
	MoveRelative Kind = "move_relative"
	Button       Kind = "button"
	Key          Kind = "key"
	Scroll       Kind = "scroll"
)

// InputEvent is platform-neutral. X/Y are logical screen coordinates for
// absolute moves; DX/DY are pixel or wheel deltas for relative events.
type InputEvent struct {
	Kind      Kind    `json:"kind"`
	X         float64 `json:"x,omitempty"`
	Y         float64 `json:"y,omitempty"`
	DX        float64 `json:"dx,omitempty"`
	DY        float64 `json:"dy,omitempty"`
	Button    string  `json:"button,omitempty"`
	Pressed   bool    `json:"pressed,omitempty"`
	Key       string  `json:"key,omitempty"`
	Timestamp int64   `json:"ts,omitempty"`
}

// Hello carries device identity in the encrypted handshake.
type Hello struct {
	DeviceID      string `json:"device_id"`
	ListenPort    int    `json:"listen_port"`
	LayoutVersion uint64 `json:"layout_version"`
}

// Handoff transfers control to a neighbour monitor. Path is the ordered list
// of devices visited so far, including the target; the clipboard follows it.
type Handoff struct {
	Token     string   `json:"token"`
	From      string   `json:"from"`
	To        string   `json:"to"`
	MonitorID string   `json:"monitor_id"`
	X         float64  `json:"x"`
	Y         float64  `json:"y"`
	Path      []string `json:"path"`
}

// Input carries a batch of injected events under a handoff token.
type Input struct {
	Token  string       `json:"token"`
	Events []InputEvent `json:"events"`
}

// Clipboard is sent only to the next device in Path, never to the mesh.
type Clipboard struct {
	Text   string   `json:"text"`
	Origin string   `json:"origin"`
	Path   []string `json:"path"`
	Seq    uint64   `json:"seq"`
}

// Layout announces geometry and adjacency changes.
type Layout struct {
	Layout topology.Layout `json:"layout"`
}

// Heartbeat doubles as the active-controller broadcast.
type Heartbeat struct {
	ActiveController string `json:"active_controller"`
	Timestamp        int64  `json:"timestamp"`
}

// Release tells a previous owner to drop captured input.
type Release struct {
	Token string   `json:"token"`
	Keys  []string `json:"keys"`
}

func Payload(t Type) (any, error) {
	switch t {
	case TypeHello:
		return &Hello{}, nil
	case TypeHandoff:
		return &Handoff{}, nil
	case TypeInput:
		return &Input{}, nil
	case TypeClipboard:
		return &Clipboard{}, nil
	case TypeLayout:
		return &Layout{}, nil
	case TypeHeartbeat:
		return &Heartbeat{}, nil
	case TypeRelease:
		return &Release{}, nil
	default:
		return nil, fmt.Errorf("unknown message type %d", uint8(t))
	}
}

func Decode(t Type, data []byte) (any, error) {
	if !t.Valid() {
		return nil, fmt.Errorf("unknown message type %d", uint8(t))
	}
	p, err := Payload(t)
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, p); err != nil {
		return nil, fmt.Errorf("decode %s: %w", t, err)
	}
	return p, nil
}

func Encode(t Type, payload any) ([]byte, error) {
	if !t.Valid() {
		return nil, fmt.Errorf("unknown message type %d", uint8(t))
	}
	want, err := Payload(t)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("encode %s: %w", t, err)
	}
	if err := json.Unmarshal(data, want); err != nil {
		return nil, fmt.Errorf("payload is not a %s message: %w", t, err)
	}
	return data, nil
}
