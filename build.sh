#!/usr/bin/env bash
# ============================================================
#  DockFerry - development build script (macOS / Linux)
#
#  Usage:
#    ./build.sh               build for the host platform (default)
#    ./build.sh host          bin/dockferry-core
#    ./build.sh darwin        bin/dockferry-core-darwin-<host arch>
#    ./build.sh linux         bin/dockferry-core-linux-amd64   (NAS)
#    ./build.sh linux-arm64   bin/dockferry-core-linux-arm64
#    ./build.sh windows       bin/dockferry-core.exe
#    ./build.sh all           linux + linux-arm64 + windows + host
#    ./build.sh clean         remove bin/
#
#  Version comes from internal/buildinfo; the commit hash and
#  build time are injected with -ldflags. Dev builds keep debug
#  symbols (no -s -w) so they can be debugged with Delve.
#  Counterpart of build.bat.
# ============================================================
set -euo pipefail
cd "$(dirname "$0")"

TARGET="${1:-host}"

if [[ "$TARGET" == "clean" ]]; then
    rm -rf bin
    echo "[OK] bin/ removed"
    exit 0
fi

if ! command -v go >/dev/null 2>&1; then
    # Fall back to the default install location of the official pkg.
    if [[ -x /usr/local/go/bin/go ]]; then
        export PATH="/usr/local/go/bin:$PATH"
    else
        echo "[ERROR] Go was not found in PATH. Install Go 1.26+ first." >&2
        exit 1
    fi
fi

# ---- build metadata -----------------------------------------
COMMIT="unknown"
DIRTY=""
if command -v git >/dev/null 2>&1 && git rev-parse HEAD >/dev/null 2>&1; then
    COMMIT="$(git rev-parse HEAD)"
    [[ -n "$(git status --porcelain)" ]] && DIRTY=1
fi
SHORT="${COMMIT:0:8}"
BUILDTIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)"

PKG="dockferry.local/core/internal/buildinfo"
LDFLAGS="-X ${PKG}.Commit=${COMMIT} -X ${PKG}.BuildTime=${BUILDTIME}"

HOST_OS="$(go env GOHOSTOS)"
HOST_ARCH="$(go env GOHOSTARCH)"

echo "============================================================"
echo " DockFerry dev build"
echo " commit : ${SHORT}"
[[ -n "$DIRTY" ]] && echo " note   : working tree has uncommitted changes (dirty build)"
echo " time   : ${BUILDTIME}"
echo " target : ${TARGET}"
echo " go     : $(go env GOVERSION) (${HOST_OS}/${HOST_ARCH})"
echo "============================================================"

mkdir -p bin

# build GOOS GOARCH OUTPUT
build() {
    echo
    echo "[BUILD] $1/$2  ->  $3"
    if ! GOOS="$1" GOARCH="$2" CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o "$3" .; then
        echo "[ERROR] Build failed for $1/$2" >&2
        exit 1
    fi
    echo "[OK]    $(wc -c <"$3" | tr -d ' ') bytes"
}

case "$TARGET" in
    host)        build "$HOST_OS" "$HOST_ARCH" bin/dockferry-core ;;
    darwin)      build darwin "$HOST_ARCH"      "bin/dockferry-core-darwin-${HOST_ARCH}" ;;
    linux)       build linux   amd64            bin/dockferry-core-linux-amd64 ;;
    linux-arm64) build linux   arm64            bin/dockferry-core-linux-arm64 ;;
    windows)     build windows amd64            bin/dockferry-core.exe ;;
    all)
        build "$HOST_OS" "$HOST_ARCH" bin/dockferry-core
        build linux   amd64 bin/dockferry-core-linux-amd64
        build linux   arm64 bin/dockferry-core-linux-arm64
        build windows amd64 bin/dockferry-core.exe
        ;;
    *)
        echo "[ERROR] Unknown target \"${TARGET}\". Use: host | darwin | linux | linux-arm64 | windows | all | clean" >&2
        exit 1
        ;;
esac

echo
if [[ -x bin/dockferry-core ]]; then
    echo "Version check:"
    bin/dockferry-core --version
fi
echo "[OK] Build finished. Output is in bin/"
