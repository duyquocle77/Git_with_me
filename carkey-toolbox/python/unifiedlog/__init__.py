"""Apple Unified Log (macOS / iOS logarchive, tracev3) reading for Car Key Toolbox.

Parsing is done by mandiant/macos-UnifiedLogs (Apache-2.0) through its Python bindings
(`macos_unifiedlogs`) or, as a fallback, its `unifiedlog_iterator` binary. See
docs/unified-logs.md for installation (scripts/install-unifiedlogs.*).
"""
UPSTREAM = "https://github.com/mandiant/macos-UnifiedLogs"
UPSTREAM_COMMIT = "a6f0e41"  # pinned: the next commit (3a219f5) breaks the Python bindings build
