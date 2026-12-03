#!/usr/bin/env bash
# Run the complete Go suite under the race detector.
#
# Usage:
#   scripts/test_race.sh
#   GO=/path/to/go CC=/path/to/gcc scripts/test_race.sh
#
# The race runtime requires CGO and a working C compiler. This wrapper sets
# CGO_ENABLED only for the test process; it never changes the user's global Go
# environment or installs a toolchain. On Linux it uses Xvfb because the command
# package pulls in the desktop systray initialization chain.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
GO="${GO:-go}"

if ! command -v "$GO" >/dev/null 2>&1; then
    echo "race test: Go executable '$GO' was not found; set GO to its full path." >&2
    exit 2
fi

if [ -z "${CC:-}" ]; then
    for candidate in gcc clang; do
        if command -v "$candidate" >/dev/null 2>&1; then
            CC="$candidate"
            break
        fi
    done
fi
if [ -z "${CC:-}" ] || ! command -v "$CC" >/dev/null 2>&1; then
    cat >&2 <<'EOF'
race test: no C compiler was found. The Go race detector requires CGO.
Install a C compiler, or point CC at an existing one, for example:
  Windows (MSYS2 UCRT64): CC=/c/msys64/ucrt64/bin/gcc.exe scripts/test_race.sh
  macOS:                  xcode-select --install
  Ubuntu/Debian:          sudo apt-get install build-essential
EOF
    exit 2
fi

if [ ! -f "$ROOT/internal/embedded/dist/index.html" ]; then
    echo "race test: internal/embedded/dist/index.html is missing; build the frontend first (cd desktop && npm run build), then copy dist into internal/embedded/dist." >&2
    exit 2
fi

export CGO_ENABLED=1
export CC

cd "$ROOT"
echo "race test: go=$GO cc=$CC cgo=$CGO_ENABLED"
if [ "$(uname -s)" = "Linux" ]; then
    if ! command -v xvfb-run >/dev/null 2>&1; then
        echo "race test: xvfb-run is required on headless Linux (sudo apt-get install xvfb)." >&2
        exit 2
    fi
    exec xvfb-run -a "$GO" test -race -count=1 -timeout=300s ./...
fi
exec "$GO" test -race -count=1 -timeout=300s ./...
