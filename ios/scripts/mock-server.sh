#!/bin/sh
# Builds and runs the mock Lens API on 127.0.0.1 for development. Usage: scripts/mock-server.sh [port]
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
out="${TMPDIR:-/tmp}/lens-mock-server"
xcrun swiftc -O -o "$out" "$here"/MockServer/Sources/*.swift "$here/MockServer/main.swift"
exec "$out" "${1:-8787}"
