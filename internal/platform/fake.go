package platform

import (
	"context"
	"fmt"
	"sync"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

// Fake is an in-memory platform used by controller and mesh tests.
type Fake struct {
	layout       topology.Layout
	mu           sync.Mutex
	position     topology.Point
	out          chan<- event.InputEvent
	injected     []event.InputEvent
	held         map[string]bool
	grabbed      bool
	cursorHidden bool
	clipText     string
	capture      bool
}

func NewFake(layout topology.Layout) *Fake {
	pos := topology.Point{}
	if len(layout.Monitors) > 0 {
		m := layout.Monitors[0]
		pos = topology.Point{X: float64(m.X + m.VisibleWidth()/2), Y: float64(m.Y + m.VisibleHeight()/2)}
	}
	return &Fake{layout: layout, position: pos, held: make(map[string]bool)}
}

func (f *Fake) Name() string { return "fake" }

func (f *Fake) ScreenLayout() (topology.Layout, error) { return f.layout, nil }

func (f *Fake) CursorPosition() (topology.Point, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.position, nil
}

func (f *Fake) SetCursor(p topology.Point) error {
	f.mu.Lock()
	f.position = p
	f.mu.Unlock()
	return nil
}

func (f *Fake) StartCapture(ctx context.Context, out chan<- event.InputEvent) error {
	f.mu.Lock()
	f.out = out
	f.capture = true
	f.mu.Unlock()
	go func() { <-ctx.Done(); f.StopCapture() }()
	return nil
}

func (f *Fake) StopCapture() error {
	f.mu.Lock()
	f.capture = false
	f.mu.Unlock()
	return nil
}

// Emit delivers a local input event to the capture consumer.
func (f *Fake) Emit(e event.InputEvent) error {
	f.mu.Lock()
	out := f.out
	if e.Kind == event.MoveAbsolute || e.Kind == event.MoveRelative {
		if e.Kind == event.MoveAbsolute {
			f.position = topology.Point{X: e.X, Y: e.Y}
		} else {
			f.position.X += e.DX
			f.position.Y += e.DY
		}
	}
	f.mu.Unlock()
	if out == nil {
		return fmt.Errorf("capture is not running")
	}
	out <- e
	return nil
}

// Move is a convenience helper for moving the fake pointer.
func (f *Fake) Move(p topology.Point) error {
	return f.Emit(event.InputEvent{Kind: event.MoveAbsolute, X: p.X, Y: p.Y})
}

func (f *Fake) Inject(e event.InputEvent) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.injected = append(f.injected, e)
	switch e.Kind {
	case event.MoveAbsolute:
		f.position = topology.Point{X: e.X, Y: e.Y}
	case event.MoveRelative:
		f.position.X += e.DX
		f.position.Y += e.DY
	case event.Key:
		if e.Pressed {
			f.held[e.Key] = true
		} else {
			delete(f.held, e.Key)
		}
	}
	return nil
}

func (f *Fake) Injected() []event.InputEvent {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]event.InputEvent(nil), f.injected...)
}

func (f *Fake) HeldKeys() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	keys := make([]string, 0, len(f.held))
	for k := range f.held {
		keys = append(keys, k)
	}
	return keys
}

func (f *Fake) ReleaseAllKeys() error {
	f.mu.Lock()
	f.held = make(map[string]bool)
	f.mu.Unlock()
	return nil
}

func (f *Fake) Grab() error {
	f.mu.Lock()
	f.grabbed = true
	f.mu.Unlock()
	return nil
}

func (f *Fake) Ungrab() error {
	f.mu.Lock()
	f.grabbed = false
	f.mu.Unlock()
	return nil
}

func (f *Fake) Grabbed() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.grabbed
}

func (f *Fake) HideCursor() error {
	f.mu.Lock()
	f.cursorHidden = true
	f.mu.Unlock()
	return nil
}

func (f *Fake) ShowCursor() error {
	f.mu.Lock()
	f.cursorHidden = false
	f.mu.Unlock()
	return nil
}

func (f *Fake) CursorHidden() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cursorHidden
}

func (f *Fake) Capturing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.capture
}

func (f *Fake) Clipboard() Clipboard { return &fakeClipboard{f: f} }

func (f *Fake) Close() error { return f.StopCapture() }

type fakeClipboard struct{ f *Fake }

func (c *fakeClipboard) Read() (string, error) {
	c.f.mu.Lock()
	defer c.f.mu.Unlock()
	return c.f.clipText, nil
}

func (c *fakeClipboard) Write(text string) error {
	c.f.mu.Lock()
	c.f.clipText = text
	c.f.mu.Unlock()
	return nil
}
