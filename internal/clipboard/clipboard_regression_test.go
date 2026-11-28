package clipboard

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/karyadgtl/crossmouse/internal/event"
)

type safeSender struct {
	mu   sync.Mutex
	sent []sentMessage
}

func (s *safeSender) Send(_ context.Context, to string, t event.Type, payload any) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sentMessage{To: to, Type: t, Payload: payload})
	return nil
}

func (s *safeSender) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sent)
}

type safeClipboard struct {
	mu     sync.Mutex
	text   string
	writes int
}

func (c *safeClipboard) Read() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.text, nil
}

func (c *safeClipboard) Write(text string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.text = text
	c.writes++
	return nil
}

func (c *safeClipboard) writeCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.writes
}

func TestHandleConcurrentUpdates(t *testing.T) {
	const peers = 64
	clip := &safeClipboard{}
	m := New("hub", true, clip, &safeSender{})
	var wg sync.WaitGroup
	errs := make(chan error, peers)
	for i := 0; i < peers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			origin := fmt.Sprintf("peer-%d", i)
			errs <- m.Handle(&event.Clipboard{
				Text:   fmt.Sprintf("text-%d", i),
				Origin: origin,
				Path:   []string{origin, "hub"},
				Seq:    uint64(i + 1),
			})
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if got := clip.writeCount(); got != peers {
		t.Fatalf("writes = %d, want %d", got, peers)
	}
}

func TestHandleSuppressesSameTextWrite(t *testing.T) {
	clip := &safeClipboard{}
	m := New("b", true, clip, &safeSender{})
	first := &event.Clipboard{Text: "dup", Origin: "a", Path: []string{"a", "b"}, Seq: 1}
	if err := m.Handle(first); err != nil {
		t.Fatal(err)
	}
	repeat := &event.Clipboard{Text: "dup", Origin: "a", Path: []string{"a", "b"}, Seq: 2}
	if err := m.Handle(repeat); err != nil {
		t.Fatal(err)
	}
	if got := clip.writeCount(); got != 1 {
		t.Fatalf("writes = %d, want 1", got)
	}
	if got := m.Current().Seq; got != 2 {
		t.Fatalf("current seq = %d, want 2", got)
	}
}

func TestHandleSuppressesSameTextForwarding(t *testing.T) {
	sender := &safeSender{}
	m := New("b", true, &safeClipboard{}, sender)
	for _, seq := range []uint64{1, 2} {
		msg := &event.Clipboard{Text: "dup", Origin: "a", Path: []string{"a", "b", "c"}, Seq: seq}
		if err := m.Handle(msg); err != nil {
			t.Fatal(err)
		}
	}
	if got := sender.count(); got != 1 {
		t.Fatalf("forwards = %d, want 1", got)
	}
}

func TestSetLocalSameTextKeepsSequence(t *testing.T) {
	m := New("a", true, &safeClipboard{}, &safeSender{})
	m.SetLocal("same")
	m.SetLocal("same")
	if got := m.Current().Seq; got != 1 {
		t.Fatalf("seq after repeat = %d, want 1", got)
	}
	m.SetLocal("other")
	if got := m.Current().Seq; got != 2 {
		t.Fatalf("seq after change = %d, want 2", got)
	}
}
