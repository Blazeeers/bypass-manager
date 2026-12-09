"""Чистое ядро guard/эскалации и panic-владения прокси (4D, D-033).

Три слоя сверки (паттерн 3C/4B/4C):
1. замороженные goldens (``tests/goldens/guard_corpus.json`` — захват
   ``tools/capture_goldens_guard.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренным ``bypass_tray.guard``/``panic``;
3. юниты: политика эскалации, шов Clock, правило владения прокси,
   расхождение сторон (D-033).

Механизмы I/O (heal-перезапуски, restore_system_proxy/реестр/netsh,
disable_all/systemctl, глобалы эскалации, оркестрация panic с дедлайном) —
фаза 5; здесь — чистая политика без I/O.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path
from unittest import mock

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import guard_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import guard as core_guard  # noqa: E402
from bypass_manager.core.domain import panic as core_panic  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "guard_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import guard, panic  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray guard/panic не импортируется: {exc}")
    return guard, panic


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["vpn_backoff"],
                         ids=[str(item["attempts"]) for item
                              in GOLDEN["vpn_backoff"]])
def test_golden_vpn_backoff(case) -> None:
    assert core_guard.vpn_backoff(case["attempts"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["overdue"],
                         ids=[str(item["input"]) for item in GOLDEN["overdue"]])
def test_golden_overdue(case) -> None:
    last_ts, minutes, now = case["input"]
    assert core_guard.overdue(last_ts, minutes, now) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["server_ids"],
                         ids=[str(item["input"]) for item in GOLDEN["server_ids"]])
def test_golden_server_ids(case) -> None:
    assert sorted(core_guard.server_ids(case["input"])) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["broken_services"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["broken_services"]])
def test_golden_broken_services(case) -> None:
    assert core_guard.broken_services(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["escalation_snapshot"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["escalation_snapshot"]])
def test_golden_escalation_snapshot(case) -> None:
    attempts, failed, network, overridden, switch_at = case["input"]
    assert core_guard.escalation_snapshot(attempts, failed, network,
                                          set(overridden), switch_at) == \
        case["output"]


@pytest.mark.parametrize("case", GOLDEN["has_port"],
                         ids=[str(item["input"]) for item in GOLDEN["has_port"]])
def test_golden_has_port(case) -> None:
    text, port = case["input"]
    assert core_panic.has_port(text, port) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["split_proxy_endpoint"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["split_proxy_endpoint"]])
def test_golden_split_proxy_endpoint(case) -> None:
    assert list(core_panic.split_proxy_endpoint(case["input"])) == \
        case["output"]


@pytest.mark.parametrize("case", GOLDEN["proxy_server_is_ours"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["proxy_server_is_ours"]])
def test_golden_proxy_server_is_ours(case) -> None:
    server, port = case["input"]
    assert core_panic.proxy_server_is_ours(server, port) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["proxy_pac_is_ours"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["proxy_pac_is_ours"]])
def test_golden_proxy_pac_is_ours(case) -> None:
    url, port = case["input"]
    assert core_panic.proxy_pac_is_ours(url, port) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_tray_guard_match_core() -> None:
    guard, _panic = _load_tray()
    saved = guard._VPN_ATTEMPTS
    try:
        for attempts in corpus.VPN_BACKOFF_CASES:
            guard._VPN_ATTEMPTS = attempts
            assert guard._vpn_backoff() == core_guard.vpn_backoff(attempts)
    finally:
        guard._VPN_ATTEMPTS = saved
    for index, (last_ts, minutes, now) in enumerate(corpus.OVERDUE_CASES):
        with mock.patch.object(guard.time, "time", return_value=now):
            assert guard.overdue(last_ts, minutes) == \
                core_guard.overdue(last_ts, minutes, now), index
    for index, row in enumerate(corpus.SERVER_IDS_CASES):
        assert guard._server_ids(row) == core_guard.server_ids(row), index
    for index, health in enumerate(corpus.BROKEN_SERVICES_CASES):
        assert guard._broken_services(health) == \
            core_guard.broken_services(health), index
    saved_state = (guard._VPN_ATTEMPTS, guard._VPN_FAILED, guard._VPN_NETWORK,
                   guard._VPN_OVERRIDE, guard._VPN_SWITCH_AT)
    try:
        for index, (attempts, failed, network, overridden,
                    switch_at) in enumerate(corpus.ESCALATION_CASES):
            guard._VPN_ATTEMPTS = attempts
            guard._VPN_FAILED = list(failed)
            guard._VPN_NETWORK = network
            guard._VPN_OVERRIDE = set(overridden)
            guard._VPN_SWITCH_AT = switch_at
            assert guard.escalation_state() == \
                core_guard.escalation_snapshot(attempts, list(failed),
                                               network, set(overridden),
                                               switch_at), index
    finally:
        (guard._VPN_ATTEMPTS, guard._VPN_FAILED, guard._VPN_NETWORK,
         guard._VPN_OVERRIDE, guard._VPN_SWITCH_AT) = saved_state


def test_live_tray_panic_match_core() -> None:
    _guard, panic = _load_tray()
    for index, (text, port) in enumerate(corpus.HAS_PORT_CASES):
        assert panic._has_port(text, port) == core_panic.has_port(text, port), \
            index
    for index, entry in enumerate(corpus.SPLIT_ENDPOINT_CASES):
        assert panic._split_proxy_endpoint(entry) == \
            core_panic.split_proxy_endpoint(entry), index
    for index, (server, port) in enumerate(corpus.PROXY_SERVER_OURS_CASES):
        assert panic.proxy_server_is_ours(server, port) == \
            core_panic.proxy_server_is_ours(server, port), index
    for index, (url, port) in enumerate(corpus.PROXY_PAC_OURS_CASES):
        assert panic.proxy_pac_is_ours(url, port) == \
            core_panic.proxy_pac_is_ours(url, port), index


# ------------------------------------------------------- юниты (D-033)

def test_escalation_policy_constants() -> None:
    # PLAN: «15/30/60, до 5 серверов»
    assert core_guard.VPN_BACKOFFS == (15 * 60, 30 * 60, 60 * 60)
    assert core_guard.VPN_MAX_SERVERS == 5


def test_vpn_backoff_caps_at_last() -> None:
    # после последнего бэкоффа — он же (верхний индекс)
    assert core_guard.vpn_backoff(100) == core_guard.VPN_BACKOFFS[-1]
    assert core_guard.vpn_backoff(0) == core_guard.VPN_BACKOFFS[0]
    assert core_guard.vpn_backoff(-1) == core_guard.VPN_BACKOFFS[0]


def test_overdue_clock_seam() -> None:
    # шов Clock: now параметр, а не time.time() внутри
    assert core_guard.overdue(100.0, 15, 1000.0) is True   # 900с >= 15мин
    assert core_guard.overdue(900.0, 15, 1000.0) is False  # 100с < 15мин
    assert core_guard.overdue(None, 15, 1000.0) is True    # нет метки


def test_escalation_snapshot_is_pure() -> None:
    # срез от состояния-параметров, без глобалов
    snap = core_guard.escalation_snapshot(2, ["DE"], "net", {"youtube"}, 50.0)
    assert snap["attempts"] == 2
    assert snap["max"] == 5
    assert snap["backoff"] == int(core_guard.vpn_backoff(2))
    assert snap["next_at"] == 50.0 + core_guard.vpn_backoff(2)
    assert snap["overridden"] == ["youtube"]


def test_proxy_ownership_rejects_substring_hosts() -> None:
    # «127.0.0.1.evil» и «corp.local/127.0.0.1» — чужие (хост целиком)
    assert core_panic.proxy_server_is_ours("http=127.0.0.1.evil:10818",
                                           10818) is False
    assert core_panic.proxy_server_is_ours("corp.local/127.0.0.1:10818",
                                           10818) is False
    assert core_panic.proxy_server_is_ours("http=127.0.0.1:10818", 10818) is True


def test_proxy_pac_requires_local_host() -> None:
    # корпоративный PAC с портом — чужой (нужен локальный хост)
    assert core_panic.proxy_pac_is_ours("http://pac.local/10818.pac",
                                        10818) is False
    assert core_panic.proxy_pac_is_ours("http://127.0.0.1:10818/x.pac",
                                        10818) is True


def test_sides_are_different_mechanisms() -> None:
    # D-033: tray panic — возврат прокси/остановка VPN (реестр/netsh);
    # omarchy panic — disable_all (systemctl). Ядро — чистое правило
    # владения прокси; механизмы — адаптеры фазы 5.
    assert core_panic.PROXY_MARKER == "bypass-tray"
    assert core_panic.PROXY_LOCAL_HOSTS == ("127.0.0.1", "localhost", "[::1]")
    assert core_panic.LOCAL_HOSTS_BARE == frozenset(
        {"127.0.0.1", "localhost", "::1"})
