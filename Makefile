.PHONY: install uninstall build test tidy

BINDIR ?= $(HOME)/.local/bin
PKG_SHARED := github.com/AwayerCode/ReedHarness/internal/shared
VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X $(PKG_SHARED).Version=$(VERSION) -X $(PKG_SHARED).Commit=$(COMMIT) -X $(PKG_SHARED).Date=$(DATE)

install:
	mkdir -p "$(BINDIR)"
	go build -trimpath -ldflags="$(LDFLAGS)" -o "$(BINDIR)/reed" ./cmd/reed

uninstall:
	rm -f "$(BINDIR)/reed"

build: install

test:
	go vet ./...
	go test -v -race ./tests/...

tidy:
	go mod tidy
