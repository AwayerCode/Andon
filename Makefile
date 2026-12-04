.PHONY: install uninstall build dist clean test tidy

BINDIR ?= $(HOME)/.local/bin
DISTDIR ?= dist
PKG_SHARED := github.com/AwayerCode/ReedHarness/internal/shared
VERSION ?= $(shell git describe --tags --exact-match 2>/dev/null || echo dev)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X $(PKG_SHARED).Version=$(VERSION) -X $(PKG_SHARED).Commit=$(COMMIT) -X $(PKG_SHARED).Date=$(DATE)

install:
	mkdir -p "$(BINDIR)"
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o "$(BINDIR)/reed" ./cmd/reed

uninstall:
	rm -f "$(BINDIR)/reed"

build: install

dist:
	@set -eu; \
	rm -rf "$(DISTDIR)"; \
	mkdir -p "$(DISTDIR)"; \
	dist_abs="$$(cd "$(DISTDIR)" && pwd)"; \
	stage_root="$$(mktemp -d)"; \
	trap 'rm -rf "$$stage_root"' EXIT; \
	for target in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64 windows/amd64 windows/arm64; do \
		os="$${target%/*}"; \
		arch="$${target#*/}"; \
		stage="$$stage_root/$${os}_$${arch}"; \
		mkdir -p "$$stage"; \
		cp README.md LICENSE "$$stage/"; \
		if [ "$$os" = "windows" ]; then \
			echo "Building reed_$(VERSION)_$${os}_$${arch}.zip..."; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="$(LDFLAGS)" -o "$$stage/reed.exe" ./cmd/reed; \
			(cd "$$stage" && zip -q "$$dist_abs/reed_$(VERSION)_$${os}_$${arch}.zip" reed.exe README.md LICENSE); \
		else \
			echo "Building reed_$(VERSION)_$${os}_$${arch}.tar.gz..."; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="$(LDFLAGS)" -o "$$stage/reed" ./cmd/reed; \
			chmod 0755 "$$stage/reed"; \
			tar -C "$$stage" -czf "$$dist_abs/reed_$(VERSION)_$${os}_$${arch}.tar.gz" reed README.md LICENSE; \
		fi; \
	done; \
	( \
		cd "$$dist_abs"; \
		if command -v sha256sum >/dev/null 2>&1; then \
			LC_ALL=C sha256sum reed_*.tar.gz reed_*.zip > SHA256SUMS; \
		else \
			LC_ALL=C shasum -a 256 reed_*.tar.gz reed_*.zip > SHA256SUMS; \
		fi; \
	); \
	echo "Generated release artifacts in $(DISTDIR)/:"; \
	ls -la "$(DISTDIR)"

clean:
	rm -rf "$(DISTDIR)"

test:
	go vet ./...
	go test -v -race ./tests/...

tidy:
	go mod tidy
