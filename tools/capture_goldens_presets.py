#!/usr/bin/env python3
"""Захват golden-конфигов пресетов (4G; D-050 — единый контракт).

Паттерн 3C/4B/…/4F (``capture_goldens_transfer.py``): входы — единый
источник ``tests/presets_corpus.py``; захват — из вендоренных
``bypass_tray.presets`` (tray-сторона) и ``omavpn_core.presets``
(omarchy-сторона); САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до
записи — расхождение прерывает захват.

Шов ``defaults``: захват подставляет релевантные subset-дефолты
(tray: ключи ``values`` пресетов из ``config.DEFAULTS``; omarchy:
``PRESET_KEYS`` из ``config.DEFAULT_SETTINGS``) и хранит их в golden —
тест самодостаточен.

D-050 (решение владельца 10.12.2026): контракты слиты — единые apply/
active («чистота + снимок», каталог — параметр). Секция ``unified``
захватывается ИЗ ЯДРА (вендоренного оригинала у новой семантики нет) с
самосверкой инвариантов: чистота (вход не меняется), round-trip (``active``
находит id по снимку), снимок == значения, чужие ключи сохранены,
``PresetError`` — тип и текст. Секция omarchy ``apply`` (мутация) —
удалена: семантика заменена unified; живое сравнение вендоренного
omarchy с ядром (общие поля плана) живёт в ``test_presets_tray.py`` до
делегирования 5G.2. Tray_-атомы первого слоя (склад D-036) — golden-
секции живы, пока живы атомы (удаление 5H).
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
    # D-050: секция apply (мутация) удалена — семантика заменена unified;
    # живое сравнение вендоренного omarchy живёт в test_presets_tray.py.
    out: dict = {}
    defaults_subset = {key: config.DEFAULT_SETTINGS[key]
                       for key in presets_mod.PRESET_KEYS
                       if key in config.DEFAULT_SETTINGS}

    out["active"] = []
    for name, settings in corpus.OMARCHY_ACTIVE_CASES:
        vendored = presets_mod.active(settings)
        out["active"].append({"name": name, "input": settings,
                              "defaults": defaults_subset,
                              "output": vendored})
        compare("omarchy", "active", name, vendored,
                core_presets.active(settings, defaults=defaults_subset))
    return out


def _catalog(name: str):
    """Каталог единого контракта по имени (корпус → объект ядра)."""
    return {"omarchy": core_presets.PRESETS,
            "tray": core_presets.TRAY_PRESETS}[name]


def _sort_input(value):
    """Рекурсивная сортировка ключей словарей: golden пишется с
    ``sort_keys=True``, и порядок обхода вложенных снимков при захвате
    должен совпадать с порядком JSON-раунд-трипа (иначе ``changed_keys``
    — список в порядке снимка — разъедется)."""
    if isinstance(value, dict):
        return {key: _sort_input(value[key]) for key in sorted(value)}
    if isinstance(value, list):
        return [_sort_input(item) for item in value]
    return value


def _defaults_subset(catalog_name: str, config_om, presets_om,
                     config_tray, presets_tray) -> dict:
    """Subset-дефолты каталога из настроек приложения (шов defaults)."""
    if catalog_name == "omarchy":
        keys: set = set()
        for preset in presets_om.PRESETS:
            keys.update(preset["values"].keys())
        return {key: config_om.DEFAULT_SETTINGS[key]
                for key in keys if key in config_om.DEFAULT_SETTINGS}
    keys = set()
    for preset in presets_tray.PRESETS:
        keys.update(preset["values"].keys())
    return {key: config_tray.DEFAULTS[key]
            for key in keys if key in config_tray.DEFAULTS}


def capture_unified(config_om, presets_om, config_tray, presets_tray) -> dict:
    """Golden единого контракта (D-050) — захват ИЗ ЯДРА.

    Вендоренного оригинала у новой семантики нет, самосверка —
    инварианты: чистота (вход не меняется), снимок == значения, значения
    применены, round-trip (``active`` находит id по снимку), changed —
    независимый пересчёт, ``PresetError`` — тип и текст.
    """
    out: dict = {"apply": [], "active": []}

    for name, base, preset_id, catalog_name in corpus.UNIFIED_APPLY_CASES:
        catalog = _catalog(catalog_name)
        defaults = _defaults_subset(catalog_name, config_om, presets_om,
                                    config_tray, presets_tray)
        base = _sort_input(base)
        fresh = copy.deepcopy(base) if isinstance(base, dict) else base
        original = copy.deepcopy(fresh)
        plan = None
        try:
            plan = core_presets.apply(fresh, preset_id, catalog=catalog,
                                      defaults=defaults)
            result = plan
        except Exception as exc:  # noqa: BLE001
            result = {"error": {"type": type(exc).__name__,
                                "text": str(exc)}}
        if fresh != original:
            _failures.append(f"unified/apply/{name}: НЕЧЕСТНОСТЬ — "
                             "входной словарь изменён")
        if plan is not None:
            if plan["settings"].get("scenario_snapshot") != plan["values"]:
                _failures.append(f"unified/apply/{name}: снимок != значения")
            for key, want in plan["values"].items():
                if plan["settings"][key] != want:
                    _failures.append(f"unified/apply/{name}: "
                                     f"{key} не применён")
            found = core_presets.active(plan["settings"], catalog=catalog,
                                        defaults=defaults)
            expected_id = str(preset_id or "").strip()
            if found["id"] != expected_id:
                _failures.append(f"unified/apply/{name}: round-trip не сошёлся "
                                 f"({found['id']!r} != {expected_id!r})")
            recomputed = sorted(
                key for key, want in plan["values"].items()
                if not core_presets._same(
                    key, fresh.get(key, defaults.get(key)), want))
            if sorted(plan["changed"]) != recomputed:
                _failures.append(f"unified/apply/{name}: changed не сошёлся "
                                 f"({plan['changed']!r} != {recomputed!r})")
        out["apply"].append({"name": name,
                             "input": [base, preset_id, catalog_name],
                             "defaults": defaults, "output": result})

    for name, settings, catalog_name in corpus.UNIFIED_ACTIVE_CASES:
        catalog = _catalog(catalog_name)
        defaults = _defaults_subset(catalog_name, config_om, presets_om,
                                    config_tray, presets_tray)
        settings = _sort_input(settings)
        result = core_presets.active(settings, catalog=catalog,
                                     defaults=defaults)
        out["active"].append({"name": name, "input": settings,
                              "catalog": catalog_name, "defaults": defaults,
                              "output": result})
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

    golden["unified"] = capture_unified(config_om, presets_om,
                                        config, presets_tray)
    print("OK единый контракт (D-050) захвачен")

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
        + sum(len(v) for v in golden["unified"].values()) \
        + sum(len(v) for v in golden["omarchy"].values())
    print(f"записано кейсов: {total} → {GOLDEN.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
