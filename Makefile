GO ?= go
IMAGE ?= ghcr.io/rclsilver/chatgpt-agent:dev

.PHONY: test vet build docker

test:
	CGO_ENABLED=0 $(GO) test ./...

vet:
	CGO_ENABLED=0 $(GO) vet ./...

build:
	CGO_ENABLED=0 $(GO) build -trimpath -o dist/chatgpt-agent ./cmd/chatgpt-agent

docker:
	docker build -t $(IMAGE) .
