package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/karyadgtl/crossmouse/internal/app"
	"github.com/karyadgtl/crossmouse/internal/config"
	"github.com/karyadgtl/crossmouse/internal/debuglog"
	"github.com/karyadgtl/crossmouse/internal/topology"
)

const (
	Redacted       = "********"
	RoleListener   = "listener"
	RoleController = "controller"
)

type Status struct {
	DeviceID         string             `json:"device_id"`
	Platform         string             `json:"platform"`
	ActiveController string             `json:"active_controller"`
	Connected        bool               `json:"connected"`
	ConnectedPeers   int                `json:"connected_peers"`
	Role             string             `json:"role,omitempty"`
	Debug            bool               `json:"debug"`
	LinkState        string             `json:"link_state"`
	HandoffMode      string             `json:"handoff_mode"`
	HandoffTarget    string             `json:"handoff_target,omitempty"`
	HandoffPath      []string           `json:"handoff_path,omitempty"`
	LayoutVersion    uint64             `json:"layout_version"`
	Monitors         []topology.Monitor `json:"monitors"`
}

type Peer struct {
	DeviceID      string    `json:"device_id"`
	Address       string    `json:"address"`
	Connected     bool      `json:"connected"`
	Outbound      bool      `json:"outbound"`
	Discovered    bool      `json:"discovered"`
	LayoutVersion uint64    `json:"layout_version"`
	LastSeen      time.Time `json:"last_seen,omitempty"`
}

type ConfigView struct {
	DeviceID        string             `json:"device_id"`
	Secret          string             `json:"secret"`
	ListenPort      int                `json:"listen_port"`
	LayoutVersion   uint64             `json:"layout_version"`
	Monitors        []topology.Monitor `json:"monitors"`
	Neighbors       topology.Map       `json:"neighbors"`
	Clipboard       bool               `json:"clipboard"`
	Debug           bool               `json:"debug"`
	PanicHotkey     string             `json:"panic_hotkey"`
	PortalToken     string             `json:"portal_token,omitempty"`
	RestartRequired bool               `json:"restart_required"`
}

type Backend interface {
	Status() Status
	Config() (*config.Config, error)
	SetConfig(data []byte) error
	Peers() []Peer
	Log(limit int) []string
	Handoff(ctx context.Context, deviceID string) error
}

// ConnectionController is optional. app.App does not yet expose connect,
// disconnect or role changes, so the dashboard reports the missing seam
// instead of pretending the action succeeded.
type ConnectionController interface {
	Connect(ctx context.Context, role string) error
	Disconnect(ctx context.Context) error
}

type RoleProvider interface {
	Role() string
}

type DebugController interface {
	SetDebug(ctx context.Context, enabled bool) error
	Debug() bool
}

type SecretProvider interface {
	Secret() (string, error)
}

type appBackend struct {
	app     *app.App
	cfgPath string
	log     *debuglog.Logger
}

func NewAppBackend(a *app.App, cfgPath string, log *debuglog.Logger) Backend {
	return &appBackend{app: a, cfgPath: cfgPath, log: log}
}

func (b *appBackend) Status() Status {
	cfg := b.app.Config()
	state := b.app.Controller().State()
	connected := b.app.Session().Peers()
	link := "idle"
	if len(connected) > 0 {
		link = "up"
	}
	if state.Mode != "idle" {
		link = state.Mode
	}
	status := Status{
		DeviceID:         cfg.DeviceID,
		Platform:         b.app.Platform().Name(),
		ActiveController: b.app.Session().ActiveController(),
		Connected:        len(connected) > 0,
		ConnectedPeers:   len(connected),
		Debug:            cfg.Debug,
		LinkState:        link,
		HandoffMode:      state.Mode,
		HandoffTarget:    state.Target,
		HandoffPath:      state.Path,
		LayoutVersion:    cfg.LayoutVersion,
		Monitors:         append([]topology.Monitor(nil), cfg.Monitors...),
	}
	status.Role = b.Role()
	return status
}

func (b *appBackend) Config() (*config.Config, error) {
	return config.Load(b.cfgPath)
}

func (b *appBackend) SetConfig(data []byte) error {
	current, err := config.Load(b.cfgPath)
	if err != nil {
		return err
	}
	next, err := applyConfigUpdate(current, data)
	if err != nil {
		return err
	}
	return config.Save(b.cfgPath, next)
}

func applyConfigUpdate(current *config.Config, data []byte) (*config.Config, error) {
	next := *current
	dec := json.NewDecoder(bytes.NewReader(data))
	if err := dec.Decode(&next); err != nil {
		return nil, fmt.Errorf("invalid config JSON: %w", err)
	}
	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return nil, fmt.Errorf("unexpected data after config JSON")
	}
	if next.Secret == "" || next.Secret == Redacted {
		next.Secret = current.Secret
	}
	if next.PortalToken == Redacted {
		next.PortalToken = current.PortalToken
	}
	if err := next.Validate(); err != nil {
		return nil, err
	}
	return &next, nil
}

func (b *appBackend) Peers() []Peer {
	byID := make(map[string]*Peer)
	for _, p := range b.app.DiscoveredPeers() {
		byID[p.DeviceID] = &Peer{
			DeviceID:      p.DeviceID,
			Address:       net.JoinHostPort(p.Addr, strconv.Itoa(p.Port)),
			Discovered:    true,
			LayoutVersion: p.LayoutVersion,
		}
	}
	for _, p := range b.app.Session().Peers() {
		entry, ok := byID[p.DeviceID]
		if !ok {
			entry = &Peer{DeviceID: p.DeviceID, Discovered: true}
			byID[p.DeviceID] = entry
		}
		entry.Address = p.Address
		entry.Connected = true
		entry.Outbound = p.Outbound
		entry.LastSeen = p.LastSeen
	}
	peers := make([]Peer, 0, len(byID))
	for _, p := range byID {
		peers = append(peers, *p)
	}
	sort.Slice(peers, func(i, j int) bool { return peers[i].DeviceID < peers[j].DeviceID })
	return peers
}

func (b *appBackend) Log(limit int) []string {
	return redactLines(b.log.Lines(limit), b.app.Config().Secret)
}

func redactLines(lines []string, secret string) []string {
	if secret == "" {
		return lines
	}
	for i, line := range lines {
		lines[i] = strings.ReplaceAll(line, secret, Redacted)
	}
	return lines
}

func (b *appBackend) Handoff(ctx context.Context, deviceID string) error {
	if !b.app.Session().Connected(deviceID) {
		return fmt.Errorf("peer %s is not connected", deviceID)
	}
	return b.app.Controller().RequestHandoff(ctx, deviceID)
}

func (b *appBackend) Secret() (string, error) {
	cfg, err := config.Load(b.cfgPath)
	if err != nil {
		return "", err
	}
	return cfg.Secret, nil
}

type appConnector interface {
	Connect(context.Context, string) error
	Disconnect(context.Context) error
	Role() string
}

type appDebugger interface {
	SetDebug(context.Context, bool) error
	Debug() bool
}

func (b *appBackend) Connect(ctx context.Context, role string) error {
	controller, ok := any(b.app).(appConnector)
	if !ok {
		return fmt.Errorf("connect/disconnect needs app.go integration")
	}
	return controller.Connect(ctx, role)
}

func (b *appBackend) Disconnect(ctx context.Context) error {
	controller, ok := any(b.app).(appConnector)
	if !ok {
		return fmt.Errorf("connect/disconnect needs app.go integration")
	}
	return controller.Disconnect(ctx)
}

func (b *appBackend) Role() string {
	if controller, ok := any(b.app).(appConnector); ok {
		return controller.Role()
	}
	return ""
}

func (b *appBackend) SetDebug(ctx context.Context, enabled bool) error {
	controller, ok := any(b.app).(appDebugger)
	if !ok {
		return fmt.Errorf("live debug toggle needs app.go integration")
	}
	return controller.SetDebug(ctx, enabled)
}

func (b *appBackend) Debug() bool {
	if controller, ok := any(b.app).(appDebugger); ok {
		return controller.Debug()
	}
	return b.app.Config().Debug
}

func configView(cfg *config.Config) ConfigView {
	portalToken := cfg.PortalToken
	if portalToken != "" {
		portalToken = Redacted
	}
	return ConfigView{
		DeviceID:        cfg.DeviceID,
		Secret:          Redacted,
		ListenPort:      cfg.ListenPort,
		LayoutVersion:   cfg.LayoutVersion,
		Monitors:        cfg.Monitors,
		Neighbors:       cfg.Neighbors,
		Clipboard:       cfg.Clipboard,
		Debug:           cfg.Debug,
		PanicHotkey:     cfg.PanicHotkey,
		PortalToken:     portalToken,
		RestartRequired: true,
	}
}
