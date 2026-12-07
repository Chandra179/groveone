GO ?= go
GOLANGCI_LINT ?= golangci-lint
NPM ?= npm
PODMAN ?= podman

BINARY ?= bin/lux-server
APP_ENVIRONMENT ?= dev
BADGER_DIR ?= lux

.PHONY: all build run test lint fmt tidy verify migrate-up podman-build \
	web-install web-dev web-build web-lint web-typecheck

all: verify lint test build

build:
	@mkdir -p "$(dir $(BINARY))"
	CGO_ENABLED=0 $(GO) build -trimpath -o "$(BINARY)" ./server/cmd/groveone

run:
	APP_ENVIRONMENT="$(APP_ENVIRONMENT)" BADGER_DIR="$(BADGER_DIR)" $(GO) run ./server/cmd/groveone

test:
	$(GO) test -short -race -count=1 ./...

bench:
	$(GO) test -run '^$$' -bench . -benchmem -benchtime=2s -count=1 ./server/internal/inventory ./server/internal/checkout

lint:
	$(GOLANGCI_LINT) run ./...

fmt:
	gofmt -w $$(find server -type f -name '*.go' -print)

tidy:
	$(GO) mod tidy

verify:
	$(GO) mod verify

migrate-up:
	$(GO) run ./server/cmd/migrate

podman-build:
	$(PODMAN) build -t lux-server .

web-install:
	$(NPM) --prefix web ci

web-dev:
	$(NPM) --prefix web run dev

web-build:
	$(NPM) --prefix web run build

web-lint:
	$(NPM) --prefix web run lint

web-typecheck:
	$(NPM) --prefix web run typecheck
