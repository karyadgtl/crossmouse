// Package config owns the JSON configuration, secret generation and
// validation against live monitor geometry.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/karyadgtl/crossmouse/internal/topology"
)

const (
	DefaultPort = 52800
	FileName    = "config.json"
)

// Config is shared across platforms. The secret is a shared network secret,
// not a per-device key; device IDs are generated locally.
type Config struct {
	DeviceID      string             `json:"device_id"`
	Secret        string             `json:"secret"`
	ListenPort    int                `json:"listen_port"`
	LayoutVersion uint64             `json:"layout_version"`
	Monitors      []topology.Monitor `json:"monitors"`
	Neighbors     topology.Map       `json:"neighbors"`
	Clipboard     bool               `json:"clipboard"`
	Debug         bool               `json:"debug"`
	PanicHotkey   string             `json:"panic_hotkey"`
	PortalToken   string             `json:"portal_token,omitempty"`
}

func DefaultPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("user config dir: %w", err)
	}
	return filepath.Join(dir, "crossmouse", FileName), nil
}

func Generate() (*Config, error) {
	idBytes := make([]byte, 8)
	if _, err := rand.Read(idBytes); err != nil {
		return nil, err
	}
	secretBytes := make([]byte, 32)
	if _, err := rand.Read(secretBytes); err != nil {
		return nil, err
	}
	return &Config{
		DeviceID:    "cm-" + hex.EncodeToString(idBytes),
		Secret:      base64.RawURLEncoding.EncodeToString(secretBytes),
		ListenPort:  DefaultPort,
		Clipboard:   true,
		PanicHotkey: "ctrl+alt+shift+q",
	}, nil
}

// Load reads path (or the default path when empty). A missing file is created
// with a generated ID and shared secret on first run.
func Load(path string) (*Config, error) {
	if path == "" {
		var err error
		path, err = DefaultPath()
		if err != nil {
			return nil, err
		}
	}
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		cfg, genErr := Generate()
		if genErr != nil {
			return nil, genErr
		}
		if saveErr := Save(path, cfg); saveErr != nil {
			return nil, saveErr
		}
		return cfg, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	cfg := &Config{}
	if err := json.Unmarshal(data, cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.applyDefaults()
	return cfg, nil
}

func (c *Config) applyDefaults() {
	if c.ListenPort == 0 {
		c.ListenPort = DefaultPort
	}
	if c.LayoutVersion == 0 {
		c.LayoutVersion = 1
	}
	if c.PanicHotkey == "" {
		c.PanicHotkey = "ctrl+alt+shift+q"
	}
	if c.Neighbors == nil {
		c.Neighbors = topology.Map{}
	}
}

func (c *Config) Layout() topology.Layout {
	return topology.Layout{Version: c.LayoutVersion, Monitors: c.Monitors, Neighbors: c.Neighbors}
}

// Validate checks static schema rules.
func (c *Config) Validate() error {
	c.applyDefaults()
	if strings.TrimSpace(c.DeviceID) == "" {
		return fmt.Errorf("device_id is required (delete it to regenerate)")
	}
	if strings.ContainsAny(c.DeviceID, " \t\r\n") {
		return fmt.Errorf("device_id must not contain whitespace")
	}
	if len(c.Secret) < 16 {
		return fmt.Errorf("secret must be at least 16 characters")
	}
	if c.ListenPort < 1 || c.ListenPort > 65535 {
		return fmt.Errorf("listen_port must be between 1 and 65535")
	}
	if c.LayoutVersion == 0 {
		return fmt.Errorf("layout_version must be positive")
	}
	return c.Layout().Validate(c.DeviceID)
}

// ValidateGeometry checks the configured monitors against what the current
// platform reports. Missing monitors are adopted from the live layout.
func (c *Config) ValidateGeometry(live []topology.Monitor) error {
	c.applyDefaults()
	if len(live) == 0 {
		return fmt.Errorf("no live monitors detected")
	}
	for _, m := range live {
		if err := m.Valid(); err != nil {
			return fmt.Errorf("live monitor: %w", err)
		}
	}
	if len(c.Monitors) == 0 {
		c.Monitors = append([]topology.Monitor(nil), live...)
		return nil
	}
	if len(c.Monitors) != len(live) {
		return fmt.Errorf("configured %d monitors but platform reports %d", len(c.Monitors), len(live))
	}
	configured := make(map[string]topology.Monitor, len(c.Monitors))
	for _, m := range c.Monitors {
		configured[m.ID] = m
	}
	seen := make(map[string]bool)
	for _, m := range live {
		got, ok := configured[m.ID]
		if !ok {
			return fmt.Errorf("configured monitors are missing live monitor %q", m.ID)
		}
		seen[m.ID] = true
		if got.X != m.X || got.Y != m.Y || got.Width != m.Width || got.Height != m.Height ||
			got.Rotation != m.Rotation || got.Scale != m.Scale {
			return fmt.Errorf("monitor %q geometry changed: configured %+v, live %+v", m.ID, got, m)
		}
	}
	for id := range configured {
		if !seen[id] {
			return fmt.Errorf("configured monitor %q is not present on this platform", id)
		}
	}
	return nil
}

// Save writes a private, atomically replaced config file.
func Save(path string, cfg *Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return fmt.Errorf("create config dir: %w", err)
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	tmp, err := os.CreateTemp(filepath.Dir(path), ".crossmouse-config-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(name, path); err != nil {
		return err
	}
	return nil
}

// MonitorIDs is useful for error messages and CLI output.
func (c *Config) MonitorIDs() []string {
	ids := make([]string, 0, len(c.Monitors))
	for _, m := range c.Monitors {
		ids = append(ids, m.ID)
	}
	sort.Strings(ids)
	return ids
}
