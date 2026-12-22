# SPDX-License-Identifier: AGPL-3.0-or-later

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)

# Where the source of this build can be had, which the page tells its people.
# Whoever serves a changed fintan sets it to their own.
SOURCE ?= https://github.com/TaraTheStar/fintan

.PHONY: all web build third-party check test fmt vet lint fuzz e2e dev-cert clean

all: web build

# The web UI is built to static files and embedded in the binary.
web:
	cd web && npm ci --no-audit --no-fund
	find web/dist -mindepth 1 ! -name .gitkeep -delete
	cd web && npm run build

# Built without cgo so that the binary is static: it is also the forwarder a
# container's network traffic passes through, run from a bare directory.
build:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION) -X main.source=$(SOURCE)" -o bin/fintan ./cmd/fintan

# The licences of everything in the binary, for what is handed out with it.
third-party:
	./scripts/third-party.sh > THIRD-PARTY.txt

fmt:
	@test -z "$$(gofmt -l .)" || { gofmt -l .; echo "gofmt needed"; exit 1; }

vet:
	go vet ./...

# The second line is the tests the race detector cannot run under.
test:
	go test -race -count=1 ./...
	go test -count=1 -run TooMuchMemory ./internal/page ./internal/picture

check: fmt vet test

# Runs each fuzz target in turn for FUZZTIME. 'check' runs only their seeds;
# the nightly workflow runs them for longer, from the corpus earlier nights
# built up.
FUZZTIME ?= 30s
fuzz:
	./scripts/fuzz-targets.sh | while read -r pkg target; do \
		go test -run '^$$' -fuzz "^$$target\$$" -fuzztime $(FUZZTIME) $$pkg || exit 1; \
	done

# Needs golangci-lint, which 'check' does not: every finding is shown, and
# not the first fifty.
lint:
	golangci-lint run --max-issues-per-linter 0 --max-same-issues 0 ./...

# Drives the built binary in Chromium with a virtual passkey, against the
# localhost development certificate and a scripted model: once as a laptop,
# once with no certificate, and once at the width of a phone.
e2e: all dev-cert
	cd web && node e2e/run.mjs
	cd web && node e2e/run.mjs --plain
	cd web && FINTAN_E2E_VIEWPORT=412x915 node e2e/run.mjs

dev-cert:
	./scripts/dev-cert.sh dev

clean:
	rm -rf bin THIRD-PARTY.txt web/packages.txt
	find web/dist -mindepth 1 ! -name .gitkeep -delete
