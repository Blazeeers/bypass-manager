#!/usr/bin/env python3
"""Захват golden-конфигов updates (фаза 4, подшаг 4E).

Паттерн 3C/4B/4C/4D (``capture_goldens_guard.py``): входы — единый
источник ``tests/updates_corpus.py``; захват — из вендоренных
``bypass_tray.app_update``/``bypass_tray.updates`` (tray-сторона) и
``omavpn_core.updater`` (omarchy-сторона); САМОВЕРИФИКАЦИЯ: каждый кейс
сверяется с ядром до записи — расхождение прерывает захват.

Сравнение версий omarchy для непакетных версий в ядро переиспользует
``core/domain/versions.version_key`` (побайтово идентичен omarchy
``_version_key`` — 2A), поэтому здесь он не дублируется (D-034).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import updates_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import updates as core_updates  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "updates_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import app_update, updates  # noqa: PLC0415
    return app_update, updates


def load_omarchy():
    sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import updater  # noqa: PLC0415
    except ImportError as exc:
        print(f"omavpn_core.updater не импортируется: {exc}")
        return None
    return updater


def capture_tray(app_update, updates_mod) -> dict:
    out: dict = {}

    out["version_tuple"] = []
    for index, text in enumerate(corpus.VERSION_TUPLE_CASES):
        vendored = app_update._version_tuple(text)
        out["version_tuple"].append({"input": text, "output": vendored})
        compare("tray", "version_tuple", str(index), vendored,
                core_updates.version_tuple(text))

    out["is_newer"] = []
    for index, (installed, latest) in enumerate(corpus.IS_NEWER_CASES):
        vendored = app_update._is_newer(installed, latest)
        out["is_newer"].append({"input": [installed, latest],
                                "output": vendored})
        compare("tray", "is_newer", str(index), vendored,
                core_updates.is_newer(installed, latest))

    out["release_from"] = []
    for index, data in enumerate(corpus.RELEASE_FROM_CASES):
        vendored = app_update._release_from(data)
        out["release_from"].append({"input": data, "output": vendored})
        compare("tray", "release_from", str(index), vendored,
                core_updates.release_from(data))

    out["safe_url"] = []
    for index, url in enumerate(corpus.SAFE_URL_CASES):
        try:
            vendored = updates_mod._safe_url(url)
            vendored_out = ("ok", vendored)
        except ValueError as exc:
            vendored_out = ("err", str(exc))
        out["safe_url"].append({"input": url, "output": vendored_out})
        try:
            core_out = ("ok", core_updates.safe_url(url))
        except ValueError as exc:
            core_out = ("err", str(exc))
        compare("tray", "safe_url", str(index), vendored_out, core_out)

    out["parse_release"] = []
    for name, data in corpus.PARSE_RELEASE_CASES:
        vendored = app_update._parse_release(data)
        out["parse_release"].append({"name": name, "input": data,
                                     "output": vendored})
        compare("tray", "parse_release", name, vendored,
                core_updates.parse_release(data))
    return out


def capture_omarchy(updater) -> dict:
    out: dict = {}

    out["strip_v"] = []
    for index, text in enumerate(corpus.STRIP_V_CASES):
        vendored = updater._strip_v(text)
        out["strip_v"].append({"input": text, "output": vendored})
        compare("omarchy", "strip_v", str(index), vendored,
                core_updates.strip_v(text))

    out["package_key"] = []
    for index, text in enumerate(corpus.PACKAGE_KEY_CASES):
        vendored = updater._package_key(text)
        out["package_key"].append({"input": text, "output": vendored})
        compare("omarchy", "package_key", str(index), vendored,
                core_updates.package_key(text))

    out["package_compare"] = []
    for index, (installed, latest) in enumerate(corpus.PACKAGE_COMPARE_CASES):
        vendored = updater._package_compare(installed, latest)
        out["package_compare"].append({"input": [installed, latest],
                                       "output": vendored})
        compare("omarchy", "package_compare", str(index), vendored,
                core_updates.package_compare(installed, latest))

    out["is_outdated"] = []
    for index, (installed, latest) in enumerate(corpus.IS_OUTDATED_CASES):
        vendored = updater._is_outdated(installed, latest)
        out["is_outdated"].append({"input": [installed, latest],
                                   "output": vendored})
        compare("omarchy", "is_outdated", str(index), vendored,
                core_updates.is_outdated(installed, latest))
    return out


def main() -> int:
    app_update, updates_mod = load_tray()
    golden: dict = {"tray": capture_tray(app_update, updates_mod)}
    print("OK tray-сторона захвачена")

    updater = load_omarchy()
    if updater is None:
        print("omarchy-сторона недоступна — захват прерван")
        return 1
    golden["omarchy"] = capture_omarchy(updater)
    print("OK omarchy-сторона захвачена")

    if _failures:
        print("САМОВЕРИФИКАЦИЯ ПРОВАЛИВА — golden НЕ записан:")
        for item in _failures:
            print("  ", item)
        return 1

    GOLDEN.parent.mkdir(parents=True, exist_ok=True)
    GOLDEN.write_text(json.dumps(golden, ensure_ascii=False, indent=1,
                                 sort_keys=True) + "\n", encoding="utf-8")
    total = sum(len(v) for v in golden["tray"].values()) \
        + sum(len(v) for v in golden["omarchy"].values())
    print(f"записано кейсов: {total} → {GOLDEN.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
