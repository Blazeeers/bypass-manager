"""Пресеты: tray-каталог + matching-семантика и omarchy-apply/active (4G, D-036).

Три слоя сверки (паттерн 3C/4B/…/4F):
1. замороженные goldens (``tests/goldens/presets_corpus.json`` — захват
   ``tools/capture_goldens_presets.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными ``bypass_tray.presets`` и
   ``omavpn_core.presets``;
3. юниты: несовместимость контрактов сторон (tray: новый словарь +
   matching-active; omarchy: мутация + snapshot + PresetError) и шов
   ``defaults``.

Контракты apply/active НЕсовместимы — ядро несёт обе семантики (omarchy
канонические ``apply``/``active`` + tray ``tray_*``); единый контракт —
решение фазы 5+. Подсистема сценариев новичков — отложение (tray-
специфична, переплетена с ``config``).
"""

from __future__ import annotations

import copy
import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import presets_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import presets as core_presets  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "presets_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import config, presets  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray presets не импортируется: {exc}")
    return config, presets


def _load_omarchy():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-omarchy" / "lib"))
    try:
        from omavpn_core import config, presets  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"omavpn_core.presets не импортируется: {exc}")
    return config, presets


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_apply"],
                         ids=[item["name"] for item in GOLDEN["tray"]["tray_apply"]])
def test_golden_tray_apply(case) -> None:
    cfg, preset_id = case["input"]
    assert core_presets.tray_apply(cfg, preset_id) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_get"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["tray_get"]])
def test_golden_tray_get(case) -> None:
    assert core_presets.tray_get(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_title"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["tray_title"]])
def test_golden_tray_title(case) -> None:
    assert core_presets.tray_title(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_matches"],
                         ids=[item["name"] for item in GOLDEN["tray"]["tray_matches"]])
def test_golden_tray_matches(case) -> None:
    assert core_presets.tray_matches(case["input"], case["values"],
                                     case["defaults"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_active"],
                         ids=[item["name"] for item in GOLDEN["tray"]["tray_active"]])
def test_golden_tray_active(case) -> None:
    assert core_presets.tray_active(case["input"],
                                    case["defaults"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_get_scenario"],
                         ids=[str(item["input"])
                              for item in GOLDEN["tray"]["tray_get_scenario"]])
def test_golden_tray_get_scenario(case) -> None:
    result = core_presets.tray_get_scenario(case["input"])
    expected = case["output"]
    if result is None:
        assert expected is None
        return
    # ``restart`` — tuple в ядре, список в golden (JSON): нормализуем
    assert {**result, "restart": list(result["restart"])} == expected


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_apply_scenario"],
                         ids=[item["name"]
                              for item in GOLDEN["tray"]["tray_apply_scenario"]])
def test_golden_tray_apply_scenario(case) -> None:
    cfg, scenario_id = case["input"]
    result = core_presets.tray_apply_scenario(
        copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg,
        scenario_id, case["defaults"])
    # ``restart`` — tuple в ядре, список в golden (JSON): нормализуем
    assert {**result, "restart": list(result["restart"])} == case["output"], \
        case["name"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["tray_scenario_state"],
                         ids=[item["name"]
                              for item in GOLDEN["tray"]["tray_scenario_state"]])
def test_golden_tray_scenario_state(case) -> None:
    cfg = case["input"]
    assert core_presets.tray_scenario_state(
        copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg,
        case["defaults"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["apply"],
                         ids=[item["name"] for item in GOLDEN["omarchy"]["apply"]])
def test_golden_omarchy_apply(case) -> None:
    base, preset_id = case["input"]
    defaults = case["defaults"]
    fresh = copy.deepcopy(base) if isinstance(base, dict) else base
    try:
        result = ("ok", core_presets.apply(fresh, preset_id, defaults=defaults))
    except Exception as exc:  # noqa: BLE001
        result = ("err", type(exc).__name__, str(exc))
    assert list(result) == case["output"], case["name"]
    assert fresh == case["mutated"], case["name"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["active"],
                         ids=[item["name"] for item in GOLDEN["omarchy"]["active"]])
def test_golden_omarchy_active(case) -> None:
    assert core_presets.active(case["input"],
                               defaults=case["defaults"]) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_tray_presets_match_core() -> None:
    config, presets_mod = _load_tray()
    for name, cfg, preset_id in corpus.TRAY_APPLY_CASES:
        base = copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg
        assert presets_mod.apply(base, preset_id) == \
            core_presets.tray_apply(
                copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg,
                preset_id), name
    for index, preset_id in enumerate(corpus.TRAY_GET_CASES):
        assert presets_mod.get(preset_id) == core_presets.tray_get(preset_id), index
        assert presets_mod.title(preset_id) == \
            core_presets.tray_title(preset_id), index
    for name, cfg, preset_id in corpus.TRAY_MATCHES_CASES:
        preset = presets_mod.get(preset_id)
        values = preset["values"] if preset else {}
        subset = {key: config.DEFAULTS[key] for key in values
                  if key in config.DEFAULTS}
        assert presets_mod._matches(cfg, values) == \
            core_presets.tray_matches(cfg, values, subset), name
    value_keys = set()
    for preset in presets_mod.PRESETS:
        value_keys.update(preset["values"].keys())
    active_subset = {key: config.DEFAULTS[key] for key in value_keys
                     if key in config.DEFAULTS}
    for name, cfg in corpus.TRAY_ACTIVE_CASES:
        assert presets_mod.active(cfg) == \
            core_presets.tray_active(cfg, active_subset), name


def test_live_tray_scenarios_match_core() -> None:
    config, presets_mod = _load_tray()
    keys = set()
    for scenario in presets_mod.SCENARIOS:
        keys.update(scenario["values"].keys())
    subset = {key: config.DEFAULTS[key] for key in keys
              if key in config.DEFAULTS}
    for index, scenario_id in enumerate(corpus.TRAY_GET_SCENARIO_CASES):
        assert presets_mod.get_scenario(scenario_id) == \
            core_presets.tray_get_scenario(scenario_id), index
    for name, cfg, scenario_id in corpus.TRAY_SCENARIO_APPLY_CASES:
        v = presets_mod.apply_scenario(
            copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg, scenario_id)
        c = core_presets.tray_apply_scenario(
            copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg,
            scenario_id, subset)
        assert v == c, name  # restart — tuple с обеих сторон
    for name, cfg in corpus.TRAY_SCENARIO_STATE_CASES:
        v = presets_mod.scenario_state(
            copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg)
        c = core_presets.tray_scenario_state(
            copy.deepcopy(cfg) if isinstance(cfg, dict) else cfg, subset)
        assert v == c, name


def test_live_omarchy_presets_match_core() -> None:
    config, presets_mod = _load_omarchy()
    subset = {key: config.DEFAULT_SETTINGS[key]
              for key in presets_mod.PRESET_KEYS
              if key in config.DEFAULT_SETTINGS}
    for name, base, preset_id in corpus.OMARCHY_APPLY_CASES:
        fresh = copy.deepcopy(base) if isinstance(base, dict) else base
        try:
            vendored = ("ok", presets_mod.apply(fresh, preset_id))
        except Exception as exc:  # noqa: BLE001
            vendored = ("err", type(exc).__name__, str(exc))
        fresh2 = copy.deepcopy(base) if isinstance(base, dict) else base
        try:
            core_out = ("ok", core_presets.apply(fresh2, preset_id,
                                                 defaults=subset))
        except Exception as exc:  # noqa: BLE001
            core_out = ("err", type(exc).__name__, str(exc))
        assert vendored == core_out, name
    for name, settings in corpus.OMARCHY_ACTIVE_CASES:
        assert presets_mod.active(settings) == \
            core_presets.active(settings, defaults=subset), name


# ------------------------------------------------------- юниты (D-036)

def test_contracts_are_incompatible() -> None:
    # tray apply — НОВЫЙ словарь; omarchy apply — МУТАЦИЯ + PresetError
    cfg = {"routing_mode": "all"}
    tray_out = core_presets.tray_apply(cfg, "zapret")
    assert cfg == {"routing_mode": "all"}          # tray не тронул cfg
    assert tray_out is not cfg                      # новый словарь
    assert tray_out["routing_mode"] == "blocked"

    settings = {"routing_mode": "all"}
    result = core_presets.apply(settings, "just")   # omarchy — мутация
    assert settings["routing_mode"] == "normal"     # изменён на месте
    assert result["ok"] is True and "changed" in result


def test_tray_apply_unknown_id_returns_same_object() -> None:
    cfg = {"routing_mode": "blocked"}
    # признак «не применено»: тот же объект
    assert core_presets.tray_apply(cfg, "нет-такого") is cfg


def test_omarchy_apply_unknown_id_raises_preset_error() -> None:
    with pytest.raises(core_presets.PresetError):
        core_presets.apply({}, "нет-такого")


def test_tray_active_is_matching_omarchy_is_snapshot() -> None:
    # tray active — matching по значениям (снимка нет);
    # omarchy active — по scenario_snapshot
    cfg = {"routing_mode": "blocked", "youtube_via_vpn": False,
           "blocked_list_enabled": True}
    assert core_presets.tray_active(cfg, {}) == "zapret"  # matching
    # omarchy: без snapshot — не активен, даже если значения совпадают
    assert core_presets.active(cfg)["active"] is False


def test_tray_defaults_seam() -> None:
    # шов defaults: отсутствующие ключи берутся из defaults (не из приложения)
    defaults = {"routing_mode": "blocked", "youtube_via_vpn": False,
                "blocked_list_enabled": True}
    assert core_presets.tray_matches({}, defaults, defaults) is True
    assert core_presets.tray_active({}, defaults) == "zapret"


# ------------------------------------------- tray-сценарии (подшаг 4K, D-036)

def test_tray_scenario_catalog_matches_vendored() -> None:
    # каталог и константа — побайтовая копия tray (ловит опечатки в строках)
    _config, presets_mod = _load_tray()
    assert core_presets.TRAY_SCENARIOS == presets_mod.SCENARIOS
    assert (core_presets.TRAY_ZAPRET_MISSING_WARNING
            == presets_mod.ZAPRET_MISSING_WARNING)


def test_tray_scenario_defaults_seam() -> None:
    # с defaults={} булевы ключи «изменены» (None != False/True)
    result = core_presets.tray_apply_scenario({}, "just", {})
    assert "youtube_via_vpn" in result["changed"]
    assert "blocked_list_enabled" in result["changed"]
    # defaults совпадают со сценарием — не изменено ничего
    just = core_presets.tray_get_scenario("just")
    result2 = core_presets.tray_apply_scenario({}, "just", dict(just["values"]))
    assert result2["changed"] == []


def test_tray_scenario_zapret_warning() -> None:
    # zapret_dir пуст/отсутствует → предупреждение «сначала установите zapret»
    assert (core_presets.TRAY_ZAPRET_MISSING_WARNING
            in core_presets.tray_apply_scenario({}, "just", {})["warnings"])
    assert (core_presets.TRAY_ZAPRET_MISSING_WARNING
            in core_presets.tray_apply_scenario({"zapret_dir": "   "},
                                                "just", {})["warnings"])
    # zapret_dir задан → предупреждения нет
    assert (core_presets.TRAY_ZAPRET_MISSING_WARNING
            not in core_presets.tray_apply_scenario(
                {"zapret_dir": "C:\\zapret"}, "just", {})["warnings"])


def test_tray_scenario_unknown_returns_same_cfg() -> None:
    cfg = {"routing_mode": "blocked"}
    result = core_presets.tray_apply_scenario(cfg, "нет-такого", {})
    assert result["cfg"] is cfg  # тот же объект — «не применено»
    assert result["warnings"] == ["неизвестный сценарий: нет-такого"]
    assert result["restart"] == ()
    assert result["changed"] == []


def test_tray_scenario_state_manual() -> None:
    cfg = {"scenario_id": "just",
           "scenario_snapshot": {"routing_mode": "blocked",
                                 "youtube_via_vpn": False},
           "routing_mode": "all"}
    defaults = {"routing_mode": "blocked", "youtube_via_vpn": False}
    state = core_presets.tray_scenario_state(cfg, defaults)
    assert state["id"] == "just"
    assert state["manual"] == ["routing_mode"]  # поменяли руками


def test_tray_scenario_game_filter_normalisation() -> None:
    # «1024 - 65535» (с пробелами) нормализуется в «1024-65535» — совпадает
    # со сценарием games, значит ключ не «изменён» (нормализатор в сравнении)
    result = core_presets.tray_apply_scenario(
        {"game_filter_tcp": "1024 - 65535", "game_filter_udp": "1024 - 65535"},
        "games", {})
    assert "game_filter_tcp" not in result["changed"]
    assert "game_filter_udp" not in result["changed"]


def test_tray_scenario_restart_max_tun() -> None:
    # сценарий max просит TUN: restart содержит "tun" и "zapret"
    result = core_presets.tray_apply_scenario({}, "max", {})
    assert list(result["restart"]) == ["tun", "zapret"]
    assert result["cfg"]["tun_enabled"] is True
