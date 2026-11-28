// Package discovery implements DNS-SD service discovery for _crossmouse._tcp
// using multicast DNS. It has no third-party dependencies.
package discovery

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	ServiceName = "_crossmouse._tcp.local."
	mdnsGroup   = "224.0.0.251"
	mdnsGroup6  = "ff02::fb"
	mdnsPort    = 5353
	recordTTL   = 120 * time.Second
	queryEvery  = 5 * time.Second
	sweepEvery  = time.Second
	staleAfter  = 8 * time.Second
	emitRetries = 4
	emitBackoff = 10 * time.Millisecond
)

const (
	typeA    uint16 = 1
	typeAAAA uint16 = 28
	typePTR  uint16 = 12
	typeTXT  uint16 = 16
	typeSRV  uint16 = 33
)

var ErrClosed = errors.New("discovery is closed")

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
	conn6     *net.UDPConn
	peers     chan Peer
	diag      chan string
	sender    func([]byte)
	nowFn     func() time.Time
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
		diag:    make(chan string, 32),
		nowFn:   time.Now,
		cache:   make(map[string]cacheEntry),
		stop:    make(chan struct{}),
	}, nil
}

func (m *MDNS) Peers() <-chan Peer { return m.peers }

func (m *MDNS) Diagnostics() <-chan string { return m.diag }

func (m *MDNS) now() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.nowLocked()
}

func (m *MDNS) nowLocked() time.Time {
	if m.nowFn == nil {
		return time.Now()
	}
	return m.nowFn()
}

func (m *MDNS) diagnose(format string, args ...any) {
	select {
	case m.diag <- fmt.Sprintf(format, args...):
	default:
	}
}

func ParseHostPort(hostport string) (string, int, error) {
	host, portText, err := net.SplitHostPort(hostport)
	if err != nil {
		return "", 0, fmt.Errorf("invalid host:port %q: %w", hostport, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return "", 0, fmt.Errorf("invalid port %q in %q", portText, hostport)
	}
	zone := ""
	if i := strings.LastIndex(host, "%"); i >= 0 {
		zone = host[i+1:]
		host = host[:i]
		if zone == "" {
			return "", 0, fmt.Errorf("empty IPv6 zone in %q", hostport)
		}
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return "", 0, fmt.Errorf("invalid IP %q in %q", host, hostport)
	}
	if zone != "" {
		if ip.To4() != nil {
			return "", 0, fmt.Errorf("zone is not valid for IPv4 in %q", hostport)
		}
		host += "%" + zone
	}
	return host, port, nil
}

func DialAddress(host string, port int) string {
	return net.JoinHostPort(host, strconv.Itoa(port))
}

func (m *MDNS) ManualConnect(hostport string) (Peer, error) {
	host, port, err := ParseHostPort(hostport)
	if err != nil {
		return Peer{}, err
	}
	peer := Peer{DeviceID: "manual:" + host, Addr: host, Port: port}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return Peer{}, ErrClosed
	}
	m.cache[strings.ToLower(peer.DeviceID)] = cacheEntry{peer: peer, expires: m.nowLocked().Add(recordTTL)}
	m.mu.Unlock()
	m.emit(peer)
	return peer, nil
}

func (m *MDNS) Snapshot() []Peer {
	now := m.now()
	m.mu.Lock()
	peers := make([]Peer, 0, len(m.cache))
	for _, entry := range m.cache {
		if !entry.peer.Lost && now.Before(entry.expires) {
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
	zone := ""
	if m.iface != nil {
		zone = m.iface.Name
	}
	addr6 := &net.UDPAddr{IP: net.ParseIP(mdnsGroup6), Port: mdnsPort, Zone: zone}
	// IPv6 mDNS needs a multicast-capable interface and a zone for ff02::fb;
	// when that is unavailable discovery continues over IPv4 and reports it.
	conn6, err6 := net.ListenMulticastUDP("udp6", m.iface, addr6)
	if err6 != nil {
		m.diagnose("IPv6 mDNS unavailable on %q, continuing with IPv4: %v", zone, err6)
	}
	m.mu.Lock()
	m.conn = conn
	m.conn6 = conn6
	m.mu.Unlock()

	go m.readLoop(conn)
	if conn6 != nil {
		go m.readLoop(conn6)
	}
	go m.queryLoop(ctx, conn, conn6)
	go m.sweepLoop()
	m.announce()
	return nil
}

func (m *MDNS) Close() error {
	var err error
	m.closeOnce.Do(func() {
		m.sayGoodbye()
		close(m.stop)
		m.mu.Lock()
		conn, conn6 := m.conn, m.conn6
		m.closed = true
		m.conn, m.conn6 = nil, nil
		m.mu.Unlock()
		if conn != nil {
			err = conn.Close()
		}
		if conn6 != nil {
			if closeErr := conn6.Close(); err == nil {
				err = closeErr
			}
		}
	})
	return err
}

func (m *MDNS) broadcast(packet []byte) {
	m.mu.Lock()
	sender, conn, conn6, iface := m.sender, m.conn, m.conn6, m.iface
	m.mu.Unlock()
	if sender != nil {
		sender(packet)
		return
	}
	if conn != nil {
		if _, err := conn.WriteToUDP(packet, &net.UDPAddr{IP: net.ParseIP(mdnsGroup), Port: mdnsPort}); err != nil {
			m.diagnose("mDNS IPv4 broadcast: %v", err)
		}
	}
	if conn6 != nil {
		zone := ""
		if iface != nil {
			zone = iface.Name
		}
		if _, err := conn6.WriteToUDP(packet, &net.UDPAddr{IP: net.ParseIP(mdnsGroup6), Port: mdnsPort, Zone: zone}); err != nil {
			m.diagnose("mDNS IPv6 broadcast: %v", err)
		}
	}
}

func (m *MDNS) announcementPacket() []byte {
	return m.buildResponseWithTTL(uint32(recordTTL / time.Second))
}

func (m *MDNS) goodbyePacket() []byte {
	return m.buildResponseWithTTL(0)
}

func (m *MDNS) announce() { m.broadcast(m.announcementPacket()) }

func (m *MDNS) sayGoodbye() { m.broadcast(m.goodbyePacket()) }

func (m *MDNS) instanceName() string {
	return m.service.DeviceID + "." + ServiceName
}

func (m *MDNS) hostName() string {
	return "cm-" + strings.ReplaceAll(m.service.DeviceID, "cm-", "") + ".local."
}

func (m *MDNS) queryLoop(ctx context.Context, conn, conn6 *net.UDPConn) {
	send := func() {
		packet := BuildPTRQuery(ServiceName)
		if conn != nil {
			_, _ = conn.WriteToUDP(packet, &net.UDPAddr{IP: net.ParseIP(mdnsGroup), Port: mdnsPort})
		}
		if conn6 != nil {
			zone := ""
			if m.iface != nil {
				zone = m.iface.Name
			}
			_, _ = conn6.WriteToUDP(packet, &net.UDPAddr{IP: net.ParseIP(mdnsGroup6), Port: mdnsPort, Zone: zone})
		}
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
			m.sweep(m.now())
		}
	}
}

func (m *MDNS) sweep(now time.Time) {
	m.mu.Lock()
	var lost []Peer
	for key, entry := range m.cache {
		if !now.Before(entry.expires) {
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

func (m *MDNS) emit(p Peer) {
	select {
	case m.peers <- p:
		return
	case <-m.stop:
		return
	default:
	}
	m.diagnose("peers channel full; retrying %s", p.DeviceID)
	go m.emitWithRetry(p)
}

func (m *MDNS) emitWithRetry(p Peer) {
	delay := emitBackoff
	for attempt := 1; attempt <= emitRetries; attempt++ {
		timer := time.NewTimer(delay)
		select {
		case <-m.stop:
			timer.Stop()
			return
		case <-timer.C:
		}
		select {
		case m.peers <- p:
			m.diagnose("delivered %s after %d retries", p.DeviceID, attempt)
			return
		case <-m.stop:
			return
		default:
		}
		delay *= 2
	}
	m.diagnose("dropped %s after %d retries", p.DeviceID, emitRetries)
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
		m.handlePacketFrom(packet, from, conn)
	}
}

// handlePacket answers queries for our service and records discovered peers.
func (m *MDNS) handlePacket(packet []byte, from *net.UDPAddr) {
	m.mu.Lock()
	conn := m.conn
	m.mu.Unlock()
	m.handlePacketFrom(packet, from, conn)
}

func (m *MDNS) handlePacketFrom(packet []byte, from *net.UDPAddr, conn *net.UDPConn) {
	msg, err := ParseMessage(packet)
	if err != nil {
		return
	}
	for _, q := range msg.Questions {
		if strings.EqualFold(q.Name, ServiceName) && q.Type == typePTR {
			response := m.buildResponse()
			if conn != nil && from != nil {
				if _, err := conn.WriteToUDP(response, &net.UDPAddr{IP: from.IP, Port: from.Port, Zone: from.Zone}); err != nil {
					m.diagnose("mDNS reply: %v", err)
				}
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

func addressWithZone(ip net.IP, from *net.UDPAddr) string {
	if ip == nil {
		return ""
	}
	addr := ip.String()
	if ip.IsLinkLocalUnicast() && from != nil && from.Zone != "" {
		addr += "%" + from.Zone
	}
	return addr
}

func normalizeIPString(value string, from *net.UDPAddr) string {
	host, _, err := net.SplitHostPort(value)
	if err == nil {
		value = host
	}
	zone := ""
	if i := strings.LastIndex(value, "%"); i >= 0 {
		zone = value[i+1:]
		value = value[:i]
	}
	ip := net.ParseIP(value)
	if ip == nil {
		return value
	}
	if zone == "" && ip.IsLinkLocalUnicast() && from != nil {
		zone = from.Zone
	}
	if zone != "" {
		return ip.String() + "%" + zone
	}
	return ip.String()
}

func (m *MDNS) applyRecord(rec Record, from *net.UDPAddr) {
	m.mu.Lock()
	key := strings.ToLower(rec.Name)
	entry := m.cache[key]
	if rec.TTL <= 0 {
		delete(m.cache, key)
		peer := entry.peer
		if peer.DeviceID == "" {
			peer.DeviceID = strings.TrimSuffix(rec.Name, "."+ServiceName)
		}
		m.mu.Unlock()
		if peer.DeviceID != "" {
			peer.Lost = true
			m.emit(peer)
		}
		return
	}
	peer := entry.peer
	if peer.DeviceID == "" {
		peer.DeviceID = strings.TrimSuffix(rec.Name, "."+ServiceName)
		if from != nil {
			peer.Addr = addressWithZone(from.IP, from)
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
				peer.Addr = normalizeIPString(v, from)
			}
		}
	case typeA:
		if rec.IP != nil {
			peer.Addr = rec.IP.String()
		}
	case typeAAAA:
		if rec.IP != nil {
			peer.Addr = addressWithZone(rec.IP, from)
		}
	}
	if peer.DeviceID == "" || peer.DeviceID == m.service.DeviceID || peer.Port == 0 || peer.Addr == "" {
		m.mu.Unlock()
		return
	}
	changed := entry.peer != (Peer{}) && entry.peer != peer
	ttl := rec.TTL
	if ttl > staleAfter {
		ttl = staleAfter
	}
	m.cache[key] = cacheEntry{peer: peer, expires: m.nowLocked().Add(ttl)}
	expired := entry.peer.Lost
	m.mu.Unlock()

	if (changed || expired) && !peer.Lost {
		m.emit(peer)
	}
}

func (m *MDNS) buildResponse() []byte {
	return m.buildResponseWithTTL(uint32(recordTTL / time.Second))
}

func (m *MDNS) buildResponseWithTTL(ttl uint32) []byte {
	instance := m.instanceName()
	host := m.hostName()
	var buf []byte
	buf = appendRecord(buf, instance, typePTR, ttl, appendName(ServiceName))
	buf = appendRecord(buf, instance, typeSRV, ttl, appendSRV(0, 0, uint16(m.service.Port), host))
	ips := localIPs()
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
		if v4 := ip.To4(); v4 != nil {
			buf = appendRecord(buf, host, typeA, ttl, v4)
			continue
		}
		buf = appendRecord(buf, host, typeAAAA, ttl, ip.To16())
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
	case typeAAAA:
		if n >= net.IPv6len {
			rec.IP = append(net.IP(nil), rdata[:net.IPv6len]...)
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

func localIPs() []net.IP {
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
			ipnet, ok := addr.(*net.IPNet)
			if !ok {
				continue
			}
			if v4 := ipnet.IP.To4(); v4 != nil {
				ips = append(ips, v4)
				continue
			}
			if ipnet.IP.IsGlobalUnicast() || ipnet.IP.IsLinkLocalUnicast() {
				ips = append(ips, append(net.IP(nil), ipnet.IP.To16()...))
			}
		}
	}
	sort.Slice(ips, func(i, j int) bool { return ips[i].String() < ips[j].String() })
	return ips
}

func localIPv4() []net.IP {
	var ips []net.IP
	for _, ip := range localIPs() {
		if v4 := ip.To4(); v4 != nil {
			ips = append(ips, v4)
		}
	}
	return ips
}
