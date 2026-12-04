.PHONY: install uninstall build dist clean test tidy

BINDIR ?= $(HOME)/.local/bin
DISTDIR ?= dist
PKG_SHARED := github.com/AwayerCode/Andon/source/shared
VERSION ?= $(shell tag=$$(git describe --tags --exact-match 2>/dev/null); if [ -n "$$tag" ]; then echo "$$tag"; else base=$$(git describe --tags --abbrev=0 2>/dev/null); if [ -n "$$base" ]; then count=$$(git rev-list --count "$$base..HEAD" 2>/dev/null || echo 0); echo "$${base}+dev.$${count}"; else echo dev; fi; fi)
COMMIT ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
DATE ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS := -s -w -X $(PKG_SHARED).Version=$(VERSION) -X $(PKG_SHARED).Commit=$(COMMIT) -X $(PKG_SHARED).Date=$(DATE)

install:
	mkdir -p "$(BINDIR)"
	CGO_ENABLED=0 go build -trimpath -ldflags="$(LDFLAGS)" -o "$(BINDIR)/andon" ./source

uninstall:
	rm -f "$(BINDIR)/andon"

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
			echo "Building andon_$(VERSION)_$${os}_$${arch}.zip..."; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="$(LDFLAGS)" -o "$$stage/andon.exe" ./source; \
			(cd "$$stage" && zip -q "$$dist_abs/andon_$(VERSION)_$${os}_$${arch}.zip" andon.exe README.md LICENSE); \
		else \
			echo "Building andon_$(VERSION)_$${os}_$${arch}.tar.gz..."; \
			CGO_ENABLED=0 GOOS="$$os" GOARCH="$$arch" go build -trimpath -ldflags="$(LDFLAGS)" -o "$$stage/andon" ./source; \
			chmod 0755 "$$stage/andon"; \
			tar -C "$$stage" -czf "$$dist_abs/andon_$(VERSION)_$${os}_$${arch}.tar.gz" andon README.md LICENSE; \
		fi; \
	done; \
	( \
		cd "$$dist_abs"; \
		if command -v sha256sum >/dev/null 2>&1; then \
			LC_ALL=C sha256sum andon_*.tar.gz andon_*.zip > SHA256SUMS; \
		else \
			LC_ALL=C shasum -a 256 andon_*.tar.gz andon_*.zip > SHA256SUMS; \
		fi; \
	); \
	echo "Generated release artifacts in $(DISTDIR)/:"; \
	ls -la "$(DISTDIR)"

clean:
	rm -rf "$(DISTDIR)"

test:
	go vet ./...
	go test -v -race -timeout 2m ./tests/...

tidy:
	go mod tidy
