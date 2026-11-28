VERSION ?= 2.0.0
GO ?= go
SUDO ?= sudo

.PHONY: help build build-linux build-windows install install-linux install-windows run test live-x11 live-wayland smoke-windows clean

help:
	@echo "CrossMouse targets:"
	@echo "  make test             - run the Go test suite"
	@echo "  make build            - build the binary for this OS into dist/"
	@echo "  make build-linux      - build a .deb (requires dpkg-deb)"
	@echo "  make build-windows    - build crossmouse.exe (Windows or cross-compile)"
	@echo "  make install-linux    - build and install the .deb (SUDO=$(SUDO))"
	@echo "  make install-windows  - build and install to LOCALAPPDATA (Windows)"
	@echo "  make run              - run from the source tree"
	@echo "  make live-x11         - run X11 live injection, capture and clipboard tests"
	@echo "  make live-wayland     - run Wayland portal live tests when a session bus exists"
	@echo "  make smoke-windows    - build and smoke-test the Windows CLI (Windows/CI)"
	@echo "  make clean            - remove build artifacts"

test:
	$(GO) test ./...

live-x11:
	./scripts/live-x11.sh

live-wayland:
	./scripts/live-wayland.sh

smoke-windows:
	powershell -ExecutionPolicy Bypass -NoProfile -File packaging/smoke-windows.ps1

build:
	mkdir -p dist
	$(GO) build -o dist/crossmouse ./cmd/crossmouse

build-linux:
	./packaging/build-deb.sh $(VERSION)

build-windows:
	powershell -ExecutionPolicy Bypass -NoProfile -File packaging/build-windows.ps1

install: build-linux
	$(SUDO) dpkg -i dist/crossmouse_$(VERSION)_amd64.deb

install-linux: install

install-windows: build-windows
	powershell -ExecutionPolicy Bypass -NoProfile -File packaging/install-windows.ps1

run:
	$(GO) run ./cmd/crossmouse $(ARGS)

clean:
	rm -rf dist .deb-build
