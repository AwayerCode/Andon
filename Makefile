.PHONY: install uninstall install-skill uninstall-skill build test tidy

BINDIR ?= $(HOME)/.local/bin
SKILLS_DIR ?=
REED_SKILLS := reed-manage reed-design reed-implement reed-ci reed-review

install:
	mkdir -p "$(BINDIR)"
	go build -trimpath -ldflags="-s -w" -o "$(BINDIR)/reed" ./cmd/reed

uninstall:
	rm -f "$(BINDIR)/reed"

install-skill:
	@if [ -z "$(strip $(SKILLS_DIR))" ]; then \
		echo "error: 请显式指定目标目录 SKILLS_DIR=<target-project>/.agents/skills（不默认写入 ~/.agents/skills/）" >&2; \
		exit 1; \
	fi
	@target="$(SKILLS_DIR)"; \
	while [ "$$target" != "/" ] && [ "$${target%/}" != "$$target" ]; do target="$${target%/}"; done; \
	if [ -z "$$target" ] || [ "$$target" = "/" ]; then \
		echo "error: 非法的 SKILLS_DIR: $(SKILLS_DIR)" >&2; \
		exit 1; \
	fi; \
	mkdir -p "$$target"; \
	for s in $(REED_SKILLS); do \
		rm -rf "$$target/$$s"; \
		cp -R "./skills/$$s" "$$target/$$s"; \
	done

uninstall-skill:
	@if [ -z "$(strip $(SKILLS_DIR))" ]; then \
		echo "error: 请显式指定目标目录 SKILLS_DIR=<target-project>/.agents/skills（严禁对根目录执行批量删除）" >&2; \
		exit 1; \
	fi
	@target="$(SKILLS_DIR)"; \
	while [ "$$target" != "/" ] && [ "$${target%/}" != "$$target" ]; do target="$${target%/}"; done; \
	if [ -z "$$target" ] || [ "$$target" = "/" ]; then \
		echo "error: 非法的 SKILLS_DIR: $(SKILLS_DIR)" >&2; \
		exit 1; \
	fi; \
	for s in $(REED_SKILLS); do \
		rm -rf "$$target/$$s"; \
	done

build: install

test:
	go vet ./...
	go test -v -race ./tests/...

tidy:
	go mod tidy
