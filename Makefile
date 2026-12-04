# InferBraid build and quality gates.
MODULE                    := github.com/inferbraid/inferbraid
BIN_DIR                   := bin
CMD                       := ./cmd/inferbraid
BINARY                    := $(BIN_DIR)/inferbraid
GO                        ?= go
GOLANGCI                  ?= golangci-lint
BUF                       ?= buf
PROTOC_GEN_GO             ?= protoc-gen-go
PROTOC_GEN_GO_GRPC        ?= protoc-gen-go-grpc
GO_VERSION                ?= 1.26.0
GOLANGCI_LINT_VERSION     ?= 2.13.2
BUF_VERSION               ?= 1.47.2
PROTOC_GEN_GO_VERSION     ?= 1.36.10
PROTOC_GEN_GO_GRPC_VERSION ?= 1.5.1
GOTESTFLAGS               ?= -count=1
COVERPROFILE              ?= coverage.out

.PHONY: all help build build-mock artifacts artifacts-core artifacts-operator \
	test test-e2e test-contract test-store \
	test-integration test-compat test-operator test-k8s-e2e test-dashboard \
	test-upgrade test-perf race vet lint fmt fmt-check deps-check tidy generate \
	check-generated check-api proto-lint check-toolchain check-core \
	check-operator clean check ci version

all: check

help: ## Show targets
	@awk 'BEGIN {FS = ":.*##"; printf "Usage:\n  make <target>\n\nTargets:\n"} /^[a-zA-Z0-9_-]+:.*?##/ { printf "  %-14s %s\n", $$1, $$2 }' $(MAKEFILE_LIST)

build: ## Build inferbraid binary
	@mkdir -p $(BIN_DIR)
	$(GO) build -trimpath -ldflags "-s -w -X $(MODULE)/internal/version.Version=$$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o $(BINARY) $(CMD)

build-mock: ## Build mock OpenAI backend
	@mkdir -p $(BIN_DIR)
	$(GO) build -trimpath -o $(BIN_DIR)/mockopenai ./cmd/mockopenai

artifacts: artifacts-core artifacts-operator ## Build reproducible release artifacts

artifacts-core: ## Build the Core binary and checksum in dist/
	@GO="$(GO)" ./scripts/build-core-artifacts.sh

artifacts-operator: ## Build Operator artifacts when O-01 is implemented
	@if [ -f operator/Makefile ]; then \
		$(MAKE) -C operator artifacts; \
	else \
		echo "SKIP: artifacts-operator is not implemented; operator/Makefile does not exist (planned for O-01)."; \
	fi

test: ## Run unit tests (includes tests/e2e)
	$(GO) test $(GOTESTFLAGS) ./...

test-e2e: ## Run end-to-end tests only (mock upstream + serve)
	$(GO) test $(GOTESTFLAGS) ./tests/e2e/...

test-contract: ## Run API and protocol contract tests
	$(GO) test $(GOTESTFLAGS) ./tests/contracts/...

test-store: ## Run Store suites (SQLite always; PostgreSQL/MySQL when configured)
	@if [ -z "$${INFERBRAID_TEST_POSTGRES_DSN:-}" ]; then \
		echo "SKIP: PostgreSQL Store suite; INFERBRAID_TEST_POSTGRES_DSN is not set."; \
	fi
	@if [ -z "$${INFERBRAID_TEST_MYSQL_DSN:-}" ]; then \
		echo "SKIP: MySQL Store suite; INFERBRAID_TEST_MYSQL_DSN is not set."; \
	fi
	$(GO) test $(GOTESTFLAGS) -v ./tests/store/...

test-integration: ## Run cross-process integration suites when implemented
	@./scripts/run-future-suite.sh test-integration tests/integration "$(GO) test $(GOTESTFLAGS) ./tests/integration/..."

test-compat: ## Run compatibility suites when implemented
	@./scripts/run-future-suite.sh test-compat tests/compat "$(GO) test $(GOTESTFLAGS) ./tests/compat/..."

test-operator: ## Run the independent Operator module gate when implemented
	@if [ -f operator/Makefile ]; then \
		$(MAKE) -C operator check; \
	else \
		echo "SKIP: test-operator is not registered; operator/Makefile does not exist (planned for O-01)."; \
	fi

test-k8s-e2e: ## Run Kubernetes end-to-end suites when implemented
	@./scripts/run-future-suite.sh test-k8s-e2e tests/k8s-e2e "KUBEBUILDER_ASSETS=$${KUBEBUILDER_ASSETS:-} $(GO) test $(GOTESTFLAGS) ./tests/k8s-e2e/..."

test-dashboard: ## Run Dashboard suites when implemented
	@./scripts/run-future-suite.sh test-dashboard dashboard "cd dashboard && npm test"

test-upgrade: ## Run upgrade suites when implemented
	@./scripts/run-future-suite.sh test-upgrade tests/upgrade "$(GO) test $(GOTESTFLAGS) ./tests/upgrade/..."

test-perf: ## Run repeatable performance suites when implemented
	@./scripts/run-future-suite.sh test-perf tests/perf "$(GO) test $(GOTESTFLAGS) ./tests/perf/..."

race: ## Run tests with race detector
	$(GO) test $(GOTESTFLAGS) -race ./...

vet: ## Run go vet
	$(GO) vet ./...

lint: ## Run golangci-lint
	$(GOLANGCI) run ./...

fmt: check-toolchain ## Format Go sources explicitly
	$(GOLANGCI) fmt

fmt-check: ## Check Go formatting without rewriting sources
	@./scripts/check-format.sh

deps-check: ## Check go.mod and go.sum without rewriting them
	$(GO) mod tidy -diff

tidy: ## Sync go.mod / go.sum
	$(GO) mod tidy

generate: ## Generate Protobuf artifacts with pinned local plugins
	@./scripts/check-tool-version.sh buf "$(BUF)" "$(BUF_VERSION)"
	@./scripts/check-tool-version.sh protoc-gen-go "$(PROTOC_GEN_GO)" "$(PROTOC_GEN_GO_VERSION)"
	@./scripts/check-tool-version.sh protoc-gen-go-grpc "$(PROTOC_GEN_GO_GRPC)" "$(PROTOC_GEN_GO_GRPC_VERSION)"
	cd api && $(BUF) generate --template buf.gen.yaml

check-generated: ## Verify Protobuf generation is deterministic
	@BUF="$(BUF)" BUF_VERSION="$(BUF_VERSION)" \
		PROTOC_GEN_GO="$(PROTOC_GEN_GO)" PROTOC_GEN_GO_VERSION="$(PROTOC_GEN_GO_VERSION)" \
		PROTOC_GEN_GO_GRPC="$(PROTOC_GEN_GO_GRPC)" PROTOC_GEN_GO_GRPC_VERSION="$(PROTOC_GEN_GO_GRPC_VERSION)" \
		./scripts/check-generated.sh

proto-lint: ## Lint Protobuf schemas; missing Buf is an error
	@./scripts/check-tool-version.sh buf "$(BUF)" "$(BUF_VERSION)"
	cd api && $(BUF) lint . --config ../scripts/buf.lint.yaml

check-api: proto-lint check-generated ## Check schemas, generation, and configured compatibility baseline
	@BUF="$(BUF)" ./scripts/check-api-compat.sh

check-toolchain: ## Verify the pinned local Go and golangci-lint versions
	@./scripts/check-tool-version.sh go "$(GO)" "$(GO_VERSION)"
	@./scripts/check-tool-version.sh golangci-lint "$(GOLANGCI)" "$(GOLANGCI_LINT_VERSION)"

check-core: check-toolchain fmt-check deps-check vet lint test ## Run the read-only Core gate

check-operator: test-operator ## Run the independent Operator gate

cover: ## Unit tests with coverage
	$(GO) test $(GOTESTFLAGS) -coverprofile=$(COVERPROFILE) ./...
	$(GO) tool cover -func=$(COVERPROFILE) | tail -n 1

clean: ## Remove build artifacts
	rm -rf $(BIN_DIR) dist $(COVERPROFILE) coverage.html

check: check-core check-operator ## Run local read-only Core and Operator gates

ci: check-core check-operator ## Run CI-safe gates without rewriting sources

version: build ## Print binary version
	@$(BINARY) version
