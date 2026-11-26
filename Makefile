# Kalico — job-engine

BINARY    := job-engine
MODULE    := github.com/httpepo/kalico
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS   := -s -w -X $(MODULE)/internal/cli.version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

# Pure-Go builds everywhere: single static binary, no Xcode/C toolchain needed.
export CGO_ENABLED := 0

.DEFAULT_GOAL := build
.PHONY: help build build-all run test vet fmt check tidy clean

help: ## List the available targets
	@awk 'BEGIN {FS = ":.*## "} /^[a-zA-Z_-]+:.*## / {printf "  %-10s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build bin/job-engine for this machine
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BINARY) ./cmd/job-engine

build-all: ## Cross-compile for macOS (arm64, amd64) and Linux (amd64, arm64)
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "-> bin/$(BINARY)-$$os-$$arch"; \
		GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o bin/$(BINARY)-$$os-$$arch ./cmd/job-engine || exit 1; \
	done

run: build ## Build and run, e.g. make run ARGS="collect"
	./bin/$(BINARY) $(ARGS)

test: ## Run the unit tests
	go test ./...

vet: ## Run go vet
	go vet ./...

fmt: ## Format the code with gofmt
	gofmt -s -w .

check: ## CI gate: formatting, vet and tests
	@test -z "$$(gofmt -s -l .)" || { echo "gofmt needed:"; gofmt -s -l .; exit 1; }
	go vet ./...
	go test ./...

tidy: ## Sync go.mod/go.sum with the imports (run once after cloning)
	go mod tidy

clean: ## Remove build output
	rm -rf bin/
