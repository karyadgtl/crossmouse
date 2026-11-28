// Package main is the CrossMouse command line entry point.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/karyadgtl/crossmouse/internal/app"
	"github.com/karyadgtl/crossmouse/internal/config"
	"github.com/karyadgtl/crossmouse/internal/debuglog"
	"github.com/karyadgtl/crossmouse/internal/discovery"
	"github.com/karyadgtl/crossmouse/internal/platform"
)

const version = "2.0.0"

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "crossmouse:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("crossmouse", flag.ContinueOnError)
	configPath := flags.String("config", "", "path to config.json")
	initConfig := flags.Bool("init", false, "write a new config file and exit")
	check := flags.Bool("check", false, "validate the config and local platform, then exit")
	printLayout := flags.Bool("print-layout", false, "print the configured monitor graph as JSON, then exit")
	debug := flags.Bool("debug", false, "write debug.log beside the config file")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *showVersion {
		fmt.Println(version)
		return nil
	}
	path, err := resolvePath(*configPath)
	if err != nil {
		return err
	}
	if *initConfig {
		return initConfigFile(path)
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if *debug {
		cfg.Debug = true
	}
	if *check {
		return checkConfig(cfg)
	}
	if *printLayout {
		data, err := json.MarshalIndent(cfg.Layout(), "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}

	plat, err := platform.New()
	if err != nil {
		return err
	}
	service := discovery.Service{DeviceID: cfg.DeviceID, Port: cfg.ListenPort, LayoutVersion: cfg.LayoutVersion}
	finder, err := discovery.New(service)
	if err != nil {
		_ = plat.Close()
		return err
	}
	application, err := app.New(cfg, path, plat, finder)
	if err != nil {
		_ = finder.Close()
		_ = plat.Close()
		return err
	}
	if cfg.Debug {
		logger, err := debuglog.New(filepath.Join(filepath.Dir(path), "debug.log"))
		if err != nil {
			_ = application.Close()
			return err
		}
		application.SetLogger(logger)
		defer func() { _ = logger.Close() }()
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	fmt.Printf("CrossMouse %s: %s on %s, monitors %v\n", version, cfg.DeviceID, plat.Name(), cfg.MonitorIDs())
	err = application.Run(ctx)
	_ = finder.Close()
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func resolvePath(path string) (string, error) {
	if path != "" {
		absolute, err := filepath.Abs(path)
		if err != nil {
			return "", err
		}
		return absolute, nil
	}
	return config.DefaultPath()
}

func initConfigFile(path string) error {
	if _, err := os.Stat(path); err == nil {
		return fmt.Errorf("config %s already exists", path)
	} else if !os.IsNotExist(err) {
		return err
	}
	cfg, err := config.Generate()
	if err != nil {
		return err
	}
	if err := config.Save(path, cfg); err != nil {
		return err
	}
	fmt.Printf("wrote %s\n", path)
	fmt.Printf("device id %s; copy the shared secret from the file to every device\n", cfg.DeviceID)
	return nil
}

func checkConfig(cfg *config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	plat, err := platform.New()
	if err != nil {
		return err
	}
	defer func() { _ = plat.Close() }()
	live, err := plat.ScreenLayout()
	if err != nil {
		return err
	}
	if err := cfg.ValidateGeometry(live.Monitors); err != nil {
		return err
	}
	fmt.Printf("config OK: device %s, platform %s, %d monitor(s), clipboard %t\n", cfg.DeviceID, plat.Name(), len(cfg.Monitors), cfg.Clipboard)
	return nil
}
