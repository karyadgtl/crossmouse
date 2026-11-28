package transport

import (
	"encoding/binary"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

func TestForgedPreAuthFrameDoesNotPoisonState(t *testing.T) {
	secret := []byte("shared-secret-at-least-16")
	goodSalt, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	forgedSalt, err := NewSalt()
	if err != nil {
		t.Fatal(err)
	}
	for forgedSalt == goodSalt {
		forgedSalt, err = NewSalt()
		if err != nil {
			t.Fatal(err)
		}
	}

	client, server := net.Pipe()
	defer client.Close()
	defer server.Close()
	receiver := newConn(server, secret, [32]byte{}, false)
	_ = receiver.SetReadDeadline(time.Now().Add(5 * time.Second))

	forged := make([]byte, HeaderSize+1+16)
	copy(forged[0:4], magic[:])
	forged[4] = Version
	forged[5] = uint8(event.TypeInput)
	binary.BigEndian.PutUint64(forged[6:14], 99)
	binary.BigEndian.PutUint32(forged[14:18], 1)
	copy(forged[18:50], forgedSalt[:])
	writeErr := make(chan error, 1)
	go func() {
		_, err := client.Write(forged)
		writeErr <- err
	}()
	if _, err := receiver.Read(); !errors.Is(err, ErrAuthentication) {
		t.Fatalf("forged frame error = %v, want %v", err, ErrAuthentication)
	}
	if err := <-writeErr; err != nil {
		t.Fatal(err)
	}
	if receiver.saltSet || receiver.salt != [32]byte{} || receiver.key != [32]byte{} || receiver.readSeq != 0 {
		t.Fatalf("forged frame changed state: saltSet=%v salt=%x key=%x readSeq=%d",
			receiver.saltSet, receiver.salt, receiver.key, receiver.readSeq)
	}

	sender := newConn(client, secret, goodSalt, true)
	want := event.Input{Token: "token", Events: []event.InputEvent{{Kind: event.Key, Key: "a", Pressed: true}}}
	sendErr := make(chan error, 1)
	go func() { sendErr <- sender.Send(event.TypeInput, want) }()

	msg, err := receiver.Read()
	if err != nil {
		t.Fatalf("valid frame rejected after forged frame: %v", err)
	}
	if msg.Seq != 1 {
		t.Fatalf("sequence = %d, want 1", msg.Seq)
	}
	got, ok := msg.Payload.(*event.Input)
	if !ok || got.Token != want.Token || len(got.Events) != 1 || got.Events[0].Key != "a" {
		t.Fatalf("unexpected payload %+v", msg.Payload)
	}
	if err := <-sendErr; err != nil {
		t.Fatal(err)
	}
	wantKey := DeriveKey(secret, goodSalt)
	if !receiver.saltSet || receiver.salt != goodSalt || receiver.key != wantKey || receiver.readSeq != 1 {
		t.Fatalf("valid frame state: saltSet=%v salt=%x key=%x readSeq=%d",
			receiver.saltSet, receiver.salt, receiver.key, receiver.readSeq)
	}
}
