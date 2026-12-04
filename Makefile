.PHONY: install uninstall install-skill uninstall-skill build test tidy

BINDIR ?= $(HOME)/.local/bin
SKILLDIR ?= $(HOME)/.agents/skills/reed
SKILLDIR_CLEAN := $(patsubst %/,%,$(SKILLDIR))

install:
	mkdir -p "$(BINDIR)"
	go build -trimpath -ldflags="-s -w" -o "$(BINDIR)/reed" ./cmd/reed

uninstall:
	rm -f "$(BINDIR)/reed"

install-skill:
	rm -rf "$(SKILLDIR_CLEAN)"
	mkdir -p "$(dir $(SKILLDIR_CLEAN))"
	cp -R ./skills/reed "$(SKILLDIR_CLEAN)"

uninstall-skill:
	rm -rf "$(SKILLDIR_CLEAN)"

build: install

test:
	go vet ./...
	go test -v -race ./tests/...

tidy:
	go mod tidy
