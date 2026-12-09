"""Чистое ядро health (фаза 4, подшаг 4C, D-032).

Три слоя сверки (паттерн 3C/4B):
1. замороженные goldens (``tests/goldens/health_corpus.json`` — захват
   ``tools/capture_goldens_health.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными источниками (tray health/config —
   импортом; omavpn_core.liveness — импортом пакета);
3. юниты: правила вердикта, регистр, расхождения сторон (D-032).

Per-service вердикт-машины и пробы (HTTP/TCP/YouTube/TLS/tun.status) —
фаза 5 (пробы через порты Net/Http/Process + внедрение); здесь — чистое
ядро без I/O.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import health_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import health as core_health  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "health_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import config, health  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray health/config не импортируется: {exc}")
    return health, config


def _load_omarchy():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-omarchy" / "lib"))
    try:
        from omavpn_core import liveness  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"omavpn_core.liveness не импортируется: {exc}")
    return liveness


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["tray"]["verdict"],
                         ids=[item["name"] for item in GOLDEN["tray"]["verdict"]])
def test_golden_verdict(case) -> None:
    assert core_health.verdict(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["why"],
                         ids=[str(item["input"]) for item in GOLDEN["tray"]["why"]])
def test_golden_why(case) -> None:
    assert core_health.why(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["custom_item_state"],
                         ids=[str(item["record"]) + str(item["ok"]) for item
                              in GOLDEN["tray"]["custom_item_state"]])
def test_golden_custom_item_state(case) -> None:
    assert core_health.custom_item_state(case["record"],
                                         case["ok"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["proxied_groups"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["proxied_groups"]])
def test_golden_proxied_groups(case) -> None:
    assert list(core_health.proxied_groups(case["cfg"],
                                           case["proxy"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["normalise_health_items"],
                         ids=[item["name"] for item
                              in GOLDEN["tray"]["normalise_health_items"]])
def test_golden_normalise_health_items(case) -> None:
    items, problems = core_health.normalise_health_items(case["input"])
    assert items == case["items"]
    assert problems == case["problems"]


def test_golden_default_health_items() -> None:
    assert core_health.default_health_items() == \
        GOLDEN["tray"]["default_health_items"]
    # новые словари на каждый вызов (DEFAULTS не делится)
    first = core_health.default_health_items()
    first[0]["title"] = "изменено"
    assert core_health.default_health_items()[0]["title"] != "изменено"


@pytest.mark.parametrize("case", GOLDEN["tray"]["normalise_expect"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["normalise_expect"]])
def test_golden_normalise_expect(case) -> None:
    assert core_health.normalise_expect(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["health_text"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["health_text"]])
def test_golden_health_text(case) -> None:
    value, limit = case["input"]
    assert core_health.health_text(value, limit) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["health_bool"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["health_bool"]])
def test_golden_health_bool(case) -> None:
    value, default = case["input"]
    assert core_health.health_bool(value, default) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["health_timeout"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["health_timeout"]])
def test_golden_health_timeout(case) -> None:
    assert core_health.health_timeout(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["health_via"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["health_via"]])
def test_golden_health_via(case) -> None:
    assert core_health.health_via(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["health_level"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["health_level"]])
def test_golden_health_level(case) -> None:
    item_id, value, kind = case["input"]
    assert core_health.health_level(item_id, value, kind) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["valid_https_target"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["valid_https_target"]])
def test_golden_valid_https_target(case) -> None:
    assert core_health.valid_https_target(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["valid_tcp_target"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["valid_tcp_target"]])
def test_golden_valid_tcp_target(case) -> None:
    assert core_health.valid_tcp_target(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["liveness_changed"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["liveness_changed"]])
def test_golden_liveness_changed(case) -> None:
    assert core_health.liveness_changed(case["previous"],
                                        case["current"]) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_tray_health_match_core() -> None:
    health, config = _load_tray()
    for name, items in corpus.VERDICT_CASES:
        assert health.verdict(items) == core_health.verdict(items), name
    for index, probe in enumerate(corpus.WHY_CASES):
        assert health._why(probe) == core_health.why(probe), index
    for index, (record, ok) in enumerate(corpus.CUSTOM_STATE_CASES):
        assert health._custom_state(record, ok) == \
            core_health.custom_item_state(record, ok), index
    for name, cfg, proxy in corpus.PROXIED_GROUPS_CASES:
        assert health._proxied_groups(cfg, proxy) == \
            core_health.proxied_groups(cfg, proxy), name
    for name, value in corpus.HEALTH_ITEMS_CASES:
        assert config.normalise_health_items(value) == \
            core_health.normalise_health_items(value), name
    assert config._default_health_items() == core_health.default_health_items()
    for index, value in enumerate(corpus.EXPECT_CASES):
        assert config._normalise_expect(value) == \
            core_health.normalise_expect(value), index
    for index, (value, limit) in enumerate(corpus.TEXT_CASES):
        assert config._health_text(value, limit) == \
            core_health.health_text(value, limit), index
    for index, (value, default) in enumerate(corpus.BOOL_CASES):
        assert config._health_bool(value, default) == \
            core_health.health_bool(value, default), index
    for index, value in enumerate(corpus.TIMEOUT_CASES):
        assert config._health_timeout(value) == \
            core_health.health_timeout(value), index
    for index, value in enumerate(corpus.VIA_CASES):
        assert config._health_via(value) == core_health.health_via(value), index
    for index, (item_id, value, kind) in enumerate(corpus.LEVEL_CASES):
        assert config._health_level(item_id, value, kind) == \
            core_health.health_level(item_id, value, kind), index
    for index, target in enumerate(corpus.HTTPS_TARGET_CASES):
        assert config._valid_https_target(target) == \
            core_health.valid_https_target(target), index
    for index, target in enumerate(corpus.TCP_TARGET_CASES):
        assert config._valid_tcp_target(target) == \
            core_health.valid_tcp_target(target), index


def test_live_omarchy_liveness_match_core() -> None:
    liveness = _load_omarchy()
    for name, previous, current in corpus.LIVENESS_CHANGED_CASES:
        assert liveness.changed(previous, current) == \
            core_health.liveness_changed(previous, current), name


# ------------------------------------------------------- юниты (D-032)

def test_verdict_empty_is_warn_not_ok() -> None:
    # «проверок не было» ничем не лучше проблемы; ok на пустых — ложь
    assert core_health.verdict([]) == "warn"
    assert core_health.verdict(None) == "warn"
    assert core_health.verdict([{"state": "ok"}]) == "ok"


def test_verdict_bad_beats_warn() -> None:
    assert core_health.verdict([{"state": "warn"}, {"state": "bad"}]) == "fail"


def test_custom_state_case_sensitive() -> None:
    # точное сравнение с "critical": регистр значим
    assert core_health.custom_item_state({"level": "CRITICAL"}, False) == "warn"
    assert core_health.custom_item_state({"level": "critical"}, False) == "bad"


def test_proxied_groups_all_mode() -> None:
    # режим "all" — обе группы через VPN (нормализация из core/domain/config)
    assert core_health.proxied_groups({"routing_mode": "all"}, {}) == (True, True)
    assert core_health.proxied_groups({}, {"routing_mode": "ALL"}) == (True, True)


def test_health_items_garbage_falls_back_to_defaults() -> None:
    items, problems = core_health.normalise_health_items(None)
    assert items == core_health.default_health_items()
    assert problems == []
    items, problems = core_health.normalise_health_items([])
    assert items == core_health.default_health_items()
    assert any("ни одной годной" in problem for problem in problems)


def test_sides_are_different_concepts() -> None:
    # D-032: tray health — дашборд сервисов; omarchy liveness — состояние
    # VPN/zapret. Ядро несёт чистое ядро каждого; слияние — фаза 5.
    assert hasattr(core_health, "verdict")
    assert hasattr(core_health, "liveness_changed")
    assert core_health.LIVENESS_CHANGED_KEYS == (
        "vpn", "vpn_reason", "vpn_confident", "vpn_mode", "vpn_tun",
        "zapret", "zapret_reason", "zapret_intent")
