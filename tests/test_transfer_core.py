"""Чистое ядро transfer (фаза 4, подшаг 4F, D-035).

Три слоя сверки (паттерн 3C/4B/4C/4D/4E):
1. замороженные goldens (``tests/goldens/transfer_corpus.json`` — захват
   ``tools/capture_goldens_transfer.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными ``bypass_tray.transfer`` и
   ``omavpn_core.transfer``;
3. юниты: шов ``known_keys``, bytes/huge payload и ``object()``-дефолт
   (вне golden — не JSON), расхождения сторон (tray-списки строк vs
   omarchy-списки словарей).

Оркестрация export/import (файлы, бэкап, применение), состояние подписки,
сети, ``coerce_subscription``/``canonical_subscription``/``coerce_profiles``
(зависимости ``vpn``/``profiles``) — фаза 5.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import transfer_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import transfer as core_transfer  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "transfer_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import config, transfer  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray transfer не импортируется: {exc}")
    return config, transfer


def _load_omarchy():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-omarchy" / "lib"))
    try:
        from omavpn_core import transfer  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"omavpn_core.transfer не импортируется: {exc}")
    return transfer


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["tray"]["settings_from"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["settings_from"]])
def test_golden_settings_from(case) -> None:
    cfg, include_secrets = case["input"]
    assert core_transfer.settings_from(cfg, include_secrets,
                                       case["known_keys"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["routes"],
                         ids=[item["name"] for item in GOLDEN["tray"]["routes"]])
def test_golden_routes(case) -> None:
    cfg = case["input"]
    assert core_transfer.routes_payload(cfg) == case["payload"]
    assert core_transfer.routes_for_export(cfg, False) == case["safe"]
    assert core_transfer.routes_for_export(cfg, True) == case["full"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["coerce_setting"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["coerce_setting"]])
def test_golden_coerce_setting(case) -> None:
    assert list(core_transfer.coerce_setting(*case["input"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["mode_setting"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["mode_setting"]])
def test_golden_mode_setting(case) -> None:
    assert core_transfer.mode_setting(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["decode"],
                         ids=[item["name"] for item in GOLDEN["omarchy"]["decode"]])
def test_golden_decode(case) -> None:
    result = core_transfer.decode(case["input"])
    assert [result[0], result[1], result[2]] == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["count_links"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["count_links"]])
def test_golden_count_links(case) -> None:
    assert core_transfer.count_links(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["coerce"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["coerce"]])
def test_golden_coerce(case) -> None:
    assert list(core_transfer.coerce(*case["input"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["profile_map"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["profile_map"]])
def test_golden_profile_map(case) -> None:
    assert core_transfer.profile_map(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["routing_signature"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["routing_signature"]])
def test_golden_routing_signature(case) -> None:
    result = core_transfer.routing_signature(case["input"])
    assert [list(result[0]), result[1]] == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["enabled_routing_conflicts"],
                         ids=[item["name"] for item
                              in GOLDEN["omarchy"]["enabled_routing_conflicts"]])
def test_golden_enabled_routing_conflicts(case) -> None:
    assert core_transfer.enabled_routing_conflicts(case["old"],
                                                   case["new"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["fail"],
                         ids=[item["input"][0] for item in GOLDEN["omarchy"]["fail"]])
def test_golden_fail(case) -> None:
    error, extra = case["input"]
    assert core_transfer.fail(error, **extra) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_tray_transfer_match_core() -> None:
    config, transfer = _load_tray()
    known_keys = list(config.DEFAULTS.keys())
    for index, (cfg, include_secrets) in enumerate(corpus.SETTINGS_FROM_CASES):
        assert transfer._settings_from(cfg, include_secrets) == \
            core_transfer.settings_from(cfg, include_secrets, known_keys), index
    for name, cfg in corpus.ROUTES_CASES:
        assert transfer._routes_payload(cfg) == \
            core_transfer.routes_payload(cfg), name
        assert transfer._routes_for_export(cfg, False) == \
            core_transfer.routes_for_export(cfg, False), name
        assert transfer._routes_for_export(cfg, True) == \
            core_transfer.routes_for_export(cfg, True), name
    for index, case in enumerate(corpus.COERCE_SETTING_CASES):
        assert transfer._coerce_setting(*case) == \
            core_transfer.coerce_setting(*case), index
    for index, value in enumerate(corpus.MODE_SETTING_CASES):
        assert transfer._mode_setting(value) == \
            core_transfer.mode_setting(value), index


def test_live_omarchy_transfer_match_core() -> None:
    transfer = _load_omarchy()
    for name, payload in corpus.DECODE_CASES:
        assert transfer._decode(payload) == core_transfer.decode(payload), name
    for index, case in enumerate(corpus.COUNT_LINKS_CASES):
        assert transfer._count_links(case[0]) == \
            core_transfer.count_links(case[0]), index
    for index, case in enumerate(corpus.COERCE_CASES):
        assert transfer._coerce(*case) == core_transfer.coerce(*case), index
    for index, case in enumerate(corpus.PROFILE_MAP_CASES):
        assert transfer._profile_map(case[0]) == \
            core_transfer.profile_map(case[0]), index
    for index, case in enumerate(corpus.ROUTING_SIGNATURE_CASES):
        assert transfer._routing_signature(case[0]) == \
            core_transfer.routing_signature(case[0]), index
    for name, old, new in corpus.CONFLICTS_CASES:
        assert transfer._enabled_routing_conflicts(old, new) == \
            core_transfer.enabled_routing_conflicts(old, new), name
    for error, extra in corpus.FAIL_CASES:
        assert transfer._fail(error, **extra) == core_transfer.fail(error, **extra)


# ------------------------------------------------------- юниты (D-035)

def test_decode_bytes_payload() -> None:
    # bytes-payload (вне golden — не JSON): валидный и не-UTF-8
    data, size, error = core_transfer.decode(b'{"a": 1}')
    assert data == {"a": 1} and error == "" and size == len(b'{"a": 1}')
    data, _size, error = core_transfer.decode(b"\xff\xfe")
    assert data is None and error == "invalid_json"


def test_decode_too_large() -> None:
    # >MAX_BYTES — отказ по размеру (вне golden — 512 КБ неоправданно)
    data, size, error = core_transfer.decode("x" * (core_transfer.MAX_BYTES + 10))
    assert data is None and error == "payload_too_large"
    assert size == core_transfer.MAX_BYTES + 10


def test_coerce_unknown_default_type() -> None:
    # object()-дефолт — «неизвестный тип» (вне golden — не JSON)
    assert core_transfer.coerce_setting("x", "y", object()) == \
        (False, None, "неизвестный тип значения", 0)
    assert core_transfer.coerce("x", "y", object()) == \
        (False, None, "неизвестный тип значения", 0)


def test_list_semantics_differ_between_sides() -> None:
    # расхождение сторон (D-035): tray-списки — СТРОКИ, omarchy — СЛОВАРИ
    tray_out = core_transfer.coerce_setting("list", ["a", 1, {"k": 1}], [])
    omarchy_out = core_transfer.coerce("list", ["a", 1, {"k": 1}], [])
    assert tray_out == (True, ["a"], "", 2)        # tray держит строки
    assert omarchy_out == (True, [{"k": 1}], "", 2)  # omarchy держит словари


def test_known_keys_seam() -> None:
    # шов known_keys: ядро не знает схему настроек приложения
    cfg = {"known": 1, "xray_links": "vless://u@h:443", "xray_routes": {},
           "unknown": 2}
    out = core_transfer.settings_from(
        cfg, False,
        known_keys=["known", "xray_links", "xray_routes", "unknown"])
    # xray_links (SECRET_KEY) — отброшен в safe-режиме;
    # xray_routes (ROUTES_KEY) — отдельной секцией; unknown — неизвестный
    assert out == {"known": 1, "unknown": 2}
    # с секретами — xray_links переносится
    out_full = core_transfer.settings_from(
        cfg, True,
        known_keys=["known", "xray_links", "xray_routes", "unknown"])
    assert out_full["xray_links"] == "vless://u@h:443"


def test_routing_signature_normalizes() -> None:
    # регистр и порядок доменов не важны; путь — lower/strip
    assert core_transfer.routing_signature(
        {"domains": ["B.com", "a.com"], "path": " DIRECT "}) == \
        (("a.com", "b.com"), "direct")
    assert core_transfer.routing_signature("не профиль") == ((), "")
