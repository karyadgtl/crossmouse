package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/karyadgtl/crossmouse/internal/topology"
)

func TestGenerateValidateAndSave(t *testing.T) {
	cfg, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Monitors = []topology.Monitor{{ID: "main", Width: 1920, Height: 1080, Scale: 1}}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "config.json")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("config mode = %v, want 0600", info.Mode().Perm())
	}
	loaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.DeviceID != cfg.DeviceID || loaded.Secret != cfg.Secret {
		t.Fatal("loaded identity does not match saved identity")
	}
}

func TestValidateGeometryRejectsChangedMonitor(t *testing.T) {
	cfg, _ := Generate()
	cfg.Monitors = []topology.Monitor{{ID: "main", Width: 1920, Height: 1080, Scale: 1}}
	live := []topology.Monitor{{ID: "main", Width: 1280, Height: 720, Scale: 1}}
	if err := cfg.ValidateGeometry(live); err == nil {
		t.Fatal("changed monitor geometry was accepted")
	}
}
