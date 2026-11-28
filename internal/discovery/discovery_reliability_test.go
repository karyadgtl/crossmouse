package discovery

import (
	"net"
	"strings"
	"testing"
	"time"
)

func TestAnnouncementAndGoodbyePackets(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 5})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	cases := []struct {
		name   string
		packet []byte
		ttl    time.Duration
	}{
		{name: "announcement", packet: m.announcementPacket(), ttl: recordTTL},
		{name: "goodbye", packet: m.goodbyePacket(), ttl: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := ParseMessage(tc.packet)
			if err != nil {
				t.Fatalf("ParseMessage: %v", err)
			}
			var ptr, srv, txt bool
			for _, rec := range msg.Records {
				if rec.TTL != tc.ttl {
					t.Fatalf("record %d TTL = %v, want %v", rec.Type, rec.TTL, tc.ttl)
				}
				switch rec.Type {
				case typePTR:
					ptr = true
				case typeSRV:
					srv = rec.Port == 7777
				case typeTXT:
					txt = true
				}
			}
			if !ptr || !srv || !txt {
				t.Fatalf("missing PTR/SRV/TXT records: ptr=%v srv=%v txt=%v", ptr, srv, txt)
			}
		})
	}
}

func TestBroadcastUsesSender(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	sent := make(chan []byte, 2)
	m.sender = func(packet []byte) {
		sent <- append([]byte(nil), packet...)
	}

	m.announce()
	m.sayGoodbye()

	for _, wantTTL := range []time.Duration{recordTTL, 0} {
		select {
		case packet := <-sent:
			msg, err := ParseMessage(packet)
			if err != nil {
				t.Fatalf("ParseMessage: %v", err)
			}
			if len(msg.Records) == 0 || msg.Records[0].TTL != wantTTL {
				t.Fatalf("first record TTL = %v, want %v", msg.Records[0].TTL, wantTTL)
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for broadcast with TTL %v", wantTTL)
		}
	}
}

func TestGoodbyeAndStaleExpiry(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	base := time.Date(2026, time.November, 28, 12, 0, 0, 0, time.UTC)
	m.nowFn = func() time.Time { return base }
	name := "peer-b." + ServiceName
	from := &net.UDPAddr{IP: net.ParseIP("192.0.2.20"), Port: mdnsPort}

	addPeer := func() {
		m.applyRecord(Record{Name: name, Type: typeSRV, TTL: time.Second, Port: 8888, Target: "cm-peer-b.local."}, from)
		m.applyRecord(Record{Name: name, Type: typeTXT, TTL: time.Second, TXT: []string{"id=peer-b", "port=8888", "ip=192.0.2.20"}}, from)
	}
	expectLost := func(label string) {
		t.Helper()
		select {
		case p := <-m.Peers():
			if !p.Lost {
				t.Fatalf("%s: got live peer, want lost", label)
			}
		case <-time.After(time.Second):
			t.Fatalf("%s: timed out waiting for lost peer", label)
		}
	}

	addPeer()
	<-m.Peers()
	if got := len(m.Snapshot()); got != 1 {
		t.Fatalf("snapshot length = %d, want 1", got)
	}
	m.sweep(base.Add(2 * time.Second))
	expectLost("stale sweep")
	if got := len(m.Snapshot()); got != 0 {
		t.Fatalf("snapshot after sweep = %d, want 0", got)
	}

	addPeer()
	<-m.Peers()
	m.applyRecord(Record{Name: name, Type: typePTR, TTL: 0}, from)
	expectLost("goodbye")
	if got := len(m.Snapshot()); got != 0 {
		t.Fatalf("snapshot after goodbye = %d, want 0", got)
	}
}

func TestEmitRetriesWhenPeersChannelFull(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	m.peers = make(chan Peer, 1)
	m.peers <- Peer{DeviceID: "blocker"}

	m.emit(Peer{DeviceID: "retry-me", Addr: "192.0.2.30", Port: 7777})

	select {
	case msg := <-m.Diagnostics():
		if !strings.Contains(msg, "channel full") {
			t.Fatalf("diagnostic = %q, want channel-full message", msg)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for channel-full diagnostic")
	}

	<-m.peers
	select {
	case got := <-m.Peers():
		if got.DeviceID != "retry-me" {
			t.Fatalf("delivered peer = %q, want retry-me", got.DeviceID)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for retried peer")
	}
}

func TestIPv6RecordParsingAndLinkLocalZone(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ip := net.ParseIP("2001:db8::5")
	name := "v6." + ServiceName
	buf := appendRecord(nil, name, typeAAAA, 30, ip.To16())
	buf = appendRecord(buf, name, typeSRV, 30, appendSRV(0, 0, 7777, "cm-v6.local."))
	msg, err := ParseMessage(append(header(0, 0x8400, 0, 2, 0, 0), buf...))
	if err != nil {
		t.Fatalf("ParseMessage: %v", err)
	}
	var found bool
	for _, rec := range msg.Records {
		if rec.Type == typeAAAA {
			found = true
			if !rec.IP.Equal(ip) {
				t.Fatalf("parsed IPv6 = %s, want %s", rec.IP, ip)
			}
		}
	}
	if !found {
		t.Fatal("AAAA record not parsed")
	}

	from := &net.UDPAddr{IP: net.ParseIP("fe80::1"), Port: mdnsPort, Zone: "eth0"}
	m.applyRecord(Record{Name: name, Type: typeSRV, TTL: time.Second, Port: 7777, Target: "cm-v6.local."}, from)
	m.applyRecord(Record{Name: name, Type: typeAAAA, TTL: time.Second, IP: net.ParseIP("fe80::2")}, from)
	peers := m.Snapshot()
	if len(peers) != 1 {
		t.Fatalf("snapshot length = %d, want 1", len(peers))
	}
	if peers[0].Addr != "fe80::2%eth0" {
		t.Fatalf("link-local address = %q, want fe80::2%%eth0", peers[0].Addr)
	}
}

func TestParseHostPortAndDialAddress(t *testing.T) {
	cases := []struct {
		input string
		host  string
		port  int
	}{
		{input: "192.0.2.10:7777", host: "192.0.2.10", port: 7777},
		{input: "[2001:db8::1]:7777", host: "2001:db8::1", port: 7777},
		{input: "[fe80::1%eth0]:7777", host: "fe80::1%eth0", port: 7777},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			host, port, err := ParseHostPort(tc.input)
			if err != nil {
				t.Fatalf("ParseHostPort: %v", err)
			}
			if host != tc.host || port != tc.port {
				t.Fatalf("got (%q, %d), want (%q, %d)", host, port, tc.host, tc.port)
			}
			if got := DialAddress(host, port); got != tc.input {
				t.Fatalf("DialAddress = %q, want %q", got, tc.input)
			}
		})
	}
	for _, invalid := range []string{"2001:db8::1:7777", "192.0.2.10:0", "192.0.2.10%eth0:7777"} {
		if _, _, err := ParseHostPort(invalid); err == nil {
			t.Fatalf("ParseHostPort(%q) succeeded, want error", invalid)
		}
	}
}

func TestManualConnect(t *testing.T) {
	m, err := New(Service{DeviceID: "dev-a", Port: 7777, LayoutVersion: 1})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	peer, err := m.ManualConnect("[2001:db8::9]:8888")
	if err != nil {
		t.Fatalf("ManualConnect: %v", err)
	}
	if peer.Addr != "2001:db8::9" || peer.Port != 8888 || !strings.HasPrefix(peer.DeviceID, "manual:") {
		t.Fatalf("peer = %+v, want manual IPv6 peer", peer)
	}
	select {
	case got := <-m.Peers():
		if got != peer {
			t.Fatalf("emitted peer = %+v, want %+v", got, peer)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for manual peer")
	}
	if peers := m.Snapshot(); len(peers) != 1 || peers[0] != peer {
		t.Fatalf("snapshot = %+v, want [%+v]", peers, peer)
	}
	if _, err := m.ManualConnect("bad-address"); err == nil {
		t.Fatal("ManualConnect with invalid address succeeded")
	}
}
