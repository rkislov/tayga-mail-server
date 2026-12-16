#!/usr/bin/env bash
# Run from macOS. By default build all architectures, or pass macos, windows or linux.
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p "${BINDIR:-build}"
bin=$(cd "${BINDIR:-build}" && pwd)
image=${BUILD_IMAGE:-tayga-desktop-build:go127}

build_macos() {
    local target arch
    target=$(plutil -extract LSMinimumSystemVersion raw packaging/Info.plist)
    for arch in arm64 amd64; do
        echo "Building macOS $target $arch"
        MACOSX_DEPLOYMENT_TARGET="$target" \
        CGO_CFLAGS="-O2 -mmacosx-version-min=$target" \
        CGO_CXXFLAGS="-O2 -mmacosx-version-min=$target" \
        CGO_LDFLAGS="-mmacosx-version-min=$target" \
        CGO_ENABLED=1 GOOS=darwin GOARCH="$arch" \
        go build -mod=readonly -ldflags '-s -w' -o "$bin/tayga-$arch" .
    done
}

build_windows() (
    echo "Building Windows amd64"
    # Stage resources next to the Go package without modifying the source tree.
    stage=$(mktemp -d "$bin/windows.XXXXXXXX")
    trap 'rm -rf "$stage"' EXIT
    packaging/windows-resources.sh "$stage"
    cp go.mod go.sum ./*.go "$stage/"
    cp -R assets "$stage/"
    cd "$stage"
    CGO_ENABLED=1 GOOS=windows GOARCH=amd64 \
    CC=x86_64-w64-mingw32-gcc CXX=x86_64-w64-mingw32-g++ \
    go build -mod=readonly -ldflags '-extldflags=-static -s -w -H windowsgui' -o "$bin/tayga.exe" .
)

build_linux() {
    echo "Building Linux amd64"
    if ! docker image inspect "$image" >/dev/null 2>&1; then
        docker build --platform linux/amd64 -t "$image" packaging
    fi
    go mod download
    docker run --rm --platform linux/amd64 --network=none \
        -v "$PWD:/src:ro" -w /src -v "$bin:/out" \
        -v "$(go env GOMODCACHE):/go/pkg/mod:ro" \
        -v tayga-desktop-go-cache:/root/.cache/go-build \
        -e GOPROXY=off -e GOMAXPROCS=5 "$image" \
        go build -mod=readonly -ldflags '-s -w' -o /out/tayga-desktop .
}

if [[ "$#" == 0 ]]; then set -- macos windows linux; fi
for platform in "$@"; do
    case "$platform" in
        macos) build_macos ;;
        windows) build_windows ;;
        linux) build_linux ;;
        *) echo "Usage: $0 [macos] [windows] [linux]" >&2; exit 1 ;;
    esac
done
