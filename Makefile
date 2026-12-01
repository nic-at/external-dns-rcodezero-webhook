KIND_CLUSTER_NAME ?= rcodezero
export KIND_CLUSTER_NAME

BINARY    := external-dns-rcodezero-webhook
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
IMAGE     ?= ghcr.io/nic-at/$(BINARY):$(VERSION)
PLATFORMS ?= linux/amd64 linux/arm64
HOST_ARCH := $(shell go env GOARCH)

# The tests talk to the RcodeZero test system. Put RCODEZERO_API_TOKEN into
# .env or the environment.
-include .env
export RCODEZERO_API_TOKEN

.PHONY: help
help: ## Show this help
	@awk -F ':.*## ' '/^[a-zA-Z0-9_-]+:.*## /{printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

.PHONY: build
build: ## Build the binary for all PLATFORMS into bin/
	@for platform in $(PLATFORMS); do \
		os=$${platform%/*}; arch=$${platform#*/}; \
		echo "building bin/$${os}_$${arch}/$(BINARY)"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath \
			-ldflags "-s -w -X main.version=$(VERSION)" \
			-o bin/$${os}_$${arch}/$(BINARY) ./cmd/webhook || exit 1; \
	done

.PHONY: test
test: ## Run the tests (against the RcodeZero test system)
	go test -count=1 ./...

.PHONY: lint
lint: ## Check formatting and run go vet
	@test -z "$$(gofmt -l .)" || { echo "gofmt needed:"; gofmt -l .; exit 1; }
	go vet -tags e2e ./...

.PHONY: image
image: ## Build the container image for the local architecture
	$(MAKE) build PLATFORMS=linux/$(HOST_ARCH)
	docker build --build-arg TARGETARCH=$(HOST_ARCH) -t $(IMAGE) .

.PHONY: kind-up
kind-up: ## Create the kind test cluster (idempotent)
	./scripts/kind/up.sh

.PHONY: kind-down
kind-down: ## Delete the kind test cluster
	kind delete cluster --name $(KIND_CLUSTER_NAME)

.PHONY: e2e
e2e: kind-up ## Deploy external-dns with the webhook into kind and run the e2e tests (E2E_SCENARIOS="single alongside")
	./scripts/e2e/run.sh $(E2E_SCENARIOS)
