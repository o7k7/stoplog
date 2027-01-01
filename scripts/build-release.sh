#!/usr/bin/env bash
# Builds the release archives for every supported platform into ./dist,
# plus a list of what is in each program (an SBOM, in CycloneDX format) and
# a checksums file. Used by the release workflow and by
# "make release-build VERSION=v0.1.0" to rehearse a release locally.
#
# Usage: scripts/build-release.sh <version>      e.g. v0.1.0

set -euo pipefail

VERSION="${1:?usage: scripts/build-release.sh <version>}"
DIST=dist
SBOM_TOOL=github.com/CycloneDX/cyclonedx-gomod/cmd/cyclonedx-gomod@v1.12.0
PLATFORMS=(
  linux/amd64
  linux/arm64
  darwin/amd64
  darwin/arm64
  windows/amd64
  windows/arm64
)

rm -rf "$DIST"
mkdir -p "$DIST"

# The SBOM tool is only needed here, so it goes to a folder of its own and
# not into go.mod.
tools=$(mktemp -d)
trap 'rm -rf "$tools"' EXIT
GOBIN="$tools" go install "$SBOM_TOOL"

for platform in "${PLATFORMS[@]}"; do
  os="${platform%/*}"
  arch="${platform#*/}"
  name="stoplog_${VERSION#v}_${os}_${arch}"
  stage="$DIST/$name"
  bin=stoplog
  [[ "$os" == windows ]] && bin=stoplog.exe

  mkdir -p "$stage"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "$stage/$bin" ./cmd/stoplog
  # The same settings as the build above: they decide what goes into it.
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" \
    "$tools/cyclonedx-gomod" app -json -std -licenses -main cmd/stoplog -output "$DIST/$name.cdx.json" .
  cp LICENSE README.md .env.example "$stage/"

  if [[ "$os" == windows ]]; then
    (cd "$DIST" && zip -q -r "$name.zip" "$name")
  else
    tar -C "$DIST" -czf "$DIST/$name.tar.gz" "$name"
  fi
  rm -rf "$stage"
  echo "built $name"
done

(cd "$DIST" && sha256sum stoplog_* > checksums.txt)
echo "checksums written to $DIST/checksums.txt"
