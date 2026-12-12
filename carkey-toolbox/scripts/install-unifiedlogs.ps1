# Builds mandiant/macos-UnifiedLogs (Apache-2.0) Python bindings for the toolbox on Windows,
# and optionally unifiedlog_iterator.exe into python\bin\.
#
#   powershell -ExecutionPolicy Bypass -File scripts\install-unifiedlogs.ps1 [-Iterator]
#
# Requires: git, Rust (rustup, MSVC toolchain), Visual Studio Build Tools (C++), Python >= 3.11.
param([switch]$Iterator)
$ErrorActionPreference = "Stop"
$Commit = "a6f0e410e5c0f48c4ad04d2c52adf816b2bff7ed"   # pinned: 3a219f5 breaks the Python bindings build
$Root = Split-Path -Parent $PSScriptRoot
$Py = $env:PYTHON
if (-not $Py) {
  $venv = Join-Path $Root "python\.venv\Scripts\python.exe"
  $Py = if (Test-Path $venv) { $venv } else { "python" }
}
$Work = Join-Path $env:TEMP ("mul-" + [guid]::NewGuid())
try {
  git clone -q https://github.com/mandiant/macos-UnifiedLogs.git "$Work"
  git -C "$Work" checkout -q $Commit
  & $Py -m pip install -q "maturin>=1.7,<2"
  & $Py -m pip install -q (Join-Path $Work "bindings\python")
  & $Py -c "import macos_unifiedlogs; print('macos_unifiedlogs installed')"
  if ($Iterator) {
    cargo build -q --release --manifest-path (Join-Path $Work "examples\Cargo.toml") -p unifiedlog_iterator
    New-Item -ItemType Directory -Force (Join-Path $Root "python\bin") | Out-Null
    Copy-Item (Join-Path $Work "examples\target\release\unifiedlog_iterator.exe") (Join-Path $Root "python\bin\")
    Write-Host "unifiedlog_iterator.exe copied to python\bin\"
  }
} finally {
  Remove-Item -Recurse -Force $Work -ErrorAction SilentlyContinue
}
