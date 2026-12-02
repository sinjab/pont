.DEFAULT_GOAL := help

.PHONY: *

BINARY := pont
BUILD_DIR := ./dist
CMD_DIR := ./cmd/pont

help: ## Display this help message
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z\/_%-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

build: ## Build binary with CGO for SQLite FTS5
	CGO_ENABLED=1 go build -tags sqlite_fts5 -o $(BUILD_DIR)/$(BINARY) $(CMD_DIR)

install: build ## Install binary to GOPATH/bin
	cp $(BUILD_DIR)/$(BINARY) $(GOPATH)/bin/$(BINARY)

run: ## Run a command (CMD="chats --limit 5")
	CGO_ENABLED=1 go run -tags sqlite_fts5 $(CMD_DIR) $(CMD)

dev: build ## Build and run a command (CMD="chats --limit 5")
	$(BUILD_DIR)/$(BINARY) $(CMD)

deps: ## Sync dependencies
	go mod tidy
	go mod download

##@ Testing/Linting

can-release: lint vet test ## Run all CI checks (lint + vet + every module's tests)

lint: ## golangci-lint — core, then the sibling modules (consult 25072D24 §6.5: sibling lint debt was invisible)
	golangci-lint run
	cd teams && golangci-lint run
	cd meta && golangci-lint run

vet: ## go vet across every module
	go vet -tags sqlite_fts5 ./...
	cd teams && go vet ./...
	cd meta && go vet ./...

fmt: ## Format code
	go fmt ./...
	goimports -w .

test: test-teams ## Run all tests (pont core + teams sibling)
	CGO_ENABLED=1 go test -tags sqlite_fts5 -v ./...

##@ Utilities

set-version: ## Set version (VERSION=x.x.x)
	@if [ -z "$(VERSION)" ]; then echo "Usage: make set-version VERSION=x.x.x"; exit 1; fi
	sed -i.bak 's/version = "[^"]*"/version = "$(VERSION)"/' internal/cli/root.go && rm internal/cli/root.go.bak

clean: ## Clean build artifacts
	rm -rf $(BUILD_DIR)
	go clean

build-meta: ## Build the meta (FB Messenger + IG DMs) companion binary
	cd meta && go build -o ../dist/pont-meta ./cmd/metactl

build-teams: ## Build the teams (Microsoft Teams chats) companion binary
	cd teams && go build -o ../dist/teamsctl ./cmd/teamsctl

test-teams: ## Run the teams module tests
	cd teams && go test ./...
