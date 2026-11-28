package clipboard

import (
	"context"
	"testing"

	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
)

type sentMessage struct {
	To      string
	Type    event.Type
	Payload any
}

type captureSender struct{ sent []sentMessage }

func (s *captureSender) Send(_ context.Context, to string, t event.Type, payload any) error {
	s.sent = append(s.sent, sentMessage{To: to, Type: t, Payload: payload})
	return nil
}

type memoryClipboard struct{ text string }

func (c *memoryClipboard) Read() (string, error) { return c.text, nil }
func (c *memoryClipboard) Write(text string) error {
	c.text = text
	return nil
}

func TestPropagateOnlySendsToNextHop(t *testing.T) {
	sender := &captureSender{}
	m := New("a", true, &memoryClipboard{}, sender)
	m.SetLocal("secret text")
	if err := m.Propagate([]string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if len(sender.sent) != 1 || sender.sent[0].To != "b" || sender.sent[0].Type != event.TypeClipboard {
		t.Fatalf("unexpected sends %+v", sender.sent)
	}
}

func TestHandleForwardsAndWritesOnlyAtLastHop(t *testing.T) {
	middleSender := &captureSender{}
	middleClip := &memoryClipboard{}
	middle := New("b", true, middleClip, middleSender)
	message := &event.Clipboard{Text: "hello", Origin: "a", Path: []string{"a", "b", "c"}, Seq: 1}
	if err := middle.Handle(message); err != nil {
		t.Fatal(err)
	}
	if middleClip.text != "" {
		t.Fatal("middle hop wrote clipboard text")
	}
	if len(middleSender.sent) != 1 || middleSender.sent[0].To != "c" {
		t.Fatalf("middle hop did not forward to c: %+v", middleSender.sent)
	}

	endClip := &memoryClipboard{}
	end := New("c", true, endClip, &captureSender{})
	if err := end.Handle(message); err != nil {
		t.Fatal(err)
	}
	if endClip.text != "hello" {
		t.Fatalf("last hop clipboard = %q, want hello", endClip.text)
	}
}

var _ platform.Clipboard = (*memoryClipboard)(nil)
