MODULE      := github.com/o7k7/stoplog
BUILD_DIR   := ./bin
DOCKER_NS   := stoplog
DOCKER_TAG  := latest
DOCKERFILES := deploy/docker
VERSION     ?= dev

.PHONY: build build-sidecar run-sidecar \
        test fmt vet tidy lint demo bench compat clean \
        docker-build-sidecar release-build

build: build-sidecar

build-sidecar:
	CGO_ENABLED=0 go build -trimpath -ldflags "-X main.version=$(VERSION)" -o $(BUILD_DIR)/stoplog ./cmd/stoplog

run-sidecar: build-sidecar
	$(BUILD_DIR)/stoplog

test:
	go test ./...

fmt:
	gofmt -l -w bench cli cmd console detect proxy record telemetry transport

vet:
	go vet ./...

tidy:
	go mod tidy

lint: fmt vet

# Three scenes of an agent going wrong, with and without Stoplog. Needs Docker.
demo:
	./demo/run.sh

# The delay Stoplog adds, measured against a scripted model on this machine.
# About ten minutes; see docs/benchmarks.md.
bench: build-sidecar
	go run ./bench -bin $(BUILD_DIR)/stoplog

# Real client libraries and agent frameworks through Stoplog. Needs Docker,
# and downloads the libraries; see docs/compatibility.md.
compat:
	./compat/run.sh

clean:
	rm -rf $(BUILD_DIR) ./dist

docker-build-sidecar:
	docker build -f $(DOCKERFILES)/sidecar.Dockerfile --build-arg VERSION=$(VERSION) -t $(DOCKER_NS)-sidecar:$(DOCKER_TAG) .

# Cross-compiles every release archive into ./dist, with SBOMs and checksums. The
# release workflow runs exactly this, so a release can be rehearsed locally:
#   make release-build VERSION=v0.1.0
release-build:
	./scripts/build-release.sh $(VERSION)
