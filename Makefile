BINARY := monsdvm
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
# MQTT server for telemetry and remote management, e.g. wss://host or mqtts://host:8883. Empty: none is built in.
MQTT_SERVER ?=
LDFLAGS := -s -w -X main.version=$(VERSION) -X monsdvm/internal/config.DefaultMQTTServer=$(MQTT_SERVER)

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
