#!/usr/bin/env python3
"""Захват golden-конфигов transfer (фаза 4, подшаг 4F).

Паттерн 3C/4B/4C/4D/4E (``capture_goldens_updates.py``): входы — единый
источник ``tests/transfer_corpus.py``; захват — из вендоренных
``bypass_tray.transfer`` (tray-сторона) и ``omavpn_core.transfer``
(omarchy-сторона); САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до
записи — расхождение прерывает захват.

Шов ``known_keys`` (tray ``settings_from`` итерирует ``config.DEFAULTS``):
захват подставляет реальные ключи ``DEFAULTS`` tray и хранит их в golden
(тест самодостаточен). Корпус JSON-безопасен (bytes-payload/object()/
слишком большой payload — юнит-тесты, не golden).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import transfer_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import transfer as core_transfer  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "transfer_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import config, transfer  # noqa: PLC0415
    return config, transfer


def load_omarchy():
    sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import transfer  # noqa: PLC0415
    except ImportError as exc:
        print(f"omavpn_core.transfer не импортируется: {exc}")
        return None
    return transfer


def capture_tray(config, transfer) -> dict:
    out: dict = {}
    known_keys = list(config.DEFAULTS.keys())

    out["settings_from"] = []
    for index, (cfg, include_secrets) in enumerate(corpus.SETTINGS_FROM_CASES):
        vendored = transfer._settings_from(cfg, include_secrets)
        core_out = core_transfer.settings_from(cfg, include_secrets,
                                               known_keys)
        out["settings_from"].append({"input": [cfg, include_secrets],
                                     "known_keys": known_keys,
                                     "output": vendored})
        compare("tray", "settings_from", str(index), vendored, core_out)

    out["routes"] = []
    for name, cfg in corpus.ROUTES_CASES:
        payload = transfer._routes_payload(cfg)
        safe = transfer._routes_for_export(cfg, False)
        full = transfer._routes_for_export(cfg, True)
        out["routes"].append({"name": name, "input": cfg,
                              "payload": payload, "safe": safe, "full": full})
        compare("tray", "routes_payload", name, payload,
                core_transfer.routes_payload(cfg))
        compare("tray", "routes_for_export_safe", name, safe,
                core_transfer.routes_for_export(cfg, False))
        compare("tray", "routes_for_export_full", name, full,
                core_transfer.routes_for_export(cfg, True))

    out["coerce_setting"] = []
    for index, case in enumerate(corpus.COERCE_SETTING_CASES):
        vendored = transfer._coerce_setting(*case)
        out["coerce_setting"].append({"input": list(case),
                                      "output": list(vendored)})
        compare("tray", "coerce_setting", str(index), list(vendored),
                list(core_transfer.coerce_setting(*case)))

    out["mode_setting"] = []
    for index, value in enumerate(corpus.MODE_SETTING_CASES):
        vendored = transfer._mode_setting(value)
        out["mode_setting"].append({"input": value, "output": vendored})
        compare("tray", "mode_setting", str(index), vendored,
                core_transfer.mode_setting(value))
    return out


def capture_omarchy(transfer) -> dict:
    out: dict = {}

    out["decode"] = []
    for name, payload in corpus.DECODE_CASES:
        vendored = transfer._decode(payload)
        out["decode"].append({"name": name, "input": payload,
                              "output": [vendored[0], vendored[1],
                                         vendored[2]]})
        compare("omarchy", "decode", name, list(vendored),
                list(core_transfer.decode(payload)))

    out["count_links"] = []
    for index, case in enumerate(corpus.COUNT_LINKS_CASES):
        vendored = transfer._count_links(case[0])
        out["count_links"].append({"input": case[0], "output": vendored})
        compare("omarchy", "count_links", str(index), vendored,
                core_transfer.count_links(case[0]))

    out["coerce"] = []
    for index, case in enumerate(corpus.COERCE_CASES):
        vendored = transfer._coerce(*case)
        out["coerce"].append({"input": list(case), "output": list(vendored)})
        compare("omarchy", "coerce", str(index), list(vendored),
                list(core_transfer.coerce(*case)))

    out["profile_map"] = []
    for index, case in enumerate(corpus.PROFILE_MAP_CASES):
        vendored = transfer._profile_map(case[0])
        out["profile_map"].append({"input": case[0], "output": vendored})
        compare("omarchy", "profile_map", str(index), vendored,
                core_transfer.profile_map(case[0]))

    out["routing_signature"] = []
    for index, case in enumerate(corpus.ROUTING_SIGNATURE_CASES):
        vendored = transfer._routing_signature(case[0])
        out["routing_signature"].append({"input": case[0],
                                         "output": [list(vendored[0]),
                                                    vendored[1]]})
        compare("omarchy", "routing_signature", str(index),
                [list(vendored[0]), vendored[1]],
                [list(core_transfer.routing_signature(case[0])[0]),
                 core_transfer.routing_signature(case[0])[1]])

    out["enabled_routing_conflicts"] = []
    for name, old, new in corpus.CONFLICTS_CASES:
        vendored = transfer._enabled_routing_conflicts(old, new)
        out["enabled_routing_conflicts"].append(
            {"name": name, "old": old, "new": new, "output": vendored})
        compare("omarchy", "enabled_routing_conflicts", name, vendored,
                core_transfer.enabled_routing_conflicts(old, new))

    out["fail"] = []
    for error, extra in corpus.FAIL_CASES:
        vendored = transfer._fail(error, **extra)
        out["fail"].append({"input": [error, extra], "output": vendored})
        compare("omarchy", "fail", error, vendored,
                core_transfer.fail(error, **extra))
    return out


def main() -> int:
    config, transfer_tray = load_tray()
    golden: dict = {"tray": capture_tray(config, transfer_tray)}
    print("OK tray-сторона захвачена")

    transfer_om = load_omarchy()
    if transfer_om is None:
        print("omarchy-сторона недоступна — захват прерван")
        return 1
    golden["omarchy"] = capture_omarchy(transfer_om)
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
