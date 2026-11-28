// Package app wires config, discovery, session, controller and clipboard.
package app

import (
	"context"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/karyadgtl/crossmouse/internal/clipboard"
	"github.com/karyadgtl/crossmouse/internal/config"
	"github.com/karyadgtl/crossmouse/internal/controller"
	"github.com/karyadgtl/crossmouse/internal/debuglog"
	"github.com/karyadgtl/crossmouse/internal/discovery"
	"github.com/karyadgtl/crossmouse/internal/event"
	"github.com/karyadgtl/crossmouse/internal/platform"
	"github.com/karyadgtl/crossmouse/internal/session"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

type MeshSession interface {
	Start(context.Context) error
	Close() error
	SetActive(string)
	ActiveController() string
	ConnectToContext(context.Context, string, string) error
	Disconnect(context.Context) error
	Connected(string) bool
	Peers() []session.PeerState
	Send(context.Context, string, event.Type, any) error
	Broadcast(context.Context, event.Type, any) error
	Inbound() <-chan session.Inbound
	PeerEvents() <-chan session.PeerEvent
}

type App struct {
	cfg         *config.Config
	cfgPath     string
	platform    platform.Platform
	session     MeshSession
	controller  *controller.Controller
	clipboard   *clipboard.Manager
	finder      discovery.Discovery
	log         *debuglog.Logger
	closeOnce   sync.Once
	releaseOnce sync.Once
	startMu     sync.Mutex
	started     bool
}

func New(cfg *config.Config, cfgPath string, p platform.Platform, d discovery.Discovery) (*App, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	live, err := p.ScreenLayout()
	if err != nil {
		return nil, fmt.Errorf("screen layout: %w", err)
	}
	changed := false
	if len(cfg.Monitors) == 0 {
		cfg.Monitors = append([]topology.Monitor(nil), live.Monitors...)
		changed = true
	}
	if err := cfg.ValidateGeometry(live.Monitors); err != nil {
		return nil, err
	}
	if changed && cfgPath != "" {
		if err := config.Save(cfgPath, cfg); err != nil {
			return nil, err
		}
	}
	m, err := session.New(cfg.DeviceID, []byte(cfg.Secret), cfg.ListenPort, d, session.WithLayoutVersion(cfg.LayoutVersion))
	if err != nil {
		return nil, err
	}
	clip := clipboard.New(cfg.DeviceID, cfg.Clipboard, p.Clipboard(), m)
	c, err := controller.New(cfg.DeviceID, cfg.Layout(), p, m, clip, cfg.PanicHotkey)
	if err != nil {
		return nil, err
	}
	return &App{cfg: cfg, cfgPath: cfgPath, platform: p, session: m, controller: c, clipboard: clip, finder: d}, nil
}

func (a *App) SetLogger(l *debuglog.Logger) {
	a.log = l
	if l != nil {
		a.controller.SetDebugLogger(l.Printf)
	}
}

func (a *App) Session() MeshSession               { return a.session }
func (a *App) Controller() *controller.Controller { return a.controller }
func (a *App) Clipboard() *clipboard.Manager      { return a.clipboard }
func (a *App) Platform() platform.Platform        { return a.platform }
func (a *App) Config() *config.Config             { return a.cfg }
func (a *App) ConfigPath() string                 { return a.cfgPath }

func (a *App) DiscoveredPeers() []discovery.Peer {
	if snapshot, ok := a.finder.(interface{ Snapshot() []discovery.Peer }); ok {
		return snapshot.Snapshot()
	}
	return nil
}

func (a *App) Role() string {
	switch a.controller.State().Mode {
	case "sending":
		return "sender"
	case "receiving":
		return "receiver"
	default:
		return "idle"
	}
}

func (a *App) Connect(ctx context.Context, role string) error {
	role = strings.ToLower(strings.TrimSpace(role))
	if role != "listener" && role != "controller" {
		return fmt.Errorf("invalid role %q: want listener or controller", role)
	}
	if err := a.startSession(ctx); err != nil {
		return err
	}
	for _, peer := range a.session.Peers() {
		if peer.DeviceID != a.cfg.DeviceID {
			return nil
		}
	}
	var connectErr error
	tried := 0
	for _, peer := range a.DiscoveredPeers() {
		if peer.Lost || peer.DeviceID == "" || peer.DeviceID == a.cfg.DeviceID || peer.Addr == "" {
			continue
		}
		port := peer.Port
		if port == 0 {
			port = a.cfg.ListenPort
		}
		tried++
		if err := a.session.ConnectToContext(ctx, peer.DeviceID, net.JoinHostPort(peer.Addr, strconv.Itoa(port))); err != nil {
			if connectErr == nil {
				connectErr = err
			}
			continue
		}
		if a.log != nil {
			a.log.Printf("connected to %s as %s", peer.DeviceID, role)
		}
		return nil
	}
	if connectErr != nil {
		return fmt.Errorf("connect to discovered peer: %w", connectErr)
	}
	if tried == 0 {
		return fmt.Errorf("no discovered peer available to connect")
	}
	return fmt.Errorf("could not connect to any discovered peer")
}

func (a *App) Disconnect(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.releaseHandoff()
	if err := a.session.Disconnect(ctx); err != nil {
		return err
	}
	if a.log != nil {
		a.log.Printf("disconnected")
	}
	return nil
}

func (a *App) SetDebug(ctx context.Context, enabled bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path := ""
	if enabled {
		path = a.debugLogPath()
	}
	if a.log == nil {
		if enabled {
			l, err := debuglog.New(path)
			if err != nil {
				return err
			}
			a.SetLogger(l)
		}
	} else if err := a.log.SetFile(path); err != nil {
		return err
	}
	return a.setDebugConfig(enabled)
}

func (a *App) Debug() bool {
	return a.cfg != nil && a.cfg.Debug
}

func (a *App) setDebugConfig(enabled bool) error {
	if a.cfg != nil {
		a.cfg.Debug = enabled
	}
	if a.cfgPath == "" {
		return nil
	}
	cfg, err := config.Load(a.cfgPath)
	if err != nil {
		return err
	}
	cfg.Debug = enabled
	return config.Save(a.cfgPath, cfg)
}

func (a *App) debugLogPath() string {
	if a.cfgPath == "" {
		return ""
	}
	return filepath.Join(filepath.Dir(a.cfgPath), "debug.log")
}

func (a *App) startSession(ctx context.Context) error {
	a.startMu.Lock()
	defer a.startMu.Unlock()
	if a.started {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := a.session.Start(ctx); err != nil {
		return err
	}
	a.started = true
	return nil
}

func (a *App) Run(ctx context.Context) error {
	if a.log != nil {
		a.log.Printf("starting as %s on port %d (%s)", a.cfg.DeviceID, a.cfg.ListenPort, a.platform.Name())
	}
	if err := a.startSession(ctx); err != nil {
		return err
	}
	a.session.SetActive(a.cfg.DeviceID)
	if a.log != nil {
		a.log.Printf("layout version %d with %d monitors", a.cfg.LayoutVersion, len(a.cfg.Monitors))
	}

	runErr := make(chan error, 1)
	go func() { runErr <- a.controller.Run(ctx) }()
	go a.clipboard.Watch(ctx, 500*time.Millisecond)
	go a.peerLoop(ctx)

	for {
		select {
		case <-ctx.Done():
			return a.Close()
		case err := <-runErr:
			if err != nil {
				_ = a.Close()
				return err
			}
			return a.Close()
		case in := <-a.session.Inbound():
			if in.Message.Type == event.TypeClipboard {
				if msg, ok := in.Message.Payload.(*event.Clipboard); ok && a.cfg.Clipboard {
					if err := a.clipboard.Handle(msg); err != nil && a.log != nil {
						a.log.Printf("clipboard error: %v", err)
					}
				}
			}
			if err := a.controller.HandleMessage(ctx, in.From, in.Message); err != nil && a.log != nil {
				a.log.Printf("message from %s: %v", in.From, err)
			}
		}
	}
}

func (a *App) peerLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			a.release()
			return
		case ev := <-a.session.PeerEvents():
			if !ev.Connected {
				a.controller.ReleaseForPeer(ev.DeviceID)
				continue
			}
			if err := a.session.Send(ctx, ev.DeviceID, event.TypeLayout, event.Layout{Layout: a.cfg.Layout()}); err != nil && a.log != nil {
				a.log.Printf("layout send to %s: %v", ev.DeviceID, err)
			}
		}
	}
}

func (a *App) release() {
	a.releaseOnce.Do(func() { a.releaseHandoff() })
}

func (a *App) releaseHandoff() {
	a.controller.Release()
}

func (a *App) Close() error {
	var err error
	a.closeOnce.Do(func() {
		a.release()
		err = a.session.Close()
		_ = a.platform.Close()
		if a.log != nil {
			a.log.Printf("stopped")
			_ = a.log.Close()
		}
	})
	return err
}
