.PHONY: build build-daemon ci clean demo dist docker-suite doctor fmt fmt-check fuzz gate help image image-check image-multi image-ssh install lint mascot mem record run screens test test-all test-integration test-race test-timing uninstall

# The version stamped into main.version (`seagull -version`): the git describe
# of the checkout, or dev outside a git checkout.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# Go's build and test cache for this project only: make clean empties it
# without touching other projects (~/.cache/go-build is shared by all of
# them). Override on the command line, e.g. make ci GOCACHE=$$(go env GOCACHE).
GOCACHE := $(CURDIR)/.cache/go-build
export GOCACHE

# Where make install/uninstall place the binary: ~/bin by default (on PATH).
BINDIR ?= $(HOME)/bin

# Config the run target launches with: seagull.yaml here when there is one.
# Empty = the binary's own lookup ($SEAGULL_CONFIG, ~/.config/seagull/config.yaml,
# /etc/seagull/config.yaml).
CONFIG ?= $(wildcard seagull.yaml)

# Hermetic tiers run with a throwaway HOME (and XDG dirs), so no test can
# write to the real ~/.config or ~/.local/state. Go's own dirs are pinned
# first, so the module cache is still found and nothing downloads.
SANDBOX = h=$$(mktemp -d -t seagull-test-XXXXXX) && trap 'rm -rf "$$h"' EXIT && \
	export GOMODCACHE=$$(go env GOMODCACHE) GOPATH=$$(go env GOPATH) GOENV=$$(go env GOENV) \
	HOME=$$h XDG_CONFIG_HOME=$$h/config XDG_STATE_HOME=$$h/state \
	XDG_DATA_HOME=$$h/data XDG_CACHE_HOME=$$h/cache &&

# The default target: list the targets with their one-line descriptions
# (the `## ` comment after each target name).
.DEFAULT_GOAL := help

build: ## Build bin/seagull (static: CGO_ENABLED=0, smaller RSS)
	CGO_ENABLED=0 go build -ldflags "-X main.version=$(VERSION)" -o bin/seagull ./cmd/seagull

build-daemon: ## Build bin/seagull-daemon: the same commands without the TUI (smaller)
	CGO_ENABLED=0 go build -tags notui -ldflags "-s -w -X main.version=$(VERSION)" -o bin/seagull-daemon ./cmd/seagull

ci: fmt-check lint test ## The gate: fmt-check, vet, hermetic tests (no build)

clean: ## Remove bin/, dist/ and this project's Go cache (.cache/)
	rm -rf bin/ dist/ .cache/

screens: ## Retake the README screenshots on the mock runtime (needs vhs and a Nerd Font)
	@scripts/screens.sh

demo: build ## Build, then run the TUI against the mock runtime (no docker)
	@scripts/demo.sh

# The files of a release (the release workflow), which scripts/install.sh
# downloads: the full build per platform, the daemon for Linux, and checksums.
DIST_FULL := linux-amd64 linux-arm64 darwin-amd64 darwin-arm64
DIST_DAEMON := linux-amd64 linux-arm64

dist: ## Build the release files into dist/
	rm -rf dist && mkdir dist
	@set -e; for p in $(DIST_FULL); do echo "seagull-$$p"; CGO_ENABLED=0 GOOS=$${p%-*} GOARCH=$${p#*-} \
		go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o dist/seagull-$$p ./cmd/seagull; done; \
	for p in $(DIST_DAEMON); do echo "seagull-daemon-$$p"; CGO_ENABLED=0 GOOS=$${p%-*} GOARCH=$${p#*-} \
		go build -trimpath -tags notui -ldflags "-s -w -X main.version=$(VERSION)" -o dist/seagull-daemon-$$p ./cmd/seagull; done
	cp scripts/install.sh dist/
	cd dist && { sha256sum * 2>/dev/null || shasum -a 256 *; } > ../.SHA256SUMS && mv ../.SHA256SUMS SHA256SUMS

doctor: ## Read-only dependency check: build/runtime/services, met vs floor
	@scripts/doctor.sh

fmt: ## Format the code with gofmt
	gofmt -s -w .

fmt-check: ## Fail if any file needs gofmt
	@files="$$(gofmt -l .)" || exit 1; if [ -n "$$files" ]; then echo "Files needing gofmt:"; echo "$$files"; exit 1; fi

# The pre-tag gate: the ci gate, every test tier, and a build.
gate: ci test-all build ## ci + test-all + build (pre-tag)

help: ## Show this list of targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "  \033[36m%-18s\033[0m %s\n", $$1, $$2}' $(MAKEFILE_LIST)

# Container image (deploy/container). PLATFORM picks the target, e.g.
# linux/arm64: Go cross-compiles, so no emulation is needed.
PLATFORM ?=

image-ssh: ## Build the ssh container's image seagull-ssh:latest (needs docker)
	docker build --provenance=false $(if $(PLATFORM),--platform "$(PLATFORM)") -t seagull-ssh:latest deploy/container/ssh

image: ## Build the container image seagull:latest and :VERSION (needs docker)
	docker build --provenance=false -f deploy/container/Dockerfile --build-arg VERSION="$(VERSION)" \
		$(if $(PLATFORM),--platform "$(PLATFORM)") -t seagull:latest -t "seagull:$(VERSION)" .

image-check: image image-ssh ## Build both images, start them and log in to the ssh one (needs docker)
	@scripts/image-check.sh "seagull:$(VERSION)" seagull-ssh:latest "$(VERSION)"

# What CI runs on a release tag (the release workflow). PUSH=1 publishes;
# without it the build is only a check. Only the highest stable version of the
# tags on origin moves :latest: not a pre-release (v1.2.3-rc1), and not a later
# fix of an older version. No provenance: it would record the repo's address in the image.
IMAGE ?= seagull
PLATFORMS ?= linux/amd64,linux/arm64

image-multi: ## Build both images for PLATFORMS; PUSH=1 publishes them to IMAGE and IMAGE-ssh
	@set -e; latest=; \
	if [ -n "$(PUSH)" ] && echo "$(VERSION)" | grep -Eqx 'v[0-9]+\.[0-9]+\.[0-9]+'; then \
		tags=$$(git ls-remote --tags origin); \
		newest=$$({ echo "$$tags" | sed -n 's#.*refs/tags/\(v[0-9]*\.[0-9]*\.[0-9]*\)$$#\1#p'; echo "$(VERSION)"; } | sort -V | tail -n 1); \
		[ "$$newest" != "$(VERSION)" ] || latest=1; \
	fi; \
	set -x; \
	docker buildx build --provenance=false -f deploy/container/Dockerfile \
		--build-arg VERSION="$(VERSION)" --platform "$(PLATFORMS)" \
		-t "$(IMAGE):$(VERSION)" $${latest:+-t "$(IMAGE):latest"} \
		$(if $(PUSH),--push,--output type=cacheonly) .; \
	docker buildx build --provenance=false --platform "$(PLATFORMS)" \
		-t "$(IMAGE)-ssh:$(VERSION)" $${latest:+-t "$(IMAGE)-ssh:latest"} \
		$(if $(PUSH),--push,--output type=cacheonly) deploy/container/ssh

install: build ## Build, then install bin/seagull into ~/bin
	mkdir -p -- "$(DESTDIR)$(BINDIR)"
	install -m 0755 bin/seagull "$(DESTDIR)$(BINDIR)/seagull"

lint: ## Run go vet, with the notui tag too (the daemon build)
	go vet ./...
	go vet -tags notui ./cmd/seagull ./internal/setup

# Dev only: draws the gull's pixel grids (GRIDS file) in the TUI renderer, to
# judge a new hat before it goes into internal/tui/mascot.go. Not in build.
GRIDS ?= cmd/mascot-preview/current.txt

mascot: ## Preview gull grids in the TUI renderer (dev only; GRIDS=file)
	go run ./cmd/mascot-preview -grids "$(GRIDS)"

# Memory of a daemon and an attached TUI (scripts/mem.sh); MEM passes its args,
# e.g. make mem MEM="-events 200 2 20 100". Not part of ci.
MEM ?=

mem: ## Measure daemon and TUI memory on the mock runtime (MEM="-events K N...")
	@scripts/mem.sh $(MEM)

# Runs the recorder (test/scenarios/recorded_test.go) in a throwaway docker:dind
# container, so a recording holds nothing of this host, and replaces the
# recording of that major version. RECORD picks the docker version.
RECORD ?= 29

record: ## Record a real daemon's answers for the quick tests (RECORD=29; needs docker)
	@set -e; d=$$(mktemp -d -t seagull-record-XXXXXX); n=$$(basename "$$d"); \
	trap 'docker rm -f -v "$$n" >/dev/null 2>&1 || true; rm -rf "$$d"' EXIT; \
	trap 'exit 1' INT TERM; \
	CGO_ENABLED=0 GOOS=linux GOARCH=$$(docker version --format '{{.Server.Arch}}') \
		go test -c -o "$$d/scenarios.test" ./test/scenarios; \
	docker run -d --privileged --name "$$n" docker:$(RECORD)-dind >/dev/null; \
	i=0; until docker exec "$$n" docker info >/dev/null 2>&1; do \
		i=$$((i+1)); [ $$i -lt 60 ] || { echo "the daemon in $$n did not start" >&2; exit 1; }; sleep 1; done; \
	docker cp "$$d/scenarios.test" "$$n:/scenarios.test"; \
	docker exec -e SEAGULL_RECORD=1 -w / "$$n" /scenarios.test -test.run '^TestRecordDocker$$' -test.v; \
	rm -rf test/scenarios/testdata/recorded/$(RECORD).*; mkdir -p test/scenarios/testdata/recorded; \
	docker cp "$$n:/testdata/recorded/." test/scenarios/testdata/recorded/

run: build ## Build, then launch the TUI on a config you can read, else the mock demo
	@if [ -n "$(CONFIG)" ]; then exec ./bin/seagull -config "$(CONFIG)"; fi; \
	if [ -n "$$SEAGULL_CONFIG" ]; then exec ./bin/seagull; fi; \
	for f in "$${XDG_CONFIG_HOME:-$$HOME/.config}/seagull/config.yaml" /etc/seagull/config.yaml; do \
		if [ -r "$$f" ]; then exec ./bin/seagull; fi; \
	done; \
	echo "no config this user can read: running the mock demo (CONFIG=FILE or seagull init for a real one)" >&2; \
	exec scripts/demo.sh

# Hermetic tier: unit tests plus the full mock-runtime suite. `-short` skips
# the docker conformance suite — no daemon, no network, no artifacts.
test: ## Run hermetic tests: unit + mock scenarios, both builds (no docker needed)
	@$(SANDBOX) go test -short ./... -count=1 && go test -short -tags notui ./cmd/seagull ./internal/setup -count=1

# The pre-merge gate: hermetic tier plus every test-* tier.
test-all: test test-integration test-race test-timing ## test + every test-* tier

# Real-daemon conformance: the same scenarios against actual docker.
test-integration: ## Run the docker conformance suite (needs a docker daemon)
	go test ./test/... -run TestScenariosDocker -count=1 -timeout 600s

# Every test that needs a daemon, run inside containers on it: what CI runs
# before a release publishes. See scripts/docker-suite.sh, SWEEP included.
docker-suite: ## Run all real-Docker tests in containers on the local daemon
	@SWEEP="$(SWEEP)" scripts/docker-suite.sh

# The concurrency tests (per-app guard, store copies) only fail under the race
# detector, so the gate runs them with it, and CI in a job of its own; make ci
# stays fast. The detector needs cgo and a C compiler.
test-race: ## Run hermetic tests under the race detector (part of gate)
	@$(SANDBOX) CGO_ENABLED=1 go test -race -short ./... -count=1

# Complexity guards that measure wall-clock time: -short skips them (a loaded
# machine fails ratios), so the gate runs them alone, nothing in parallel.
test-timing: ## Run the wall-clock complexity tests (part of gate)
	@$(SANDBOX) go test ./internal/sync/ -run 'Linear$$' -count=1 -p 1

# Fuzz targets of the compose parser and of the draft page's mask, one after the
# other, FUZZTIME each. Not in ci: the seeds already run there as plain tests. A
# failing input is saved under the package's testdata/fuzz and then runs as a seed in ci. Minimising is
# bounded: by default Go spends most of a short run on it.
FUZZTIME ?= 20s

fuzz: ## Fuzz the compose parser and the diff mask: each target for FUZZTIME (not in ci)
	@$(SANDBOX) go test ./internal/manifest -run '^$$' -fuzz '^FuzzParseCompose$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x
	@$(SANDBOX) go test ./internal/manifest -run '^$$' -fuzz '^FuzzParseDotEnv$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x
	@$(SANDBOX) go test ./internal/manifest -run '^$$' -fuzz '^FuzzInterpolate$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x
	@$(SANDBOX) go test ./internal/tui -run '^$$' -fuzz '^FuzzComposeMaskCuts$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x
	@$(SANDBOX) go test ./internal/tui -run '^$$' -fuzz '^FuzzComposeMaskYAML$$' -fuzztime $(FUZZTIME) -fuzzminimizetime 10x

uninstall: ## Remove the installed binary from ~/bin
	rm -f -- "$(DESTDIR)$(BINDIR)/seagull"
