# The builder runs on the machine's own architecture and cross-compiles for
# the target, so a multi-platform image builds without emulation.
FROM --platform=$BUILDPLATFORM golang:1.26-alpine AS builder

ARG TARGETOS
ARG TARGETARCH
ARG VERSION=dev

WORKDIR /src
COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags="-s -w -X main.version=$VERSION" -o /out/stoplog ./cmd/stoplog

FROM gcr.io/distroless/static-debian12:nonroot

COPY --from=builder /out/stoplog /stoplog

# Inside a container the sidecar has to listen on every interface to be
# reachable at all; the binary's own default is localhost only.
ENV SIDECAR_ADDR=:8888
EXPOSE 8888
# The console (the page that shows what the agents did) has no login, so
# it is not opened to the container's network here. To use it, set
# CONSOLE_ADDR=:8889 and publish that port to 127.0.0.1.

ENTRYPOINT ["/stoplog"]
