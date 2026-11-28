// Package discovery implements DNS-SD service discovery for _crossmouse._tcp
// using multicast DNS. It has no third-party dependencies.
package discovery

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	ServiceName = "_crossmouse._tcp.local."
	mdnsGroup   = "224.0.0.251"
	mdnsPort    = 5353
	recordTTL   = 120 * time.Second
	queryEvery  = 5 * time.Second
	sweepEvery  = time.Second
	staleAfter  = 8 * time.Second
)

const (
	typeA   uint16 = 1
	typePTR uint16 = 12
	typeTXT uint16 = 16
	typeSRV uint16 = 33
)

// Service describes what this device advertises.
type Service struct {
	DeviceID      string
	Port          int
	LayoutVersion uint64
}

// Peer is one discovered device. Lost is set when its records expire.
type Peer struct {
	DeviceID      string
	Addr          string
	Port          int
	LayoutVersion uint64
	Lost          bool
}

// Discovery is the interface used by the session layer, so tests can supply
// a deterministic peer source instead of real multicast.
type Discovery interface {
	Start(ctx context.Context) error
	Peers() <-chan Peer
	Close() error
}

// Record is the subset of DNS resource records CrossMouse uses.
type Record struct {
	Name   string
	Type   uint16
	TTL    time.Duration
	PTR    string
	TXT    []string
	Port   uint16
	Target string
	IP     net.IP
}

// MDNS is a DNS-SD broadcaster and browser.
type MDNS struct {
	service   Service
	iface     *net.Interface
	conn      *net.UDPConn
	peers     chan Peer
	mu        sync.Mutex
	cache     map[string]cacheEntry
	closed    bool
	closeOnce sync.Once
	stop      chan struct{}
}

type cacheEntry struct {
	peer    Peer
	expires time.Time
}

func New(service Service) (*MDNS, error) {
	return NewWithInterface(service, nil)
}

// NewWithInterface allows tests to bind multicast to a specific interface.
func NewWithInterface(service Service, iface *net.Interface) (*MDNS, error) {
	if strings.TrimSpace(service.DeviceID) == "" {
		return nil, fmt.Errorf("device id is required for discovery")
	}
	if service.Port < 1 || service.Port > 65535 {
		return nil, fmt.Errorf("invalid discovery port %d", service.Port)
	}
	return &MDNS{
		service: service,
		iface:   iface,
		peers:   make(chan Peer, 64),
		cache:   make(map[string]cacheEntry),
		stop:    make(chan struct{}),
	}, nil
}

func (m *MDNS) Peers() <-chan Peer { return m.peers }

func (m *MDNS) Snapshot() []Peer {
	m.mu.Lock()
	peers := make([]Peer, 0, len(m.cache))
	for _, entry := range m.cache {
		if !entry.peer.Lost {
			peers = append(peers, entry.peer)
		}
	}
	m.mu.Unlock()
	sort.Slice(peers, func(i, j int) bool { return peers[i].DeviceID < peers[j].DeviceID })
	return peers
}

func (m *MDNS) Start(ctx context.Context) error {
	addr := &net.UDPAddr{IP: net.ParseIP(mdnsGroup), Port: mdnsPort}
	conn, err := net.ListenMulticastUDP("udp4", m.iface, addr)
	if err != nil {
		return fmt.Errorf("listen mDNS: %w", err)
	}
	m.mu.Lock()
	m.conn = conn
	m.mu.Unlock()

	go m.readLoop(conn)
	go m.queryLoop(ctx, conn)
	go m.sweepLoop()
	return nil
}

func (m *MDNS) Close() error {
	var err error
	m.closeOnce.Do(func() {
		close(m.stop)
		m.mu.Lock()
		conn := m.conn
		m.closed = true
		m.mu.Unlock()
		if conn != nil {
			err = conn.Close()
		}
	})
	return err
}

func (m *MDNS) instanceName() string {
	return m.service.DeviceID + "." + ServiceName
}

func (m *MDNS) hostName() string {
	return "cm-" + strings.ReplaceAll(m.service.DeviceID, "cm-", "") + ".local."
}

func (m *MDNS) queryLoop(ctx context.Context, conn *net.UDPConn) {
	send := func() {
		packet := BuildPTRQuery(ServiceName)
		addr := &net.UDPAddr{IP: net.ParseIP(mdnsGroup), Port: mdnsPort}
		_, _ = conn.WriteToUDP(packet, addr)
	}
	send()
	ticker := time.NewTicker(queryEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.stop:
			return
		case <-ticker.C:
			send()
		}
	}
}

func (m *MDNS) sweepLoop() {
	ticker := time.NewTicker(sweepEvery)
	defer ticker.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-ticker.C:
			now := time.Now()
			m.mu.Lock()
			var lost []Peer
			for key, entry := range m.cache {
				if now.After(entry.expires) {
					delete(m.cache, key)
					if !entry.peer.Lost {
						entry.peer.Lost = true
						lost = append(lost, entry.peer)
					}
				}
			}
			m.mu.Unlock()
			for _, p := range lost {
				m.emit(p)
			}
		}
	}
}

func (m *MDNS) emit(p Peer) {
	select {
	case m.peers <- p:
	case <-m.stop:
	default:
	}
}

func (m *MDNS) readLoop(conn *net.UDPConn) {
	buf := make([]byte, 9000)
	for {
		n, from, err := conn.ReadFromUDP(buf)
		if err != nil {
			select {
			case <-m.stop:
				return
			default:
				continue
			}
		}
		packet := append([]byte(nil), buf[:n]...)
		m.handlePacket(packet, from)
	}
}

// handlePacket answers queries for our service and records discovered peers.
func (m *MDNS) handlePacket(packet []byte, from *net.UDPAddr) {
	msg, err := ParseMessage(packet)
	if err != nil {
		return
	}
	for _, q := range msg.Questions {
		if strings.EqualFold(q.Name, ServiceName) && q.Type == typePTR {
			response := m.buildResponse()
			m.mu.Lock()
			conn := m.conn
			m.mu.Unlock()
			if conn != nil {
				_, _ = conn.WriteToUDP(response, &net.UDPAddr{IP: from.IP, Port: from.Port})
			}
		}
	}
	for _, rec := range msg.Records {
		if !strings.HasSuffix(strings.ToLower(rec.Name), strings.ToLower(ServiceName)) {
			continue
		}
		m.applyRecord(rec, from)
	}
}

func (m *MDNS) applyRecord(rec Record, from *net.UDPAddr) {
	m.mu.Lock()
	key := strings.ToLower(rec.Name)
	entry := m.cache[key]
	peer := entry.peer
	if peer.DeviceID == "" {
		peer.DeviceID = strings.TrimSuffix(rec.Name, "."+ServiceName)
		if from != nil {
			peer.Addr = from.IP.String()
		}
	}
	switch rec.Type {
	case typeSRV:
		peer.Port = int(rec.Port)
		if rec.Target != "" {
			peer.Addr = strings.TrimSuffix(rec.Target, ".")
		}
	case typeTXT:
		for _, txt := range rec.TXT {
			k, v, ok := strings.Cut(txt, "=")
			if !ok {
				continue
			}
			switch k {
			case "id":
				if v != "" {
					peer.DeviceID = v
				}
			case "port":
				var port int
				if _, err := fmt.Sscanf(v, "%d", &port); err == nil {
					peer.Port = port
				}
			case "v":
				var version uint64
				if _, err := fmt.Sscanf(v, "%d", &version); err == nil {
					peer.LayoutVersion = version
				}
			case "ip":
				peer.Addr = v
			}
		}
	case typeA:
		if rec.IP != nil {
			peer.Addr = rec.IP.String()
		}
	}
	if peer.DeviceID == "" || peer.DeviceID == m.service.DeviceID || peer.Port == 0 || peer.Addr == "" {
		return
	}
	changed := entry.peer != (Peer{}) && entry.peer != peer
	m.cache[key] = cacheEntry{peer: peer, expires: time.Now().Add(rec.TTL)}
	expired := entry.peer.Lost
	m.mu.Unlock()

	if (changed || expired) && !peer.Lost {
		m.emit(peer)
	}
}

func (m *MDNS) buildResponse() []byte {
	instance := m.instanceName()
	host := m.hostName()
	ttl := uint32(recordTTL / time.Second)
	var buf []byte
	buf = appendRecord(buf, instance, typePTR, ttl, appendName(ServiceName))
	buf = appendRecord(buf, instance, typeSRV, ttl, appendSRV(0, 0, uint16(m.service.Port), host))
	ips := localIPv4()
	txt := []string{
		"id=" + m.service.DeviceID,
		fmt.Sprintf("port=%d", m.service.Port),
		fmt.Sprintf("v=%d", m.service.LayoutVersion),
	}
	if len(ips) > 0 {
		txt = append(txt, "ip="+ips[0].String())
	}
	buf = appendRecord(buf, instance, typeTXT, ttl, appendTXT(txt))
	for _, ip := range ips {
		buf = appendRecord(buf, host, typeA, ttl, ip.To4())
	}
	return append(header(0, 0x8400, 0, uint16(countRecords(buf)), 0, 0), buf...)
}

// Message is a parsed mDNS packet.
type Message struct {
	Questions []Question
	Records   []Record
}

type Question struct {
	Name  string
	Type  uint16
	Class uint16
}

func BuildPTRQuery(name string) []byte {
	var buf []byte
	buf = append(buf, appendName(name)...)
	buf = append(buf, 0, 12, 0, 1)
	return append(header(0, 0, 1, 0, 0, 0), buf...)
}

func ParseMessage(data []byte) (Message, error) {
	if len(data) < 12 {
		return Message{}, fmt.Errorf("mDNS packet too short")
	}
	h := data[:12]
	msg := Message{}
	offset := 12
	for i := 0; i < int(binary.BigEndian.Uint16(h[4:6])); i++ {
		name, next, err := readName(data, offset)
		if err != nil {
			return Message{}, err
		}
		if next+4 > len(data) {
			return Message{}, fmt.Errorf("truncated question")
		}
		q := Question{Name: name, Type: binary.BigEndian.Uint16(data[next : next+2]), Class: binary.BigEndian.Uint16(data[next+2 : next+4])}
		msg.Questions = append(msg.Questions, q)
		offset = next + 4
	}
	for i := 0; i < int(binary.BigEndian.Uint16(h[6:8])); i++ {
		rec, next, err := readRecord(data, offset)
		if err != nil {
			return Message{}, err
		}
		msg.Records = append(msg.Records, rec)
		offset = next
	}
	return msg, nil
}

func readRecord(data []byte, offset int) (Record, int, error) {
	name, next, err := readName(data, offset)
	if err != nil {
		return Record{}, 0, err
	}
	if next+10 > len(data) {
		return Record{}, 0, fmt.Errorf("truncated resource record")
	}
	rec := Record{Name: name, Type: binary.BigEndian.Uint16(data[next : next+2])}
	ttl := binary.BigEndian.Uint32(data[next+4 : next+8])
	rec.TTL = time.Duration(ttl) * time.Second
	n := int(binary.BigEndian.Uint16(data[next+8 : next+10]))
	start := next + 10
	if start+n > len(data) {
		return Record{}, 0, fmt.Errorf("truncated rdata")
	}
	rdata := data[start : start+n]
	switch rec.Type {
	case typePTR:
		ptr, _, err := readName(data, start)
		if err != nil {
			return Record{}, 0, err
		}
		rec.PTR = ptr
	case typeSRV:
		if n < 6 {
			return Record{}, 0, fmt.Errorf("short SRV record")
		}
		rec.Port = binary.BigEndian.Uint16(rdata[4:6])
		target, _, err := readName(data, start+6)
		if err != nil {
			return Record{}, 0, err
		}
		rec.Target = target
	case typeTXT:
		for i := 0; i < len(rdata); {
			l := int(rdata[i])
			i++
			if i+l > len(rdata) {
				return Record{}, 0, fmt.Errorf("bad TXT length")
			}
			rec.TXT = append(rec.TXT, string(rdata[i:i+l]))
			i += l
		}
	case typeA:
		if n >= 4 {
			rec.IP = net.IPv4(rdata[0], rdata[1], rdata[2], rdata[3])
		}
	}
	return rec, start + n, nil
}

func readName(data []byte, offset int) (string, int, error) {
	labels := []string{}
	pos := offset
	end := -1
	seen := map[int]bool{}
	for jumps := 0; jumps < 32; jumps++ {
		if pos >= len(data) {
			return "", 0, fmt.Errorf("truncated name")
		}
		l := int(data[pos])
		if l&0xC0 == 0xC0 {
			if pos+1 >= len(data) {
				return "", 0, fmt.Errorf("truncated name pointer")
			}
			ptr := ((l & 0x3F) << 8) | int(data[pos+1])
			if seen[ptr] {
				return "", 0, fmt.Errorf("name pointer loop")
			}
			seen[ptr] = true
			if end == -1 {
				end = pos + 2
			}
			pos = ptr
			continue
		}
		pos++
		if l == 0 {
			if end == -1 {
				end = pos
			}
			return strings.Join(labels, ".") + ".", end, nil
		}
		if pos+l > len(data) {
			return "", 0, fmt.Errorf("truncated name label")
		}
		labels = append(labels, string(data[pos:pos+l]))
		pos += l
	}
	return "", 0, fmt.Errorf("name pointer loop")
}

func appendName(name string) []byte {
	name = strings.TrimSuffix(name, ".")
	if name == "" {
		return []byte{0}
	}
	out := make([]byte, 0, len(name)+2)
	for _, label := range strings.Split(name, ".") {
		out = append(out, byte(len(label)))
		out = append(out, label...)
	}
	return append(out, 0)
}

func appendSRV(priority, weight, port uint16, target string) []byte {
	out := make([]byte, 6, 6+len(target)+2)
	binary.BigEndian.PutUint16(out[0:2], priority)
	binary.BigEndian.PutUint16(out[2:4], weight)
	binary.BigEndian.PutUint16(out[4:6], port)
	return append(out, appendName(target)...)
}

func appendTXT(entries []string) []byte {
	var out []byte
	for _, entry := range entries {
		if len(entry) > 255 {
			entry = entry[:255]
		}
		out = append(out, byte(len(entry)))
		out = append(out, entry...)
	}
	return out
}

func header(id, flags uint16, qd, an, ns, ar uint16) []byte {
	out := make([]byte, 12)
	binary.BigEndian.PutUint16(out[0:2], id)
	binary.BigEndian.PutUint16(out[2:4], flags)
	binary.BigEndian.PutUint16(out[4:6], qd)
	binary.BigEndian.PutUint16(out[6:8], an)
	binary.BigEndian.PutUint16(out[8:10], ns)
	binary.BigEndian.PutUint16(out[10:12], ar)
	return out
}

func appendRecord(buf []byte, name string, typ uint16, ttl uint32, rdata []byte) []byte {
	buf = append(buf, appendName(name)...)
	tmp := make([]byte, 10)
	binary.BigEndian.PutUint16(tmp[0:2], typ)
	binary.BigEndian.PutUint16(tmp[2:4], 1)
	binary.BigEndian.PutUint32(tmp[4:8], ttl)
	binary.BigEndian.PutUint16(tmp[8:10], uint16(len(rdata)))
	buf = append(buf, tmp...)
	return append(buf, rdata...)
}

// countRecords is used by buildResponse after concatenating already-encoded
// records; it counts PTR/SRV/TXT/A starts by re-parsing the answer section.
func countRecords(answers []byte) uint16 {
	offset := 0
	var count uint16
	for offset < len(answers) {
		_, next, err := readName(answers, offset)
		if err != nil || next+10 > len(answers) {
			break
		}
		n := int(binary.BigEndian.Uint16(answers[next+8 : next+10]))
		offset = next + 10 + n
		count++
	}
	return count
}

func localIPv4() []net.IP {
	interfaces, err := net.Interfaces()
	if err != nil {
		return nil
	}
	var ips []net.IP
	for _, iface := range interfaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if ipnet, ok := addr.(*net.IPNet); ok && ipnet.IP.To4() != nil {
				ips = append(ips, ipnet.IP.To4())
			}
		}
	}
	sort.Slice(ips, func(i, j int) bool { return ips[i].String() < ips[j].String() })
	return ips
}
