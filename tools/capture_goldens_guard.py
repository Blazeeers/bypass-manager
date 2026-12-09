#!/usr/bin/env python3
"""Захват golden-конфигов guard/panic (фаза 4, подшаг 4D).

Паттерн 3C/4B/4C (``capture_goldens_health.py``): входы — единый источник
``tests/guard_corpus.py``; захват — из вендоренного ``bypass_tray.guard``
и ``bypass_tray.panic``; САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до
записи — расхождение прерывает захват.

Глобалы эскалации tray (``_VPN_ATTEMPTS``/``_VPN_FAILED``/``_VPN_NETWORK``/
``_VPN_OVERRIDE``/``_VPN_SWITCH_AT``) устанавливаются на время захвата и
восстанавливаются; ``overdue`` сравнивается с замоканным ``time.time``
(шов Clock ядра — параметр ``now``).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import guard_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import guard as core_guard  # noqa: E402
from bypass_manager.core.domain import panic as core_panic  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "guard_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import guard, panic  # noqa: PLC0415
    return guard, panic


def capture(guard, panic) -> dict:
    out: dict = {}

    out["vpn_backoff"] = []
    saved_attempts = guard._VPN_ATTEMPTS
    try:
        for attempts in corpus.VPN_BACKOFF_CASES:
            guard._VPN_ATTEMPTS = attempts
            vendored = guard._vpn_backoff()
            out["vpn_backoff"].append({"attempts": attempts,
                                       "output": vendored})
            compare("guard", "vpn_backoff", str(attempts), vendored,
                    core_guard.vpn_backoff(attempts))
    finally:
        guard._VPN_ATTEMPTS = saved_attempts

    out["overdue"] = []
    for index, (last_ts, minutes, now) in enumerate(corpus.OVERDUE_CASES):
        with mock.patch.object(guard.time, "time", return_value=now):
            vendored = guard.overdue(last_ts, minutes)
        out["overdue"].append({"input": [last_ts, minutes, now],
                               "output": vendored})
        compare("guard", "overdue", str(index), vendored,
                core_guard.overdue(last_ts, minutes, now))

    out["server_ids"] = []
    for index, row in enumerate(corpus.SERVER_IDS_CASES):
        vendored = guard._server_ids(row)
        out["server_ids"].append({"input": row, "output": sorted(vendored)})
        compare("guard", "server_ids", str(index), sorted(vendored),
                sorted(core_guard.server_ids(row)))

    out["broken_services"] = []
    for index, health in enumerate(corpus.BROKEN_SERVICES_CASES):
        vendored = guard._broken_services(health)
        out["broken_services"].append({"input": health, "output": vendored})
        compare("guard", "broken_services", str(index), vendored,
                core_guard.broken_services(health))

    saved = (guard._VPN_ATTEMPTS, guard._VPN_FAILED, guard._VPN_NETWORK,
             guard._VPN_OVERRIDE, guard._VPN_SWITCH_AT)
    out["escalation_snapshot"] = []
    try:
        for index, (attempts, failed, network, overridden,
                    switch_at) in enumerate(corpus.ESCALATION_CASES):
            guard._VPN_ATTEMPTS = attempts
            guard._VPN_FAILED = list(failed)
            guard._VPN_NETWORK = network
            guard._VPN_OVERRIDE = set(overridden)
            guard._VPN_SWITCH_AT = switch_at
            vendored = guard.escalation_state()
            out["escalation_snapshot"].append(
                {"input": [attempts, failed, network, sorted(overridden),
                           switch_at], "output": vendored})
            compare("guard", "escalation_snapshot", str(index), vendored,
                    core_guard.escalation_snapshot(attempts, list(failed),
                                                   network, set(overridden),
                                                   switch_at))
    finally:
        (guard._VPN_ATTEMPTS, guard._VPN_FAILED, guard._VPN_NETWORK,
         guard._VPN_OVERRIDE, guard._VPN_SWITCH_AT) = saved

    out["has_port"] = []
    for index, (text, port) in enumerate(corpus.HAS_PORT_CASES):
        vendored = panic._has_port(text, port)
        out["has_port"].append({"input": [text, port], "output": vendored})
        compare("panic", "has_port", str(index), vendored,
                core_panic.has_port(text, port))

    out["split_proxy_endpoint"] = []
    for index, entry in enumerate(corpus.SPLIT_ENDPOINT_CASES):
        vendored = panic._split_proxy_endpoint(entry)
        out["split_proxy_endpoint"].append({"input": entry,
                                            "output": list(vendored)})
        compare("panic", "split_proxy_endpoint", str(index),
                list(vendored), list(core_panic.split_proxy_endpoint(entry)))

    out["proxy_server_is_ours"] = []
    for index, (server, port) in enumerate(corpus.PROXY_SERVER_OURS_CASES):
        vendored = panic.proxy_server_is_ours(server, port)
        out["proxy_server_is_ours"].append({"input": [server, port],
                                            "output": vendored})
        compare("panic", "proxy_server_is_ours", str(index), vendored,
                core_panic.proxy_server_is_ours(server, port))

    out["proxy_pac_is_ours"] = []
    for index, (url, port) in enumerate(corpus.PROXY_PAC_OURS_CASES):
        vendored = panic.proxy_pac_is_ours(url, port)
        out["proxy_pac_is_ours"].append({"input": [url, port],
                                         "output": vendored})
        compare("panic", "proxy_pac_is_ours", str(index), vendored,
                core_panic.proxy_pac_is_ours(url, port))

    return out


def main() -> int:
    try:
        guard, panic = load_tray()
    except ImportError as exc:
        print(f"вендоренный tray guard/panic не импортируется: {exc}")
        return 1
    golden = capture(guard, panic)

    if _failures:
        print("САМОВЕРИФИКАЦИЯ ПРОВАЛИВА — golden НЕ записан:")
        for item in _failures:
            print("  ", item)
        return 1

    GOLDEN.parent.mkdir(parents=True, exist_ok=True)
    GOLDEN.write_text(json.dumps(golden, ensure_ascii=False, indent=1,
                                 sort_keys=True) + "\n", encoding="utf-8")
    total = sum(len(v) for v in golden.values())
    print(f"записано кейсов: {total} → {GOLDEN.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
