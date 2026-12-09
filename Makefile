.PHONY: build test lint run

VERSION ?= dev
S3_ENDPOINT ?= http://localhost:9000

build:
	go build -trimpath -ldflags "-X main.version=$(VERSION)" -o bin/app-versions-controller ./cmd/service

test:
	go test -race ./...

lint:
	gofmt -l . | (! grep .)
	go vet ./...
	helm lint charts/app-versions-controller

# Local run against an S3 endpoint; the ConfigMap is logged instead of applied.
# Set S3_ACCESS_KEY_ID and S3_SECRET_ACCESS_KEY in your shell first.
run:
	KUBE_DISABLED=true ALLOWED_OWNERS=nifty-bytes DOMAIN=example.com \
	S3_ENDPOINT=$(S3_ENDPOINT) go run ./cmd/service
