#!/usr/bin/env python3
"""Захват golden-конфигов пресетов (фаза 4, подшаг 4G).

Паттерн 3C/4B/…/4F (``capture_goldens_transfer.py``): входы — единый
источник ``tests/presets_corpus.py``; захват — из вендоренных
``bypass_tray.presets`` (tray-сторона) и ``omavpn_core.presets``
(omarchy-сторона); САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до
записи — расхождение прерывает захват.

Шов ``defaults``: захват подставляет релевантные subset-дефолты
(tray: ключи ``values`` пресетов из ``config.DEFAULTS``; omarchy:
``PRESET_KEYS`` из ``config.DEFAULT_SETTINGS``) и хранит их в golden —
тест самодостаточен. Контракты apply/active сторон несовместимы (D-036):
tray — новый словарь + matching-active; omarchy — мутация + snapshot +
PresetError; ядро несёт обе семантики, сверка — каждая со своим эталоном.
"""

from __future__ import annotations

import copy
import json
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import presets_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import presets as core_presets  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "presets_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import config, presets  # noqa: PLC0415
    return config, presets


def load_omarchy():
    sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import config, presets  # noqa: PLC0415
    except ImportError as exc:
        print(f"omavpn_core.presets не импортируется: {exc}")
        return None
    return config, presets


def _tray_defaults_subset(presets_mod, config, value_keys) -> dict:
    return {key: config.DEFAULTS[key] for key in value_keys
            if key in config.DEFAULTS}


def capture_tray(config, presets_mod) -> dict:
    out: dict = {}

    out["tray_apply"] = []
    for name, cfg, preset_id in corpus.TRAY_APPLY_CASES:
        base = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        vendored = presets_mod.apply(base, preset_id)
        core_out = core_presets.tray_apply(
            copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg, preset_id)
        out["tray_apply"].append({"name": name, "input": [cfg, preset_id],
                                  "output": vendored})
        compare("tray", "tray_apply", name, vendored, core_out)

    out["tray_get"] = []
    for index, preset_id in enumerate(corpus.TRAY_GET_CASES):
        vendored = presets_mod.get(preset_id)
        out["tray_get"].append({"input": preset_id, "output": vendored})
        compare("tray", "tray_get", str(index), vendored,
                core_presets.tray_get(preset_id))

    out["tray_title"] = []
    for index, preset_id in enumerate(corpus.TRAY_GET_CASES):
        vendored = presets_mod.title(preset_id)
        out["tray_title"].append({"input": preset_id, "output": vendored})
        compare("tray", "tray_title", str(index), vendored,
                core_presets.tray_title(preset_id))

    out["tray_matches"] = []
    for name, cfg, preset_id in corpus.TRAY_MATCHES_CASES:
        preset = presets_mod.get(preset_id)
        values = preset["values"] if preset else {}
        subset = _tray_defaults_subset(presets_mod, config, values.keys())
        vendored = presets_mod._matches(cfg, values)
        out["tray_matches"].append({"name": name, "input": cfg,
                                    "preset_id": preset_id, "values": values,
                                    "defaults": subset, "output": vendored})
        compare("tray", "tray_matches", name, vendored,
                core_presets.tray_matches(cfg, values, subset))

    out["tray_active"] = []
    value_keys = set()
    for preset in presets_mod.PRESETS:
        value_keys.update(preset["values"].keys())
    active_subset = _tray_defaults_subset(presets_mod, config, value_keys)
    for name, cfg in corpus.TRAY_ACTIVE_CASES:
        vendored = presets_mod.active(cfg)
        out["tray_active"].append({"name": name, "input": cfg,
                                   "defaults": active_subset,
                                   "output": vendored})
        compare("tray", "tray_active", name, vendored,
                core_presets.tray_active(cfg, active_subset))

    # tray-сценарии новичков (подшаг 4K, хвост D-036)
    scenario_keys = set()
    for scenario in presets_mod.SCENARIOS:
        scenario_keys.update(scenario["values"].keys())
    scenario_subset = _tray_defaults_subset(presets_mod, config, scenario_keys)

    out["tray_get_scenario"] = []
    for index, scenario_id in enumerate(corpus.TRAY_GET_SCENARIO_CASES):
        vendored = presets_mod.get_scenario(scenario_id)
        out["tray_get_scenario"].append({"input": scenario_id,
                                         "output": vendored})
        compare("tray", "tray_get_scenario", str(index), vendored,
                core_presets.tray_get_scenario(scenario_id))

    out["tray_apply_scenario"] = []
    for name, cfg, scenario_id in corpus.TRAY_SCENARIO_APPLY_CASES:
        fresh_v = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        vendored = presets_mod.apply_scenario(fresh_v, scenario_id)
        fresh_c = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        core_out = core_presets.tray_apply_scenario(fresh_c, scenario_id,
                                                    scenario_subset)
        out["tray_apply_scenario"].append({"name": name,
                                           "input": [cfg, scenario_id],
                                           "defaults": scenario_subset,
                                           "output": vendored})
        compare("tray", "tray_apply_scenario", name, vendored, core_out)

    out["tray_scenario_state"] = []
    for name, cfg in corpus.TRAY_SCENARIO_STATE_CASES:
        fresh_v = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        vendored = presets_mod.scenario_state(fresh_v)
        fresh_c = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        core_out = core_presets.tray_scenario_state(fresh_c, scenario_subset)
        out["tray_scenario_state"].append({"name": name, "input": cfg,
                                           "defaults": scenario_subset,
                                           "output": vendored})
        compare("tray", "tray_scenario_state", name, vendored, core_out)
    return out


def capture_omarchy(config, presets_mod) -> dict:
    out: dict = {}
    defaults_subset = {key: config.DEFAULT_SETTINGS[key]
                       for key in presets_mod.PRESET_KEYS
                       if key in config.DEFAULT_SETTINGS}

    out["apply"] = []
    for name, base, preset_id in corpus.OMARCHY_APPLY_CASES:
        fresh = copy.deepcopy(base) if isinstance(base, dict) else base
        try:
            vendored = ("ok", presets_mod.apply(fresh, preset_id))
        except Exception as exc:  # noqa: BLE001
            vendored = ("err", type(exc).__name__, str(exc))
        # apply падает ДО мутации — fresh остаётся базой и в err-кейсах
        mutated = fresh
        fresh2 = copy.deepcopy(base) if isinstance(base, dict) else base
        try:
            core_out = ("ok", core_presets.apply(fresh2, preset_id,
                                                 defaults=defaults_subset))
        except Exception as exc:  # noqa: BLE001
            core_out = ("err", type(exc).__name__, str(exc))
        mutated2 = fresh2
        out["apply"].append({"name": name, "input": [base, preset_id],
                             "defaults": defaults_subset,
                             "output": vendored, "mutated": mutated})
        compare("omarchy", "apply", name, vendored, core_out)
        compare("omarchy", "apply-mutated", name, mutated, mutated2)

    out["active"] = []
    for name, settings in corpus.OMARCHY_ACTIVE_CASES:
        vendored = presets_mod.active(settings)
        out["active"].append({"name": name, "input": settings,
                              "defaults": defaults_subset,
                              "output": vendored})
        compare("omarchy", "active", name, vendored,
                core_presets.active(settings, defaults=defaults_subset))
    return out


def main() -> int:
    config, presets_tray = load_tray()
    golden: dict = {"tray": capture_tray(config, presets_tray)}
    print("OK tray-сторона захвачена")

    loaded = load_omarchy()
    if loaded is None:
        print("omarchy-сторона недоступна — захват прерван")
        return 1
    config_om, presets_om = loaded
    golden["omarchy"] = capture_omarchy(config_om, presets_om)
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
