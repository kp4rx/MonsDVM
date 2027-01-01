BINARY := monsdvm
# The version that hotspots compare for updates. Raise it for every release (docs/updates.md).
VERSION ?= $(shell cat VERSION)
# The Go that builds MonsDVM; go downloads it if needed. Take the newest patch before a release:
# its standard library is in the program (check: go run golang.org/x/vuln/cmd/govulncheck@latest ./...).
export GOTOOLCHAIN := go1.26.12
COMMIT := $(shell git describe --always --dirty --exclude='*' 2>/dev/null || echo unknown)
# MQTT server for telemetry and remote management, e.g. wss://host or mqtts://host:8883. Empty: none is built in.
MQTT_SERVER ?=
# Where hotspots look for updates, e.g. https://host. Empty: they do not.
UPDATE_SERVER ?=
LDFLAGS := -s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT) \
	-X monsdvm/internal/config.DefaultMQTTServer=$(MQTT_SERVER) -X monsdvm/internal/config.DefaultUpdateServer=$(UPDATE_SERVER)

.PHONY: all build build-rpi0 test test-race vet clean release

all: test build-rpi0

build:
	go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY) ./cmd/monsdvm

# Static single binary for Alpine Linux on Raspberry Pi Zero W (ARMv6 hardfloat/softfloat, zero libc deps)
build-rpi0:
	@mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags="$(LDFLAGS)" -o dist/$(BINARY)-linux-armv6 ./cmd/monsdvm
	@ls -lh dist/$(BINARY)-linux-armv6

# Signed update file for the console. NOTES=file says what is new.
release:
	@test -z "$$(git status --porcelain)" || { echo "commit your changes first" >&2; exit 1; }
	@test -n "$(MQTT_SERVER)" && test -n "$(UPDATE_SERVER)" || { echo "MQTT_SERVER and UPDATE_SERVER are missing" >&2; exit 1; }
	$(MAKE) build-rpi0
	go run ./cmd/release pack -version $(VERSION) $(if $(NOTES),-notes "$(NOTES)") -o dist/monsdvm-$(VERSION).mdvm dist/$(BINARY)-linux-armv6

test:
	go test ./...

test-race:
	go test -race -v ./...

vet:
	go vet ./...

clean:
	rm -rf dist
