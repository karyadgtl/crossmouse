package platform

import (
	"testing"

	"github.com/karyadgtl/crossmouse/internal/event"
)

func TestDedupeDifferentKeysSameLength(t *testing.T) {
	d := NewDedupe()
	original := event.InputEvent{Kind: event.Key, Key: "a", Pressed: true}
	d.Remember(original)
	if !d.IsSelf(original) {
		t.Fatal("matching key was not recognised as self-injected")
	}
	collision := event.InputEvent{Kind: event.Key, Key: "b", Pressed: true}
	if d.IsSelf(collision) {
		t.Fatal("different key of the same length was treated as self-injected")
	}
}

func TestDedupeDifferentButtonsSameLength(t *testing.T) {
	d := NewDedupe()
	original := event.InputEvent{Kind: event.Button, Button: "left", Pressed: true, X: 10, Y: 20}
	d.Remember(original)
	if !d.IsSelf(original) {
		t.Fatal("matching button was not recognised as self-injected")
	}
	collision := event.InputEvent{Kind: event.Button, Button: "right", Pressed: true, X: 10, Y: 20}
	if d.IsSelf(collision) {
		t.Fatal("different button of the same length was treated as self-injected")
	}
}

func TestDedupeKeyAndButtonBoundaries(t *testing.T) {
	d := NewDedupe()
	original := event.InputEvent{Kind: event.Key, Key: "ab", Button: "c", Pressed: true}
	d.Remember(original)
	collision := event.InputEvent{Kind: event.Key, Key: "a", Button: "bc", Pressed: true}
	if d.IsSelf(collision) {
		t.Fatal("different key/button split was treated as self-injected")
	}
}
