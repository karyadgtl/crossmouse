// Package session maintains the encrypted TCP mesh, heartbeats and the
// active-controller state broadcast.
package session

import (
	"context"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/discovery"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/transport"
)

const (
	heartbeatEvery = 2 * time.Second
	readTimeout    = 8 * time.Second
	retryEvery     = time.Second
)

// Inbound is a message from a peer.
type Inbound struct {
	From    string
	Message transport.Message
}

// PeerState is a snapshot for diagnostics.
type PeerState struct {
	DeviceID string
	Address  string
	Outbound bool
	LastSeen time.Time
}

// PeerEvent reports mesh churn.
type PeerEvent struct {
	DeviceID  string
	Connected bool
}

type peer struct {
	id       string
	address  string
	conn     *transport.Conn
	outbound bool
	lastSeen time.Time
}

// Manager owns the full peer-to-peer mesh.
type Manager struct {
	selfID        string
	secret        []byte
	port          int
	layoutVersion uint64
	discovery     discovery.Discovery

	mu       sync.RWMutex
	peers    map[string]*peer
	known    map[string]string
	active   string
	paused   bool
	inbound  chan Inbound
	events   chan PeerEvent
	listener net.Listener
	done     chan struct{}
	closeOne sync.Once
	wg       sync.WaitGroup
}

type Option func(*Manager)

func WithLayoutVersion(v uint64) Option { return func(m *Manager) { m.layoutVersion = v } }

func New(selfID string, secret []byte, port int, d discovery.Discovery, opts ...Option) (*Manager, error) {
	if selfID == "" {
		return nil, fmt.Errorf("device id is required")
	}
	if len(secret) < 16 {
		return nil, fmt.Errorf("secret must be at least 16 characters")
	}
	if port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid listen port %d", port)
	}
	if d == nil {
		return nil, fmt.Errorf("discovery is required")
	}
	m := &Manager{
		selfID:        selfID,
		secret:        append([]byte(nil), secret...),
		port:          port,
		layoutVersion: 1,
		discovery:     d,
		peers:         make(map[string]*peer),
		known:         make(map[string]string),
		inbound:       make(chan Inbound, 256),
		events:        make(chan PeerEvent, 64),
		done:          make(chan struct{}),
	}
	for _, opt := range opts {
		opt(m)
	}
	return m, nil
}

func (m *Manager) Start(ctx context.Context) error {
	listener, err := net.Listen("tcp", fmt.Sprintf("0.0.0.0:%d", m.port))
	if err != nil {
		return fmt.Errorf("listen %d: %w", m.port, err)
	}
	m.listener = listener
	if err := m.discovery.Start(ctx); err != nil {
		_ = listener.Close()
		return err
	}
	m.wg.Add(4)
	go m.acceptLoop()
	go m.discoveryLoop(ctx)
	go m.heartbeatLoop()
	go m.retryLoop()
	return nil
}

func (m *Manager) Close() error {
	var err error
	m.closeOne.Do(func() {
		close(m.done)
		_ = m.discovery.Close()
		if m.listener != nil {
			err = m.listener.Close()
		}
		m.mu.Lock()
		for id, p := range m.peers {
			_ = p.conn.Close()
			delete(m.peers, id)
		}
		m.mu.Unlock()
		m.wg.Wait()
	})
	return err
}

func (m *Manager) Inbound() <-chan Inbound { return m.inbound }

func (m *Manager) PeerEvents() <-chan PeerEvent { return m.events }

func (m *Manager) emitPeerEvent(id string, connected bool) {
	select {
	case m.events <- PeerEvent{DeviceID: id, Connected: connected}:
	default:
	}
}

func (m *Manager) hello() event.Hello {
	return event.Hello{DeviceID: m.selfID, ListenPort: m.port, LayoutVersion: m.layoutVersion}
}

func (m *Manager) acceptLoop() {
	defer m.wg.Done()
	for {
		raw, err := m.listener.Accept()
		if err != nil {
			select {
			case <-m.done:
				return
			default:
				continue
			}
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), transport.HandshakeTTL)
			defer cancel()
			conn, hello, err := transport.Accept(ctx, raw, m.secret, m.hello(), "")
			if err != nil {
				_ = raw.Close()
				return
			}
			m.addPeer(hello.DeviceID, conn, hello.ListenPort, false)
		}()
	}
}

func (m *Manager) discoveryLoop(ctx context.Context) {
	defer m.wg.Done()
	peers := m.discovery.Peers()
	for {
		select {
		case <-m.done:
			return
		case <-ctx.Done():
			return
		case p, ok := <-peers:
			if !ok {
				return
			}
			if p.DeviceID == m.selfID {
				continue
			}
			if p.Lost {
				m.mu.Lock()
				delete(m.known, p.DeviceID)
				if peer, ok := m.peers[p.DeviceID]; ok {
					_ = peer.conn.Close()
					delete(m.peers, p.DeviceID)
					m.emitPeerEvent(p.DeviceID, false)
				}
				m.mu.Unlock()
				continue
			}
			m.mu.Lock()
			m.known[p.DeviceID] = fmt.Sprintf("%s:%d", p.Addr, p.Port)
			m.mu.Unlock()
		}
	}
}

func (m *Manager) retryLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(retryEvery)
	defer ticker.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-ticker.C:
			m.mu.RLock()
			paused := m.paused
			var targets []struct{ id, addr string }
			for id, addr := range m.known {
				if _, connected := m.peers[id]; !connected && m.selfID < id {
					targets = append(targets, struct{ id, addr string }{id, addr})
				}
			}
			m.mu.RUnlock()
			if paused {
				continue
			}
			sort.Slice(targets, func(i, j int) bool { return targets[i].id < targets[j].id })
			for _, target := range targets {
				select {
				case <-m.done:
					return
				default:
				}
				m.dial(target.id, target.addr)
			}
		}
	}
}

func (m *Manager) dial(id, address string) {
	m.dialContext(context.Background(), id, address)
}

func (m *Manager) dialContext(ctx context.Context, id, address string) {
	ctx, cancel := context.WithTimeout(ctx, transport.HandshakeTTL)
	defer cancel()
	conn, hello, err := transport.Dial(ctx, address, m.secret, m.hello(), id)
	if err != nil {
		return
	}
	m.addPeer(hello.DeviceID, conn, hello.ListenPort, true)
}

// ConnectTo adds a peer explicitly, which is useful for tests and for
// environments where multicast discovery is unavailable.
func (m *Manager) ConnectTo(id, address string) error {
	return m.ConnectToContext(context.Background(), id, address)
}

func (m *Manager) ConnectToContext(ctx context.Context, id, address string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if id == "" || id == m.selfID {
		return fmt.Errorf("invalid peer id %q", id)
	}
	if address == "" {
		return fmt.Errorf("missing address for %s", id)
	}
	m.mu.Lock()
	m.known[id] = address
	m.paused = false
	m.mu.Unlock()
	m.dialContext(ctx, id, address)
	m.mu.RLock()
	_, ok := m.peers[id]
	m.mu.RUnlock()
	if !ok {
		return fmt.Errorf("could not connect to %s at %s", id, address)
	}
	return nil
}

func (m *Manager) Disconnect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	m.paused = true
	peers := make(map[string]*peer, len(m.peers))
	for id, p := range m.peers {
		peers[id] = p
		delete(m.peers, id)
	}
	m.mu.Unlock()
	for id, p := range peers {
		_ = p.conn.Close()
		m.emitPeerEvent(id, false)
	}
	return nil
}

// addPeer resolves duplicate links deterministically: the lexically smaller
// device owns the outbound connection.
func (m *Manager) addPeer(id string, conn *transport.Conn, listenPort int, outbound bool) bool {
	preferOutbound := m.selfID < id
	p := &peer{id: id, conn: conn, outbound: outbound, lastSeen: time.Now()}
	address := remoteHost(conn.RemoteAddr().String())
	if listenPort > 0 {
		address = fmt.Sprintf("%s:%d", address, listenPort)
	}

	m.mu.Lock()
	if address != "" {
		p.address = address
		m.known[id] = address
	}
	existing := m.peers[id]
	replace := existing == nil || (outbound == preferOutbound && existing.outbound != preferOutbound)
	if !replace {
		m.mu.Unlock()
		_ = conn.Close()
		return false
	}
	m.peers[id] = p
	m.mu.Unlock()
	if existing != nil {
		_ = existing.conn.Close()
	}
	m.wg.Add(1)
	go m.readLoop(p)
	m.emitPeerEvent(id, true)
	return true
}

func (m *Manager) readLoop(p *peer) {
	defer m.wg.Done()
	for {
		select {
		case <-m.done:
			return
		default:
		}
		_ = p.conn.SetReadDeadline(time.Now().Add(readTimeout))
		msg, err := p.conn.Read()
		if err != nil {
			m.removePeer(p)
			return
		}
		m.mu.Lock()
		p.lastSeen = time.Now()
		m.mu.Unlock()
		select {
		case m.inbound <- Inbound{From: p.id, Message: msg}:
		case <-m.done:
			return
		}
	}
}

func (m *Manager) removePeer(p *peer) {
	m.mu.Lock()
	if current := m.peers[p.id]; current == p {
		delete(m.peers, p.id)
	}
	m.mu.Unlock()
	_ = p.conn.Close()
	m.emitPeerEvent(p.id, false)
}

func (m *Manager) heartbeatLoop() {
	defer m.wg.Done()
	ticker := time.NewTicker(heartbeatEvery)
	defer ticker.Stop()
	for {
		select {
		case <-m.done:
			return
		case <-ticker.C:
			m.mu.RLock()
			active := m.active
			m.mu.RUnlock()
			_ = m.Broadcast(context.Background(), event.TypeHeartbeat, event.Heartbeat{
				ActiveController: active,
				Timestamp:        time.Now().UnixMilli(),
			})
		}
	}
}

func (m *Manager) Send(ctx context.Context, to string, t event.Type, payload any) error {
	m.mu.RLock()
	p := m.peers[to]
	m.mu.RUnlock()
	if p == nil {
		return fmt.Errorf("no connection to %s", to)
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	default:
	}
	return p.conn.Send(t, payload)
}

func (m *Manager) Broadcast(ctx context.Context, t event.Type, payload any) error {
	m.mu.RLock()
	peers := make([]*peer, 0, len(m.peers))
	for _, p := range m.peers {
		peers = append(peers, p)
	}
	m.mu.RUnlock()
	var firstErr error
	for _, p := range peers {
		if err := p.conn.Send(t, payload); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// SetActive stores and immediately broadcasts the active controller.
func (m *Manager) SetActive(id string) {
	m.mu.Lock()
	m.active = id
	m.mu.Unlock()
	_ = m.Broadcast(context.Background(), event.TypeHeartbeat, event.Heartbeat{
		ActiveController: id,
		Timestamp:        time.Now().UnixMilli(),
	})
}

func (m *Manager) ActiveController() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.active
}

func (m *Manager) Peers() []PeerState {
	m.mu.RLock()
	defer m.mu.RUnlock()
	states := make([]PeerState, 0, len(m.peers))
	for _, p := range m.peers {
		states = append(states, PeerState{DeviceID: p.id, Address: p.address, Outbound: p.outbound, LastSeen: p.lastSeen})
	}
	sort.Slice(states, func(i, j int) bool { return states[i].DeviceID < states[j].DeviceID })
	return states
}

func (m *Manager) Connected(id string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	_, ok := m.peers[id]
	return ok
}

func remoteHost(addr string) string {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return addr
	}
	return host
}
