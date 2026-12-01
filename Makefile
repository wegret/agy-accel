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
	PYTHON ?= python
else
	BIN_EXT :=
	PYTHON ?= python3
endif

.PHONY: build release-dist test test-race vet fmt fmt-check check bench-test bench-fetch bench-run clean

build:
	go build -trimpath -ldflags "$(LDFLAGS)" -o bin/$(BINARY_NAME)$(BIN_EXT) ./cmd/agy-accel

release-dist:
	$(PYTHON) scripts/package_release.py --version "$(VERSION)" --out-dir dist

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

check: fmt-check vet test bench-test

bench-test:
	$(PYTHON) -m unittest discover -s benchmarks -p "test_*.py" -v

bench-fetch:
	$(PYTHON) benchmarks/fetch.py

bench-run:
	$(PYTHON) benchmarks/run.py

clean:
	rm -rf bin dist coverage.txt
