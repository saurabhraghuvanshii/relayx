VERSION ?= 0.1.0-dev

.PHONY: build test install site

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/relayx ./cmd/relayx

test:
	@test -z "$$(gofmt -l .)" || (echo "gofmt needed on:"; gofmt -l .; exit 1)
	go vet ./...
	go test -race ./...

install:
	go install -ldflags "-X main.version=$(VERSION)" ./cmd/relayx

site:
	python3 -m http.server 4173 --directory website
