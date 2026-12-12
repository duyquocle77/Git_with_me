"""Entry filtering: presets + user criteria."""

from __future__ import annotations

import json
import re
from dataclasses import dataclass, field
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

HERE = Path(__file__).resolve().parent

# log_type severity order used by "minimum level"
LEVELS = ["Debug", "Info", "Default", "Error", "Fault"]


def load_presets() -> dict[str, dict]:
    """presets.json (shipped) merged with presets.local.json (per machine, git-ignored)."""
    out: dict[str, dict] = {}
    for name in ("presets.json", "presets.local.json"):
        p = HERE / name
        if p.exists():
            out.update(json.loads(p.read_text(encoding="utf-8")).get("presets", {}))
    return out


def _split(s: str) -> list[str]:
    return [x.strip().lower() for x in (s or "").replace(";", ",").split(",") if x.strip()]


def parse_time(s: str | None) -> datetime | None:
    """ISO 8601 with any number of fractional digits (Go emits nanoseconds); naive = UTC."""
    if not s:
        return None
    from .backend import _ts
    return _ts(s.strip())


@dataclass
class Filter:
    subsystems: list[str] = field(default_factory=list)  # prefix match, lower case
    processes: list[str] = field(default_factory=list)   # match on basename, lower case
    categories: list[str] = field(default_factory=list)
    message: re.Pattern | None = None
    min_level: str = ""                                  # "" = everything incl. signposts
    include_signposts: bool = True
    start: datetime | None = None
    end: datetime | None = None
    pid: int | None = None

    @classmethod
    def build(cls, preset: dict | None, subsystem: str = "", process: str = "", category: str = "",
              message: str = "", min_level: str = "", start: str = "", end: str = "", pid: int | None = None,
              include_signposts: bool = True) -> "Filter":
        preset = preset or {}
        f = cls(
            subsystems=[s.lower() for s in preset.get("subsystems", [])] + _split(subsystem),
            processes=[p.lower() for p in preset.get("processes", [])] + _split(process),
            categories=[c.lower() for c in preset.get("categories", [])] + _split(category),
            min_level=min_level or preset.get("min_level", ""), include_signposts=include_signposts,
            start=parse_time(start), end=parse_time(end), pid=pid,
        )
        pattern = "|".join(x for x in (preset.get("message_regex", ""), message) if x)
        if pattern:
            f.message = re.compile(pattern, re.IGNORECASE)
        if f.min_level and f.min_level not in LEVELS:
            raise ValueError(f"min level must be one of {LEVELS}")
        return f

    def match(self, e: dict[str, Any]) -> bool:
        ts = e.get("timestamp")
        if self.start and ts and ts < self.start:
            return False
        if self.end and ts and ts > self.end:
            return False
        if self.pid is not None and e.get("pid") != self.pid:
            return False
        lt = e.get("log_type", "")
        if self.min_level:
            if lt not in LEVELS or LEVELS.index(lt) < LEVELS.index(self.min_level):
                return False
        elif not self.include_signposts and "Signpost" in lt:
            return False
        # subsystem / process / category: an entry passes if it matches ANY of the given selectors
        sel = []
        if self.subsystems:
            sub = e.get("subsystem", "").lower()
            sel.append(any(sub.startswith(s) for s in self.subsystems))
        if self.processes:
            proc = e.get("process", "").replace("\\", "/").rsplit("/", 1)[-1].lower()
            sel.append(proc in self.processes)
        if self.categories:
            sel.append(e.get("category", "").lower() in self.categories)
        if sel and not any(sel):
            return False
        if self.message and not self.message.search(e.get("message", "")):
            return False
        return True
