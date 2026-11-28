package transport

import (
	"bytes"
	"context"
	"net"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

func TestEncryptedRoundTripAndWrongSecret(t *testing.T) {
	secret := []byte("shared-secret-at-least-16")
	salt, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	sender := newConn(left, secret, salt, true)
	receiver := newConn(right, secret, salt, true)
	want := event.Input{Token: "token", Events: []event.InputEvent{{Kind: event.Key, Key: "a", Pressed: true}}}
	sendErr := make(chan error, 1)
	go func() { sendErr <- sender.Send(event.TypeInput, want) }()
	_ = receiver.SetReadDeadline(time.Now().Add(2 * time.Second))
	msg, err := receiver.Read()
	if err != nil {
		t.Fatal(err)
	}
	got, ok := msg.Payload.(*event.Input)
	if !ok || got.Token != "token" || len(got.Events) != 1 || got.Events[0].Key != "a" {
		t.Fatalf("unexpected payload %+v", msg.Payload)
	}
	if msg.Seq != 1 {
		t.Fatalf("sequence = %d, want 1", msg.Seq)
	}
	if err := <-sendErr; err != nil {
		t.Fatal(err)
	}

	badLeft, badRight := net.Pipe()
	defer badLeft.Close()
	defer badRight.Close()
	badSender := newConn(badLeft, []byte("another-secret-at-least-16"), salt, true)
	badReceiver := newConn(badRight, secret, salt, true)
	go func() { _ = badSender.Send(event.TypeInput, want) }()
	_ = badReceiver.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := badReceiver.Read(); err == nil {
		t.Fatal("message from a different secret was accepted")
	}
}

func TestDeriveKeyIsSaltSpecific(t *testing.T) {
	secret := []byte("shared-secret-at-least-16")
	var salt [32]byte
	copy(salt[:], bytes.Repeat([]byte{1}, 32))
	key := DeriveKey(secret, salt)
	salt[0] = 2
	other := DeriveKey(secret, salt)
	if bytes.Equal(key[:], other[:]) {
		t.Fatal("different salts produced the same key")
	}
}

func TestHandshakeRejectsWrongID(t *testing.T) {
	secret := []byte("shared-secret-at-least-16")
	left, right := net.Pipe()
	defer left.Close()
	defer right.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	go func() {
		_, _, _ = handshake(ctx, right, secret, event.Hello{DeviceID: "b", ListenPort: 1}, "a", false)
	}()
	_, _, err := handshake(ctx, left, secret, event.Hello{DeviceID: "a", ListenPort: 1}, "c", true)
	if err == nil {
		t.Fatal("wrong expected device ID was accepted")
	}
}
