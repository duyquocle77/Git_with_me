"""Run: python -m unittest unifiedlog.test_unifiedlog   (from the python/ folder)

Real-archive tests run when the macos_unifiedlogs bindings are installed and CARKEY_UL_TESTDATA
points to an extracted mandiant test_data folder (or a .logarchive)."""
import os
import sys
import tempfile
import unittest
from datetime import datetime, timezone
from pathlib import Path
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / "tools"))

import toolkit  # noqa: E402
from unifiedlog import backend, filters  # noqa: E402


def entry(**kw):
    e = {"timestamp": datetime(2026, 12, 12, 9, 30, tzinfo=timezone.utc), "log_type": "Default", "event_type": "Log",
         "process": "/usr/sbin/bluetoothd", "pid": 77, "subsystem": "com.apple.bluetooth", "category": "Server.LE",
         "message": "Advertising started"}
    e.update(kw)
    return e


class TestFilter(unittest.TestCase):
    def test_preset_and_selectors(self):
        p = filters.load_presets()
        f = filters.Filter.build(p["Bluetooth / BLE"])
        self.assertTrue(f.match(entry()))
        self.assertTrue(f.match(entry(subsystem="com.apple.bluetooth.le")))      # prefix
        self.assertTrue(f.match(entry(subsystem="", process="/usr/sbin/bluetoothd")))  # process basename
        self.assertFalse(f.match(entry(subsystem="com.apple.network", process="/usr/libexec/nsurlsessiond")))

    def test_levels_signposts_time_regex(self):
        f = filters.Filter.build(None, min_level="Error")
        self.assertFalse(f.match(entry()))
        self.assertTrue(f.match(entry(log_type="Fault")))
        self.assertFalse(filters.Filter.build(None, include_signposts=False).match(entry(log_type="ProcessSignpostEvent")))
        f = filters.Filter.build(None, start="2026-12-12T09:29:00Z", end="2026-12-12T09:31:00.123456789Z", message="ADVERT")
        self.assertTrue(f.match(entry()))
        self.assertFalse(f.match(entry(message="scan")))
        self.assertFalse(f.match(entry(timestamp=datetime(2026, 12, 12, 10, 0, tzinfo=timezone.utc))))
        self.assertEqual(filters.Filter.build(filters.load_presets()["Errors and faults only"]).min_level, "Error")

    def test_bad_level(self):
        with self.assertRaises(ValueError):
            filters.Filter.build(None, min_level="Loud")


class TestBackend(unittest.TestCase):
    def test_timestamp_normalization(self):
        t = backend._ts("2022-01-16T03:03:31.489633024Z")
        self.assertEqual((t.microsecond, t.tzinfo), (489633, timezone.utc))
        e = backend._normalize({"timestamp": "2022-01-16T03:03:31Z", "subsystem": None, "message": None})
        self.assertEqual(e["subsystem"], "")

    def test_iterator_fallback_parses_jsonl(self):
        with tempfile.TemporaryDirectory() as d:
            fake = Path(d) / ("unifiedlog_iterator.cmd" if os.name == "nt" else "unifiedlog_iterator")
            fake.write_text("#!/bin/sh\necho 'warning on stdout'\n"
                            "echo '{\"timestamp\":\"2022-01-16T03:03:31.954122Z\",\"process\":\"/usr/sbin/bluetoothd\","
                            "\"subsystem\":\"com.apple.bluetooth\",\"category\":\"bluetoothd\",\"log_type\":\"Default\","
                            "\"message\":\"BTI showed up\",\"pid\":5}'\n")
            fake.chmod(0o755)
            with mock.patch.dict(os.environ, {"CARKEY_UNIFIEDLOG_ITERATOR": str(fake)}), \
                    mock.patch.object(backend, "available", return_value={"bindings": False, "iterator": str(fake)}):
                got = list(backend.iter_entries(d, "logarchive", "iterator"))
        self.assertEqual(len(got), 1)
        self.assertEqual(got[0]["message"], "BTI showed up")
        self.assertEqual(got[0]["timestamp"].year, 2022)

    def test_no_backend(self):
        with mock.patch.object(backend, "available", return_value={"bindings": False, "iterator": None}):
            with self.assertRaises(backend.BackendUnavailable):
                next(backend.iter_entries(".", "logarchive"))


def _archive():
    p = os.environ.get("CARKEY_UL_TESTDATA", "")
    if p.endswith(".logarchive"):
        return p
    cand = Path(p) / "system_logs_big_sur.logarchive"
    return str(cand) if p and cand.is_dir() else ""


@unittest.skipUnless(backend.available()["bindings"] and _archive(), "bindings or test data not available")
class TestRealArchive(unittest.TestCase):
    def test_tool_end_to_end(self):
        import unified_log
        logs = []
        ctx = toolkit.RunContext("t", lambda m, p: logs.append(p.get("message")) if m == "run.log" else None)
        calls = []
        toolkit._host_call = lambda method, params, timeout, cancelled: calls.append(params) or [{
            "id": "CMD-1", "kind": "bluetooth.set", "bluetooth": False, "device_name": "iPhone 17 Pro",
            "history": [{"state": "ACKNOWLEDGED", "at": "2022-01-16T03:03:33.000000001Z", "note": ""}]}]
        try:
            with tempfile.TemporaryDirectory() as out:
                r = unified_log.run(ctx, "logarchive", _archive(), "", "Bluetooth / BLE", "", "", "", "", "all", False,
                                    "", "", True, "auto", 100000, out, 20)
                self.assertGreater(r["parsed"], 500000)
                self.assertGreater(r["matched"], 0)
                self.assertEqual(r["iphone_markers"], 1)
                self.assertIn("bluetoothd", r["top_processes"])
                import csv
                with open(r["output_files"][0], encoding="utf-8", newline="") as fh:
                    rows = list(csv.DictReader(fh))  # messages may contain newlines
                self.assertEqual(len(rows), r["matched"] + r["iphone_markers"])
                self.assertTrue(any(x["process"] == "[carkey-toolbox]" for x in rows))
                stamps = [x["timestamp"] for x in rows]
                self.assertEqual(stamps, sorted(stamps))  # merged timeline is time ordered
        finally:
            toolkit._host_call = None


if __name__ == "__main__":
    unittest.main()
