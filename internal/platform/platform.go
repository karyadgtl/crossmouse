// Package platform abstracts the OS-specific input, screen and clipboard
// APIs used by the controller.
package platform

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

// Clipboard is plain text only.
type Clipboard interface {
	Read() (string, error)
	Write(string) error
}

// Grabber is optional: X11 and Windows can grab, the Wayland portal cannot.
type Grabber interface {
	Grab() error
	Ungrab() error
}

type CursorVisibility interface {
	HideCursor() error
	ShowCursor() error
}

// Platform is implemented by the X11, Wayland and Windows backends and by
// the in-memory fake used by integration tests.
type Platform interface {
	Name() string
	ScreenLayout() (topology.Layout, error)
	CursorPosition() (topology.Point, error)
	SetCursor(topology.Point) error
	StartCapture(ctx context.Context, out chan<- event.InputEvent) error
	StopCapture() error
	Inject(event.InputEvent) error
	ReleaseAllKeys() error
	Clipboard() Clipboard
	Close() error
}

// UnsupportedCompositorError is returned when a compositor does not provide
// the portals CrossMouse requires.
type UnsupportedCompositorError struct {
	Compositor string
	Detail     string
}

func (e *UnsupportedCompositorError) Error() string {
	if e.Compositor == "" {
		return fmt.Sprintf("unsupported compositor: %s", e.Detail)
	}
	return fmt.Sprintf("unsupported compositor %s: %s", e.Compositor, e.Detail)
}

// Dedupe filters events caused by our own injection. All platforms share it
// so injected motion does not look like fresh physical input.
type Dedupe struct {
	mu     sync.Mutex
	recent map[uint64]time.Time
	window time.Duration
}

func NewDedupe() *Dedupe {
	return &Dedupe{recent: make(map[uint64]time.Time), window: 150 * time.Millisecond}
}

func signature(e event.InputEvent) uint64 {
	var h uint64 = 1469598103934665603
	mix := func(v uint64) {
		h ^= v
		h *= 1099511628211
	}
	if len(e.Kind) > 0 {
		mix(uint64(e.Kind[0]))
	}
	mix(uint64(len(e.Kind)))
	mix(uint64(int64(e.X * 1000)))
	mix(uint64(int64(e.Y * 1000)))
	mix(uint64(int64(e.DX * 1000)))
	mix(uint64(int64(e.DY * 1000)))
	mix(uint64(len(e.Key)))
	for i := 0; i < len(e.Key); i++ {
		mix(uint64(e.Key[i]))
	}
	mix(uint64(len(e.Button)))
	for i := 0; i < len(e.Button); i++ {
		mix(uint64(e.Button[i]))
	}
	if e.Pressed {
		mix(1)
	}
	return h
}

func (d *Dedupe) Remember(e event.InputEvent) {
	if len(e.Kind) == 0 {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	d.recent[signature(e)] = time.Now()
}

func (d *Dedupe) IsSelf(e event.InputEvent) bool {
	if len(e.Kind) == 0 {
		return false
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now()
	for sig, at := range d.recent {
		if now.Sub(at) > d.window {
			delete(d.recent, sig)
		}
	}
	_, ok := d.recent[signature(e)]
	return ok
}

// Filtered wraps a platform and removes self-injected events from capture.
type Filtered struct {
	Platform
	dedupe *Dedupe
}

func NewFiltered(p Platform) *Filtered { return &Filtered{Platform: p, dedupe: NewDedupe()} }

func (f *Filtered) Grab() error {
	if g, ok := f.Platform.(Grabber); ok {
		return g.Grab()
	}
	return nil
}

func (f *Filtered) Ungrab() error {
	if g, ok := f.Platform.(Grabber); ok {
		return g.Ungrab()
	}
	return nil
}

func (f *Filtered) HideCursor() error {
	if v, ok := f.Platform.(CursorVisibility); ok {
		return v.HideCursor()
	}
	return nil
}

func (f *Filtered) ShowCursor() error {
	if v, ok := f.Platform.(CursorVisibility); ok {
		return v.ShowCursor()
	}
	return nil
}

func (f *Filtered) Inject(e event.InputEvent) error {
	if err := f.Platform.Inject(e); err != nil {
		return err
	}
	f.dedupe.Remember(e)
	return nil
}

func (f *Filtered) StartCapture(ctx context.Context, out chan<- event.InputEvent) error {
	in := make(chan event.InputEvent, 64)
	if err := f.Platform.StartCapture(ctx, in); err != nil {
		return err
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case e, ok := <-in:
				if !ok {
					return
				}
				if f.dedupe.IsSelf(e) {
					continue
				}
				select {
				case out <- e:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return nil
}
