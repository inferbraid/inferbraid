GO ?= go
IMAGE ?= ghcr.io/inferbraid/inferbraid-operator
VERSION ?= 0.1.0
ROOT := ..
ARTIFACT_DIR ?= $(ROOT)/dist/operator

.PHONY: build test-operator vet fmt fmt-check tidy deps-check check image artifacts

build:
	$(GO) build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/inferbraid-operator ./cmd/operator

test-operator:
	$(GO) test -count=1 ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

fmt-check:
	@files="$$(gofmt -l .)" || exit $$?; \
	if [ -n "$$files" ]; then \
		printf 'ERROR: Go files need formatting; run make fmt:\n%s\n' "$$files" >&2; \
		exit 1; \
	fi

tidy:
	$(GO) mod tidy

deps-check:
	$(GO) mod tidy -diff

check: deps-check fmt-check vet test-operator

image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):v$(VERSION) -f Dockerfile $(ROOT)

artifacts:
	@mkdir -p $(ARTIFACT_DIR)
	@printf '%s\n' '$(IMAGE):v$(VERSION)' > $(ARTIFACT_DIR)/operator-image.txt
	@printf '%s\n' \
		'operator/config/crd/bases/inferbraid.com_resources.yaml' \
		'operator/config/rbac/operator.yaml' \
		'operator/config/manager/deployment.yaml' \
		> $(ARTIFACT_DIR)/manifests.txt
	@echo "Operator artifact manifest written to $(ARTIFACT_DIR)"
