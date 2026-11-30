BINARY_NAME := agy-accel
PKG_VERSION := github.com/wegret/agy-accel/internal/version

VERSION ?= dev
COMMIT := $(shell git rev-parse --short HEAD 2>/dev/null || echo none)
BUILD_DATE := $(shell date -u +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || echo unknown)

LDFLAGS := -s -w \
	-X $(PKG_VERSION).Version=$(VERSION) \
	-X $(PKG_VERSION).Commit=$(COMMIT) \
	-X $(PKG_VERSION).BuildDate=$(BUILD_DATE)

ifeq ($(OS),Windows_NT)
	BIN_EXT := .exe
else
	BIN_EXT :=
endif

.PHONY: build test test-race vet fmt fmt-check check clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY_NAME)$(BIN_EXT) ./cmd/agy-accel

test:
	go test -count=1 ./...

test-race:
	go test -race -count=1 ./...

vet:
	go vet ./...

fmt:
	gofmt -w cmd internal

fmt-check:
	@unformatted=$$(gofmt -l cmd internal); \
	if [ -n "$$unformatted" ]; then \
		echo "以下文件未通过 gofmt 格式化检查:"; \
		echo "$$unformatted"; \
		exit 1; \
	fi

check: fmt-check vet test

clean:
	rm -rf bin dist coverage.txt
