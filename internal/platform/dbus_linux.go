//go:build linux

package platform

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"math"
	"net"
	"os"
	"os/user"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	dbusMethodCall  byte = 1
	dbusMethodReply byte = 2
	dbusError       byte = 3
	dbusSignal      byte = 4
)

type dbusMessage struct {
	Type        byte
	Flags       byte
	Serial      uint32
	ReplySerial uint32
	Path        string
	Interface   string
	Member      string
	Sender      string
	Destination string
	ErrorName   string
	Signature   string
	Body        []byte
	FDs         []int
}

type dbusConn struct {
	conn    *net.UnixConn
	writeMu sync.Mutex
	recvMu  sync.Mutex
	serial  uint32
	mu      sync.Mutex
	pending map[uint32]chan *dbusMessage
	signals []*dbusMessage
}

func newDBusConnection() (*dbusConn, error) {
	address := os.Getenv("DBUS_SESSION_BUS_ADDRESS")
	if address == "" {
		uid := os.Getuid()
		address = fmt.Sprintf("unix:path=/run/user/%d/bus", uid)
	}
	var network, addr string
	switch {
	case strings.HasPrefix(address, "unix:path="):
		network, addr = "unix", strings.TrimPrefix(address, "unix:path=")
	case strings.HasPrefix(address, "unix:abstract="):
		network, addr = "unix", "@"+strings.TrimPrefix(address, "unix:abstract=")
	case strings.HasPrefix(address, "unix:"):
		network, addr = "unix", strings.TrimPrefix(address, "unix:")
	default:
		return nil, fmt.Errorf("unsupported D-Bus address %q", address)
	}
	if i := strings.IndexByte(addr, ','); i >= 0 {
		addr = addr[:i]
	}
	conn, err := net.Dial(network, addr)
	if err != nil {
		return nil, fmt.Errorf("connect D-Bus: %w", err)
	}
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, fmt.Errorf("D-Bus connection is not a unix socket")
	}
	uid := strconv.Itoa(os.Getuid())
	if _, err := unixConn.Write([]byte("AUTH EXTERNAL " + hex.EncodeToString([]byte(uid)) + "\r\n")); err != nil {
		_ = unixConn.Close()
		return nil, err
	}
	buf := make([]byte, 1)
	var line []byte
	for {
		if _, err := unixConn.Read(buf); err != nil {
			_ = unixConn.Close()
			return nil, err
		}
		line = append(line, buf[0])
		if buf[0] == '\n' || len(line) > 4096 {
			break
		}
	}
	if !strings.HasPrefix(string(line), "OK") {
		_ = unixConn.Close()
		return nil, fmt.Errorf("D-Bus auth failed: %s", strings.TrimSpace(string(line)))
	}
	if _, err := unixConn.Write([]byte("BEGIN\r\n")); err != nil {
		_ = unixConn.Close()
		return nil, err
	}
	c := &dbusConn{conn: unixConn, pending: make(map[uint32]chan *dbusMessage)}
	return c, nil
}

func (c *dbusConn) Close() error { return c.conn.Close() }

func (c *dbusConn) nextSerial() uint32 {
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	c.serial++
	return c.serial
}

func (c *dbusConn) Call(ctx context.Context, destination, path, iface, member, signature string, body []byte, fds []int) (*dbusMessage, error) {
	serial := c.nextSerial()
	ch := make(chan *dbusMessage, 1)
	c.mu.Lock()
	c.pending[serial] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, serial)
		c.mu.Unlock()
	}()
	packet := marshalDBusCall(serial, destination, path, iface, member, signature, body, fds)
	c.writeMu.Lock()
	_, err := c.conn.Write(packet)
	c.writeMu.Unlock()
	if err != nil {
		return nil, err
	}
	for {
		msg, err := c.recv(ctx)
		if err != nil {
			return nil, err
		}
		if msg.ReplySerial == serial && (msg.Type == dbusMethodReply || msg.Type == dbusError) {
			if msg.Type == dbusError {
				return msg, fmt.Errorf("%s: %s", msg.ErrorName, msg.Signature)
			}
			return msg, nil
		}
		c.queueSignal(msg)
	}
}

func (c *dbusConn) queueSignal(msg *dbusMessage) {
	if msg.Type != dbusSignal {
		return
	}
	c.mu.Lock()
	c.signals = append(c.signals, msg)
	c.mu.Unlock()
}

func (c *dbusConn) WaitSignal(ctx context.Context, iface, member, path string) (*dbusMessage, error) {
	for {
		c.mu.Lock()
		var remaining []*dbusMessage
		var found *dbusMessage
		for _, msg := range c.signals {
			if msg.Interface == iface && msg.Member == member && (path == "" || msg.Path == path) && found == nil {
				found = msg
			} else {
				remaining = append(remaining, msg)
			}
		}
		c.signals = remaining
		c.mu.Unlock()
		if found != nil {
			return found, nil
		}
		msg, err := c.recv(ctx)
		if err != nil {
			return nil, err
		}
		c.queueSignal(msg)
	}
}

func (c *dbusConn) recv(ctx context.Context) (*dbusMessage, error) {
	c.recvMu.Lock()
	defer c.recvMu.Unlock()
	if deadline, ok := ctx.Deadline(); ok {
		_ = c.conn.SetReadDeadline(deadline)
	} else {
		_ = c.conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	}
	defer func() { _ = c.conn.SetReadDeadline(time.Time{}) }()

	fixed := make([]byte, 12)
	oob := make([]byte, 4096)
	n, oobn, _, _, err := c.conn.ReadMsgUnix(fixed, oob)
	if err != nil {
		return nil, err
	}
	if n != len(fixed) {
		return nil, fmt.Errorf("short D-Bus header")
	}
	var ancillaryFDs []int
	if oobn > 0 {
		messages, err := syscall.ParseSocketControlMessage(oob[:oobn])
		if err != nil {
			return nil, err
		}
		for _, message := range messages {
			fds, err := syscall.ParseUnixRights(&message)
			if err != nil {
				continue
			}
			ancillaryFDs = append(ancillaryFDs, fds...)
		}
	}
	if fixed[0] != 'l' {
		return nil, fmt.Errorf("unsupported D-Bus byte order %q", fixed[0])
	}
	bodyLen := binary.LittleEndian.Uint32(fixed[4:8])
	headerLen := binary.LittleEndian.Uint32(fixed[8:12])
	packet := make([]byte, 12+int(headerLen)+int(bodyLen))
	copy(packet, fixed)
	if err := readFullAt(c.conn, packet[12:]); err != nil {
		return nil, err
	}
	msg := &dbusMessage{
		Type:   packet[1],
		Flags:  packet[2],
		Serial: binary.LittleEndian.Uint32(packet[3:7]),
		Body:   packet[12+int(headerLen):],
	}
	fields, err := parseDBusHeader(packet[12 : 12+int(headerLen)])
	if err != nil {
		return nil, err
	}
	msg.Path = fields[1].(string)
	if v, ok := fields[2].(string); ok {
		msg.Interface = v
	}
	if v, ok := fields[3].(string); ok {
		msg.Member = v
	}
	if v, ok := fields[4].(string); ok {
		msg.ErrorName = v
	}
	if v, ok := fields[5].(string); ok {
		msg.Destination = v
	}
	if v, ok := fields[6].(string); ok {
		msg.Sender = v
	}
	if v, ok := fields[7].(string); ok {
		msg.Signature = v
	}
	if v, ok := fields[8].([]uint32); ok {
		for _, index := range v {
			if int(index) < len(ancillaryFDs) {
				msg.FDs = append(msg.FDs, ancillaryFDs[index])
			}
		}
	}
	if v, ok := fields[9].(uint32); ok {
		msg.ReplySerial = v
	}
	return msg, nil
}

func readFullAt(conn *net.UnixConn, buf []byte) error {
	read := 0
	for read < len(buf) {
		n, err := conn.Read(buf[read:])
		if err != nil {
			return err
		}
		read += n
	}
	return nil
}

func dbusAlign(buf []byte, alignment int) []byte {
	for len(buf)%alignment != 0 {
		buf = append(buf, 0)
	}
	return buf
}

type dbusEntry struct {
	Key   string
	Sig   string
	Value []byte
}

func marshalDBusVariant(sig string, value []byte) []byte {
	out := marshalDBusSignature(sig)
	out = dbusAlign(out, dbusValueAlignment(sig))
	return append(out, value...)
}

func marshalDBusDict(entries []dbusEntry) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(entries)))
	for _, entry := range entries {
		out = dbusAlign(out, 8)
		out = append(out, marshalDBusString(entry.Key)...)
		out = append(out, marshalDBusVariant(entry.Sig, entry.Value)...)
	}
	return out
}

func marshalDBusStringArray(values []string) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(values)))
	for _, value := range values {
		out = append(out, marshalDBusString(value)...)
	}
	return out
}

func marshalDBusUint32Array(values []uint32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(values)))
	for _, value := range values {
		out = append(out, marshalDBusUint32(value)...)
	}
	return out
}

func marshalDBusDouble(value float64) []byte {
	out := make([]byte, 8)
	binary.LittleEndian.PutUint64(out, math.Float64bits(value))
	return out
}

func marshalDBusBool(value bool) []byte {
	if value {
		return marshalDBusUint32(1)
	}
	return marshalDBusUint32(0)
}

func marshalDBusInt32(v int32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, uint32(v))
	return out
}

func marshalDBusBarrier(position [4]int32, id uint32) []byte {
	entries := []dbusEntry{
		{Key: "barrier_id", Sig: "u", Value: marshalDBusUint32(id)},
		{Key: "position", Sig: "(iiii)", Value: append(append(append(append([]byte{}, marshalDBusInt32(position[0])...), marshalDBusInt32(position[1])...), marshalDBusInt32(position[2])...), marshalDBusInt32(position[3])...)},
	}
	return marshalDBusDict(entries)
}

func marshalDBusBarrierArray(positions [][4]int32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out[:4], uint32(len(positions)))
	for i, position := range positions {
		out = dbusAlign(out, 8)
		out = append(out, marshalDBusBarrier(position, uint32(i+1))...)
	}
	return out
}

func marshalDBusString(s string) []byte {
	out := make([]byte, 4+len(s)+1)
	binary.LittleEndian.PutUint32(out, uint32(len(s)))
	copy(out[4:], s)
	return dbusAlign(out, 4)
}

func marshalDBusSignature(s string) []byte {
	out := make([]byte, 2+len(s)+1)
	out[0] = byte(len(s))
	copy(out[1:], s)
	return out
}

func marshalDBusUint32(v uint32) []byte {
	out := make([]byte, 4)
	binary.LittleEndian.PutUint32(out, v)
	return out
}

func dbusValueAlignment(sig string) int {
	if sig == "" {
		return 1
	}
	switch sig[0] {
	case 'u', 'i', 'f', 'h':
		return 4
	case 't', 'q', 'd':
		return 8
	default:
		return 1
	}
}

func appendDBusField(fields []byte, code byte, sig string, value []byte) []byte {
	for (12+len(fields))%8 != 0 {
		fields = append(fields, 0)
	}
	fields = append(fields, code)
	fields = append(fields, marshalDBusSignature(sig)...)
	for (12+len(fields))%dbusValueAlignment(sig) != 0 {
		fields = append(fields, 0)
	}
	return append(fields, value...)
}

func marshalDBusCall(serial uint32, destination, path, iface, member, signature string, body []byte, fds []int) []byte {
	fixed := make([]byte, 12)
	fixed[0] = 'l'
	fixed[1] = dbusMethodCall
	binary.LittleEndian.PutUint32(fixed[3:7], serial)

	fields := make([]byte, 4)
	fields = appendDBusField(fields, 1, "o", marshalDBusString(path))
	fields = appendDBusField(fields, 2, "s", marshalDBusString(iface))
	fields = appendDBusField(fields, 3, "s", marshalDBusString(member))
	if destination != "" {
		fields = appendDBusField(fields, 6, "s", marshalDBusString(destination))
	}
	if signature != "" {
		fields = appendDBusField(fields, 7, "g", marshalDBusSignature(signature))
	}
	if len(fds) > 0 {
		fdField := make([]byte, 4)
		binary.LittleEndian.PutUint32(fdField, uint32(len(fds)))
		for _, fd := range fds {
			fdField = dbusAlign(fdField, 4)
			fdField = append(fdField, marshalDBusUint32(uint32(fd))...)
		}
		fields = appendDBusField(fields, 8, "au", fdField)
	}
	fields = appendDBusField(fields, 10, "u", marshalDBusUint32(0))
	binary.LittleEndian.PutUint32(fields[0:4], uint32(len(fields)-4))

	body = dbusAlign(body, 8)
	binary.LittleEndian.PutUint32(fixed[4:8], uint32(len(body)))
	binary.LittleEndian.PutUint32(fixed[8:12], uint32(len(fields)))
	packet := append(fixed, fields...)
	packet = append(packet, body...)
	return packet
}

func parseDBusHeader(data []byte) (map[int]any, error) {
	fields := map[int]any{}
	if len(data) < 4 {
		return nil, fmt.Errorf("short D-Bus header")
	}
	length := int(binary.LittleEndian.Uint32(data[:4]))
	start := 4
	for start < len(data) && (start%8) != 0 {
		start++
	}
	end := start + length
	if end > len(data) {
		return nil, fmt.Errorf("short D-Bus header fields")
	}
	for pos := start; pos+2 <= end; {
		pos += (8 - (12+pos)%8) % 8
		if pos >= end {
			break
		}
		code := data[pos]
		pos++
		sigLen := int(data[pos])
		pos++
		if pos+sigLen+1 > end {
			return nil, fmt.Errorf("short D-Bus variant signature")
		}
		sig := string(data[pos : pos+sigLen])
		pos += sigLen + 1
		alignment := dbusValueAlignment(sig)
		pos += (alignment - (12+pos)%alignment) % alignment
		value, next, err := decodeDBusValue(data, pos, sig)
		if err != nil {
			return nil, err
		}
		fields[int(code)] = value
		pos = next
	}
	return fields, nil
}

func decodeDBusValue(data []byte, pos int, sig string) (any, int, error) {
	switch sig {
	case "s", "o", "g":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus string")
		}
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		if sig == "g" {
			if pos < 1 {
				return nil, pos, fmt.Errorf("short D-Bus signature")
			}
			l := int(data[pos-1])
			if pos+l > len(data) {
				return nil, pos, fmt.Errorf("short D-Bus signature")
			}
			s := string(data[pos : pos+l])
			return s, pos + l, nil
		}
		if pos+n+1 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus string body")
		}
		next := pos + n + 1
		return string(data[pos : pos+n]), next + (4-next%4)%4, nil
	case "u", "h":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus uint32")
		}
		v := binary.LittleEndian.Uint32(data[pos : pos+4])
		return v, pos + 4, nil
	case "i":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus int32")
		}
		return int32(binary.LittleEndian.Uint32(data[pos : pos+4])), pos + 4, nil
	case "b":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus bool")
		}
		return binary.LittleEndian.Uint32(data[pos:pos+4]) != 0, pos + 4, nil
	case "au":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus uint32 array")
		}
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		out := make([]uint32, 0, n)
		for i := 0; i < n; i++ {
			pos += (4 - pos%4) % 4
			if pos+4 > len(data) {
				break
			}
			out = append(out, binary.LittleEndian.Uint32(data[pos:pos+4]))
			pos += 4
		}
		return out, pos, nil
	case "as":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus string array")
		}
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		out := make([]string, 0, n)
		for i := 0; i < n; i++ {
			pos += (4 - pos%4) % 4
			value, next, err := decodeDBusValue(data, pos, "s")
			if err != nil {
				return nil, pos, err
			}
			out = append(out, value.(string))
			pos = next
		}
		return out, pos, nil
	case "(dd)":
		if pos+16 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus double pair")
		}
		return []float64{
			math.Float64frombits(binary.LittleEndian.Uint64(data[pos : pos+8])),
			math.Float64frombits(binary.LittleEndian.Uint64(data[pos+8 : pos+16])),
		}, pos + 16, nil
	case "a(uuii)":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus zone array")
		}
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		pos += (8 - pos%8) % 8
		out := make([][4]uint32, 0, n)
		for i := 0; i < n; i++ {
			pos += (8 - pos%8) % 8
			if pos+16 > len(data) {
				break
			}
			var zone [4]uint32
			for j := 0; j < 4; j++ {
				zone[j] = binary.LittleEndian.Uint32(data[pos+j*4 : pos+j*4+4])
			}
			out = append(out, zone)
			pos += 16
		}
		return out, pos, nil
	case "v":
		if pos >= len(data) {
			return nil, pos, fmt.Errorf("short D-Bus variant")
		}
		n := int(data[pos])
		pos++
		if pos+n+1 > len(data) {
			return nil, pos, fmt.Errorf("short variant signature")
		}
		sig := string(data[pos : pos+n])
		pos += n + 1
		pos += (dbusValueAlignment(sig) - pos%dbusValueAlignment(sig)) % dbusValueAlignment(sig)
		return decodeDBusValue(data, pos, sig)
	case "a{sv}":
		if pos+4 > len(data) {
			return nil, pos, fmt.Errorf("short D-Bus dict")
		}
		n := int(binary.LittleEndian.Uint32(data[pos : pos+4]))
		pos += 4
		pos += (8 - pos%8) % 8
		out := map[string]any{}
		for i := 0; i < n; i++ {
			pos += (8 - pos%8) % 8
			key, next, err := decodeDBusValue(data, pos, "s")
			if err != nil {
				return nil, pos, err
			}
			pos = next
			value, next, err := decodeDBusValue(data, pos, "v")
			if err != nil {
				return nil, pos, err
			}
			out[key.(string)] = value
			pos = next
		}
		return out, pos, nil
	default:
		return nil, pos, fmt.Errorf("unsupported D-Bus signature %q", sig)
	}
}

func dbusEmptyDict() []byte {
	out := make([]byte, 8)
	binary.LittleEndian.PutUint32(out[:4], 0)
	return out
}

func currentUserName() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return "crossmouse"
}
