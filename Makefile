VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)
PLATFORMS := darwin/arm64 darwin/amd64 linux/arm64 linux/amd64

.PHONY: build test fuzz dist smoke

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/air-hole ./cmd/air-hole

test:
	go vet ./...
	go test -race ./...

fuzz:
	go test -run XXX -fuzz FuzzServeIPP -fuzztime 60s ./internal/ipp/
	go test -run XXX -fuzz FuzzSanitizeJobName -fuzztime 30s ./internal/output/

# Cross-compiled binaries in dist/, e.g. dist/air-hole-darwin-arm64.
dist:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; \
		echo "building dist/air-hole-$$os-$$arch"; \
		CGO_ENABLED=0 GOOS=$$os GOARCH=$$arch go build -trimpath -ldflags '$(LDFLAGS)' \
			-o dist/air-hole-$$os-$$arch ./cmd/air-hole || exit 1; \
	done

# End-to-end check with CUPS ipptool (needs cups-ipp-utils).
smoke: build
	./scripts/smoke.sh bin/air-hole
