BINARY := monsdvm
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
LDFLAGS := -s -w -X main.version=$(VERSION)

.PHONY: all build build-rpi0 test test-race vet clean

all: test build-rpi0

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY) ./cmd/monsdvm

# Static single binary for Alpine Linux on Raspberry Pi Zero W (ARMv6 hardfloat/softfloat, zero libc deps)
build-rpi0:
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-linux-armv6 ./cmd/monsdvm
	@ls -lh dist/$(BINARY)-linux-armv6

test:
	go test ./...

test-race:
	go test -race -v ./...

vet:
	go vet ./...

clean:
	rm -rf dist
