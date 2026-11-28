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

const Redacted = "********"

type Status struct {
	DeviceID         string             `json:"device_id"`
	Platform         string             `json:"platform"`
	ActiveController string             `json:"active_controller"`
	ConnectedPeers   int                `json:"connected_peers"`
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
	return Status{
		DeviceID:         cfg.DeviceID,
		Platform:         b.app.Platform().Name(),
		ActiveController: b.app.Session().ActiveController(),
		ConnectedPeers:   len(connected),
		LinkState:        link,
		HandoffMode:      state.Mode,
		HandoffTarget:    state.Target,
		HandoffPath:      state.Path,
		LayoutVersion:    cfg.LayoutVersion,
		Monitors:         append([]topology.Monitor(nil), cfg.Monitors...),
	}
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
