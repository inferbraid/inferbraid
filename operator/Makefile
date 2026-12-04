GO ?= go
IMAGE ?= ghcr.io/inferbraid/inferbraid-operator
VERSION ?= 0.1.0
ROOT := ..

.PHONY: build test-operator vet fmt tidy check image

build:
	$(GO) build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/inferbraid-operator ./cmd/operator

test-operator:
	$(GO) test -count=1 ./...

vet:
	$(GO) vet ./...

fmt:
	$(GO) fmt ./...

tidy:
	$(GO) mod tidy

check: tidy fmt vet test-operator

image:
	docker build --build-arg VERSION=$(VERSION) -t $(IMAGE):v$(VERSION) -f Dockerfile $(ROOT)
