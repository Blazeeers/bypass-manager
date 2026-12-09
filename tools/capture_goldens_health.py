#!/usr/bin/env python3
"""Захват golden-конфигов health с обеих сторон (фаза 4, подшаг 4C).

Паттерн 3C/4B (``capture_goldens_routes.py``): входы — единый источник
``tests/health_corpus.py``; захват — из вендоренных источников
(``apps/bypass-tray/src/bypass_tray/health.py`` + ``config.py`` и
``apps/bypass-omarchy/lib/omavpn_core/liveness.py``); САМОВЕРИФИКАЦИЯ:
каждый кейс сверяется с ядром до записи — расхождение прерывает захват.

Стороны (D-032): tray — вердикты/пункты/нормализация ``health_items``;
omarchy — ``liveness.changed``. Запуск (Linux; omavpn_core.liveness
импортируется и на Windows — fcntl под guard'ом, но правило единого
skip'а сохранено).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import health_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import health as core_health  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "health_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import config, health  # noqa: PLC0415
    return health, config


def load_omarchy():
    sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import liveness  # noqa: PLC0415
    except ImportError as exc:
        print(f"omavpn_core.liveness не импортируется: {exc}")
        return None
    return liveness


def capture_tray(health, config) -> dict:
    out: dict = {}

    out["verdict"] = []
    for name, items in corpus.VERDICT_CASES:
        result = health.verdict(items)
        out["verdict"].append({"name": name, "input": items,
                               "output": result})
        compare("tray", "verdict", name, result, core_health.verdict(items))

    out["why"] = []
    for index, result_probe in enumerate(corpus.WHY_CASES):
        value = health._why(result_probe)
        out["why"].append({"input": result_probe, "output": value})
        compare("tray", "why", str(index), value,
                core_health.why(result_probe))

    out["custom_item_state"] = []
    for index, (record, ok) in enumerate(corpus.CUSTOM_STATE_CASES):
        value = health._custom_state(record, ok)
        out["custom_item_state"].append({"record": record, "ok": ok,
                                         "output": value})
        compare("tray", "custom_item_state", str(index), value,
                core_health.custom_item_state(record, ok))

    out["proxied_groups"] = []
    for name, cfg, proxy in corpus.PROXIED_GROUPS_CASES:
        value = health._proxied_groups(cfg, proxy)
        out["proxied_groups"].append({"name": name, "cfg": cfg,
                                      "proxy": proxy, "output": list(value)})
        compare("tray", "proxied_groups", name, list(value),
                list(core_health.proxied_groups(cfg, proxy)))

    out["normalise_health_items"] = []
    for name, value in corpus.HEALTH_ITEMS_CASES:
        items, problems = config.normalise_health_items(value)
        out["normalise_health_items"].append(
            {"name": name, "input": value, "items": items,
             "problems": problems})
        core_items, core_problems = core_health.normalise_health_items(value)
        compare("tray", "normalise_health_items", name, items, core_items)
        compare("tray", "normalise_health_items-problems", name,
                problems, core_problems)

    out["default_health_items"] = config._default_health_items()
    compare("tray", "default_health_items", "structure",
            config._default_health_items(),
            core_health.default_health_items())

    out["normalise_expect"] = []
    for index, value in enumerate(corpus.EXPECT_CASES):
        result = config._normalise_expect(value)
        out["normalise_expect"].append({"input": value, "output": result})
        compare("tray", "normalise_expect", str(index), result,
                core_health.normalise_expect(value))

    out["health_text"] = []
    for index, (value, limit) in enumerate(corpus.TEXT_CASES):
        result = config._health_text(value, limit)
        out["health_text"].append({"input": [value, limit], "output": result})
        compare("tray", "health_text", str(index), result,
                core_health.health_text(value, limit))

    out["health_bool"] = []
    for index, (value, default) in enumerate(corpus.BOOL_CASES):
        result = config._health_bool(value, default)
        out["health_bool"].append({"input": [value, default],
                                   "output": result})
        compare("tray", "health_bool", str(index), result,
                core_health.health_bool(value, default))

    out["health_timeout"] = []
    for index, value in enumerate(corpus.TIMEOUT_CASES):
        result = config._health_timeout(value)
        out["health_timeout"].append({"input": value, "output": result})
        compare("tray", "health_timeout", str(index), result,
                core_health.health_timeout(value))

    out["health_via"] = []
    for index, value in enumerate(corpus.VIA_CASES):
        result = config._health_via(value)
        out["health_via"].append({"input": value, "output": result})
        compare("tray", "health_via", str(index), result,
                core_health.health_via(value))

    out["health_level"] = []
    for index, (item_id, value, kind) in enumerate(corpus.LEVEL_CASES):
        result = config._health_level(item_id, value, kind)
        out["health_level"].append({"input": [item_id, value, kind],
                                    "output": result})
        compare("tray", "health_level", str(index), result,
                core_health.health_level(item_id, value, kind))

    out["valid_https_target"] = []
    for index, target in enumerate(corpus.HTTPS_TARGET_CASES):
        result = config._valid_https_target(target)
        out["valid_https_target"].append({"input": target, "output": result})
        compare("tray", "valid_https_target", str(index), result,
                core_health.valid_https_target(target))

    out["valid_tcp_target"] = []
    for index, target in enumerate(corpus.TCP_TARGET_CASES):
        result = config._valid_tcp_target(target)
        out["valid_tcp_target"].append({"input": target, "output": result})
        compare("tray", "valid_tcp_target", str(index), result,
                core_health.valid_tcp_target(target))
    return out


def capture_omarchy(liveness) -> dict:
    out: dict = {}
    out["liveness_changed"] = []
    for name, previous, current in corpus.LIVENESS_CHANGED_CASES:
        result = liveness.changed(previous, current)
        out["liveness_changed"].append({"name": name, "previous": previous,
                                        "current": current, "output": result})
        compare("omarchy", "liveness_changed", name, result,
                core_health.liveness_changed(previous, current))
    return out


def main() -> int:
    health, config = load_tray()
    golden: dict = {"tray": capture_tray(health, config)}
    print("OK tray-сторона захвачена")

    liveness = load_omarchy()
    if liveness is None:
        print("omarchy-сторона недоступна — захват прерван")
        return 1
    golden["omarchy"] = capture_omarchy(liveness)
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
