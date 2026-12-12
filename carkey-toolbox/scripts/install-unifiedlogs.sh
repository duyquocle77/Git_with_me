#!/usr/bin/env bash
# Builds mandiant/macos-UnifiedLogs (Apache-2.0) Python bindings into the toolbox Python
# environment, and optionally the unifiedlog_iterator binary into python/bin/.
#
#   scripts/install-unifiedlogs.sh            # bindings only
#   scripts/install-unifiedlogs.sh --iterator # also build unifiedlog_iterator
#
# Requires: git, a Rust toolchain (rustup), Python >= 3.11 with development headers.
# The upstream commit is pinned: the next commit (3a219f5) breaks the Python bindings build.
set -euo pipefail
COMMIT="a6f0e410e5c0f48c4ad04d2c52adf816b2bff7ed"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
PY="${PYTHON:-}"
if [[ -z "$PY" ]]; then
  if [[ -x "$ROOT/python/.venv/bin/python" ]]; then PY="$ROOT/python/.venv/bin/python"; else PY="python3"; fi
fi
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT
echo "==> cloning macos-UnifiedLogs @ ${COMMIT:0:7}"
git clone -q https://github.com/mandiant/macos-UnifiedLogs.git "$WORK/src"
git -C "$WORK/src" checkout -q "$COMMIT"
echo "==> building Python bindings with $PY"
"$PY" -m pip install -q "maturin>=1.7,<2"
"$PY" -m pip install -q "$WORK/src/bindings/python"
"$PY" -c "import macos_unifiedlogs; print('macos_unifiedlogs installed')"
if [[ "${1:-}" == "--iterator" ]]; then
  echo "==> building unifiedlog_iterator"
  cargo build -q --release --manifest-path "$WORK/src/examples/Cargo.toml" -p unifiedlog_iterator
  mkdir -p "$ROOT/python/bin"
  cp "$WORK/src/examples/target/release/unifiedlog_iterator" "$ROOT/python/bin/"
  echo "unifiedlog_iterator copied to python/bin/"
fi
