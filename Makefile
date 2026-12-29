PKG       := github.com/gajendrarahul/porthook
VERSION   ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT    ?= $(shell git rev-parse HEAD 2>/dev/null)
DATE      ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS   := -s -w -X $(PKG)/internal/buildinfo.version=$(VERSION) -X $(PKG)/internal/buildinfo.commit=$(COMMIT) -X $(PKG)/internal/buildinfo.date=$(DATE)
PLATFORMS := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64

.PHONY: build test test-docker race fmt vet check vuln cross clean

build:
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/ ./cmd/porthook

test:
	go test ./...

# Uses the local Docker daemon. Creates and stops its own container.
test-docker:
	go test -tags dockertest -run TestRealContainer -count=1 -v ./internal/cli

race:
	CGO_ENABLED=1 go test -race ./...

fmt:
	@out=$$(gofmt -l .); test -z "$$out" || { echo "Run gofmt -w on:"; echo "$$out"; exit 1; }

vet:
	go vet ./...

check: fmt vet test

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

cross: $(addprefix cross/,$(PLATFORMS))

.PHONY: $(addprefix cross/,$(PLATFORMS))
$(addprefix cross/,$(PLATFORMS)): cross/%:
	CGO_ENABLED=0 GOOS=$(word 1,$(subst /, ,$*)) GOARCH=$(word 2,$(subst /, ,$*)) go build -o /dev/null ./...

clean:
	rm -rf bin
