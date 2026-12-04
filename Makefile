GO ?= go
IMAGE ?= ghcr.io/rclsilver/chatgpt-agent:dev

.PHONY: test vet build docker

test:
	CGO_ENABLED=0 $(GO) test ./cmd/... ./internal/...

vet:
	CGO_ENABLED=0 $(GO) vet ./cmd/... ./internal/...

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o dist/chatgpt-agent ./cmd/chatgpt-agent

docker:
	docker build -t $(IMAGE) .
