// Package clipboard propagates plain text along the current handoff path.
// It never broadcasts text to the whole mesh.
package clipboard

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
)

// Sender is the subset of the session used for clipboard delivery.
type Sender interface {
	Send(ctx context.Context, to string, t event.Type, payload any) error
}

type entry struct {
	text string
	seq  uint64
	path []string
}

// Manager stores the current text and routes it one hop at a time.
type Manager struct {
	selfID  string
	enabled bool
	clip    platform.Clipboard
	mesh    Sender

	mu         sync.Mutex
	current    event.Clipboard
	hasCurrent bool
	entries    map[string]entry
}

func New(selfID string, enabled bool, clip platform.Clipboard, mesh Sender) *Manager {
	return &Manager{
		selfID:  selfID,
		enabled: enabled,
		clip:    clip,
		mesh:    mesh,
		entries: make(map[string]entry),
	}
}

func (m *Manager) Enabled() bool { return m.enabled }

// Current returns a snapshot with origin, sequence and visited path.
func (m *Manager) Current() event.Clipboard {
	m.mu.Lock()
	defer m.mu.Unlock()
	return copyMessage(m.current)
}

// SetLocal records a text change made on this device.
func (m *Manager) SetLocal(text string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.hasCurrent && m.current.Text == text {
		return
	}
	seq := uint64(0)
	if m.current.Origin == m.selfID {
		seq = m.current.Seq
	}
	m.current = event.Clipboard{Text: text, Origin: m.selfID, Path: []string{m.selfID}, Seq: seq + 1}
	m.entries[m.selfID] = entry{text: text, seq: m.current.Seq, path: append([]string(nil), m.current.Path...)}
	m.hasCurrent = true
}

// Handle accepts a clipboard message from the previous hop. If this device
// is not the last hop it forwards to the next device in the path only.
func (m *Manager) Handle(msg *event.Clipboard) error {
	if msg == nil || len(msg.Path) == 0 {
		return fmt.Errorf("clipboard message has no path")
	}
	stored := copyMessage(*msg)
	index := -1
	for i, id := range stored.Path {
		if id == m.selfID {
			index = i
		}
	}
	if index < 0 {
		return fmt.Errorf("clipboard path %v does not include %s", stored.Path, m.selfID)
	}

	m.mu.Lock()
	if prev, ok := m.entries[stored.Origin]; ok && stored.Seq < prev.seq {
		m.mu.Unlock()
		return nil
	}
	sameText := m.hasCurrent && stored.Text == m.current.Text
	m.current = stored
	m.entries[stored.Origin] = entry{text: stored.Text, seq: stored.Seq, path: append([]string(nil), stored.Path...)}
	m.hasCurrent = true
	m.mu.Unlock()

	if !m.enabled || sameText {
		return nil
	}
	if index == len(stored.Path)-1 {
		if stored.Origin == m.selfID {
			return nil
		}
		return m.clip.Write(stored.Text)
	}
	next := stored.Path[index+1]
	return m.mesh.Send(context.Background(), next, event.TypeClipboard, copyMessage(stored))
}

// Propagate sends the current text to the next device in path. It is called
// on handoff with the full origin-to-target path.
func (m *Manager) Propagate(path []string) error {
	if !m.enabled || len(path) < 2 {
		return nil
	}
	index := -1
	for i, id := range path {
		if id == m.selfID {
			index = i
		}
	}
	if index < 0 || index == len(path)-1 {
		return nil
	}
	next := path[index+1]
	if next == m.selfID {
		return nil
	}
	m.mu.Lock()
	msg := copyMessage(m.current)
	msg.Path = append([]string(nil), path...)
	m.mu.Unlock()
	return m.mesh.Send(context.Background(), next, event.TypeClipboard, msg)
}

// Watch detects local clipboard changes made by the user at the active
// device. Text received from a peer already matches current and is skipped.
func (m *Manager) Watch(ctx context.Context, interval time.Duration) {
	if !m.enabled || m.clip == nil {
		return
	}
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			text, err := m.clip.Read()
			if err != nil {
				continue
			}
			m.mu.Lock()
			changed := !m.hasCurrent || text != m.current.Text
			m.mu.Unlock()
			if changed {
				m.SetLocal(text)
			}
		}
	}
}

func copyMessage(msg event.Clipboard) event.Clipboard {
	out := msg
	out.Path = append([]string(nil), msg.Path...)
	return out
}
