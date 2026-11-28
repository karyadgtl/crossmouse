// Package transport implements the CrossMouse v2 wire protocol: framed binary
// messages authenticated with HKDF-SHA256 and AES-256-GCM. It is intentionally
// not compatible with the Python v1 protocol.
package transport

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/karyadgtl/crossmouse/internal/event"
)

const (
	Version      = 2
	HeaderSize   = 62
	MaxPayload   = 8 << 20
	HandshakeTTL = 5 * time.Second
)

var (
	ErrAuthentication = errors.New("message authentication failed")
	ErrSaltChanged    = errors.New("connection salt changed")
	ErrProtocol       = errors.New("protocol violation")
)

var magic = [4]byte{'C', 'M', '2', 0}

var hkdfInfo = []byte("crossmouse-v2/aes-256-gcm")

// DeriveKey implements HKDF-Extract/Expand with SHA-256 from the shared
// secret and the per-connection salt.
func DeriveKey(secret []byte, salt [32]byte) [32]byte {
	extract := hmac.New(sha256.New, salt[:])
	_, _ = extract.Write(secret)
	prk := extract.Sum(nil)
	expand := hmac.New(sha256.New, prk)
	_, _ = expand.Write(hkdfInfo)
	_, _ = expand.Write([]byte{1})
	var key [32]byte
	copy(key[:], expand.Sum(nil)[:32])
	return key
}

// Message is one authenticated frame.
type Message struct {
	Type    event.Type
	Seq     uint64
	Payload any
}

// Conn is a single encrypted TCP connection. Writes are serialised and each
// frame uses a fresh random nonce plus a strictly increasing sequence number.
type Conn struct {
	net.Conn
	secret  []byte
	salt    [32]byte
	key     [32]byte
	saltSet bool
	writeMu sync.Mutex
	readSeq uint64
	seq     atomic.Uint64
}

func newConn(c net.Conn, secret []byte, salt [32]byte, saltSet bool) *Conn {
	secretCopy := append([]byte(nil), secret...)
	conn := &Conn{Conn: c, secret: secretCopy, salt: salt, saltSet: saltSet}
	if saltSet {
		conn.key = DeriveKey(secretCopy, salt)
	}
	return conn
}

func NewSalt() ([32]byte, error) {
	var salt [32]byte
	_, err := rand.Read(salt[:])
	return salt, err
}

// Dial opens an encrypted connection and performs the identity handshake.
func Dial(ctx context.Context, address string, secret []byte, self event.Hello, expectedID string) (*Conn, event.Hello, error) {
	d := net.Dialer{Timeout: HandshakeTTL}
	c, err := d.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, event.Hello{}, err
	}
	return handshake(ctx, c, secret, self, expectedID, true)
}

// Accept performs the identity handshake on an inbound connection.
func Accept(ctx context.Context, c net.Conn, secret []byte, self event.Hello, expectedID string) (*Conn, event.Hello, error) {
	return handshake(ctx, c, secret, self, expectedID, false)
}

func handshake(ctx context.Context, raw net.Conn, secret []byte, self event.Hello, expectedID string, initiator bool) (*Conn, event.Hello, error) {
	if deadline, ok := ctx.Deadline(); ok {
		_ = raw.SetDeadline(deadline)
	} else {
		_ = raw.SetDeadline(time.Now().Add(HandshakeTTL))
	}
	defer func() { _ = raw.SetDeadline(time.Time{}) }()

	var salt [32]byte
	if initiator {
		var err error
		salt, err = NewSalt()
		if err != nil {
			_ = raw.Close()
			return nil, event.Hello{}, err
		}
	}
	conn := newConn(raw, secret, salt, initiator)
	if initiator {
		if err := conn.Send(event.TypeHello, self); err != nil {
			_ = conn.Close()
			return nil, event.Hello{}, err
		}
	}
	msg, err := conn.Read()
	if err != nil {
		_ = conn.Close()
		return nil, event.Hello{}, err
	}
	if msg.Type != event.TypeHello {
		_ = conn.Close()
		return nil, event.Hello{}, fmt.Errorf("%w: first message is %s, want HELLO", ErrProtocol, msg.Type)
	}
	peer, ok := msg.Payload.(*event.Hello)
	if !ok || peer.DeviceID == "" {
		_ = conn.Close()
		return nil, event.Hello{}, fmt.Errorf("%w: invalid HELLO", ErrProtocol)
	}
	if expectedID != "" && peer.DeviceID != expectedID {
		_ = conn.Close()
		return nil, event.Hello{}, fmt.Errorf("%w: peer identified as %s, want %s", ErrProtocol, peer.DeviceID, expectedID)
	}
	if peer.DeviceID == self.DeviceID {
		_ = conn.Close()
		return nil, event.Hello{}, fmt.Errorf("%w: peer has the same device ID %s", ErrProtocol, self.DeviceID)
	}
	if !initiator {
		if err := conn.Send(event.TypeHello, self); err != nil {
			_ = conn.Close()
			return nil, event.Hello{}, err
		}
	}
	return conn, *peer, nil
}

// Send encrypts one typed message.
func (c *Conn) Send(t event.Type, payload any) error {
	if !t.Valid() {
		return fmt.Errorf("invalid message type %d", uint8(t))
	}
	data, err := event.Encode(t, payload)
	if err != nil {
		return err
	}
	if len(data) > MaxPayload {
		return fmt.Errorf("payload too large: %d bytes", len(data))
	}
	block, err := aes.NewCipher(c.key[:])
	if err != nil {
		return err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return err
	}

	header := make([]byte, HeaderSize)
	copy(header[0:4], magic[:])
	header[4] = Version
	header[5] = uint8(t)
	binary.BigEndian.PutUint64(header[6:14], c.seq.Add(1))
	binary.BigEndian.PutUint32(header[14:18], uint32(len(data)))
	copy(header[18:50], c.salt[:])
	if _, err := rand.Read(header[50:62]); err != nil {
		return err
	}
	sealed := gcm.Seal(nil, header[50:62], data, header)

	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	if _, err := c.Conn.Write(header); err != nil {
		return err
	}
	_, err = c.Conn.Write(sealed)
	return err
}

// Read decrypts one typed message.
func (c *Conn) Read() (Message, error) {
	header := make([]byte, HeaderSize)
	if _, err := io.ReadFull(c.Conn, header); err != nil {
		return Message{}, err
	}
	if !equalBytes(header[0:4], magic[:]) {
		return Message{}, fmt.Errorf("%w: bad magic", ErrProtocol)
	}
	if header[4] != Version {
		return Message{}, fmt.Errorf("%w: version %d, want %d", ErrProtocol, header[4], Version)
	}
	t := event.Type(header[5])
	if !t.Valid() {
		return Message{}, fmt.Errorf("%w: unknown type %d", ErrProtocol, uint8(t))
	}
	seq := binary.BigEndian.Uint64(header[6:14])
	n := binary.BigEndian.Uint32(header[14:18])
	if n == 0 || n > MaxPayload {
		return Message{}, fmt.Errorf("%w: payload length %d", ErrProtocol, n)
	}
	var salt [32]byte
	copy(salt[:], header[18:50])
	key := c.key
	firstFrame := !c.saltSet
	if firstFrame {
		key = DeriveKey(c.secret, salt)
	} else if salt != c.salt {
		return Message{}, ErrSaltChanged
	}
	if seq <= c.readSeq {
		return Message{}, fmt.Errorf("%w: sequence %d after %d", ErrProtocol, seq, c.readSeq)
	}

	sealed := make([]byte, int(n)+16)
	if _, err := io.ReadFull(c.Conn, sealed); err != nil {
		return Message{}, err
	}
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return Message{}, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return Message{}, err
	}
	data, err := gcm.Open(nil, header[50:62], sealed, header)
	if err != nil {
		return Message{}, fmt.Errorf("%w: %v", ErrAuthentication, err)
	}
	if firstFrame {
		c.salt = salt
		c.key = key
		c.saltSet = true
	}
	c.readSeq = seq
	payload, err := event.Decode(t, data)
	if err != nil {
		return Message{}, err
	}
	return Message{Type: t, Seq: seq, Payload: payload}, nil
}

func (c *Conn) SetReadDeadline(t time.Time) error { return c.Conn.SetReadDeadline(t) }

func equalBytes(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	var v byte
	for i := range a {
		v |= a[i] ^ b[i]
	}
	return v == 0
}
