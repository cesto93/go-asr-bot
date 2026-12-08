GO       ?= go
DOCKER   ?= docker
IMG      ?= go-asr-bot
TAG      ?= latest
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')

.PHONY: all build build-crispasr docker-build docker-build-arm64 pull pull-model crispasr-lib clean test coverage

all: build

docker-build:
	$(DOCKER) build --build-arg VERSION=$(VERSION) -t $(IMG):$(TAG) .

docker-build-arm64:
	$(DOCKER) build --build-arg TARGETARCH=arm64 --build-arg VERSION=$(VERSION) -t $(IMG):$(TAG)-arm64 .

test:
	$(GO) test ./...

coverage:
	CGO_ENABLED=0 $(GO) test -covermode=atomic -coverprofile=coverage.out ./...
	$(GO) tool cover -func=coverage.out
