#!/usr/bin/env python3
"""Захват golden-конфигов для ``core/domain/xrayconfig.py`` из монолита (3A).

Запуск:
    python3 tools/capture_goldens_xrayconfig.py

Пишет ``tests/goldens/xrayconfig_transform.json``. Монолит
``apps/bypass-omarchy/bin/omavpn`` грузится через ``SourceFileLoader`` со
стабами ``get_configs``/``nodes``/``warn``; HOME фиксируется ДО импорта —
``XRAY_LOG = STATE / "xray.log"`` вычисляется на уровне модуля и зависит
от HOME (иначе golden зависел бы от машины). Каждый кейс сразу сверяется
с ядром: расхождение — молчаливый захват недостоверен.
"""

from __future__ import annotations

import copy
import importlib.util
import json
import os
import sys
from importlib.machinery import SourceFileLoader
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

MONOLITH = ROOT / "apps" / "bypass-omarchy" / "bin" / "omavpn"
GOLDENS = ROOT / "tests" / "goldens" / "xrayconfig_transform.json"
GOLDEN_HOME = "/golden-home"  # фиксированный HOME — детерминированный XRAY_LOG


def _vless_outbound(tag: str, address: str) -> dict:
    # encryption="none" — требует живое xray -test (3D): у реальных
    # vless-ссылок поле всегда есть (parse_link его проставляет).
    return {"tag": tag, "protocol": "vless",
            "settings": {"vnext": [{"address": address, "port": 443,
                                    "users": [{"id": "u-" + tag,
                                               "encryption": "none"}]}]}}


def _base_cfg(*, telegram_conflict: bool = False, blackhole: bool = True,
              balancer: bool = True, selector: tuple[str, ...] = ("proxy",),
              fallback: str = "direct", balancer_rule: bool = True) -> dict:
    inbounds = [
        {"tag": "in-socks", "protocol": "socks", "port": 9901},
        {"tag": "in-http", "protocol": "http", "port": 9902},
    ]
    if telegram_conflict:
        # Подписка принесла свой вход с тем же тегом и занятым портом.
        inbounds.insert(0, {"tag": "telegram-api", "protocol": "http",
                            "port": 10811})
    outbounds = [
        _vless_outbound("proxy-de", "de.example.com"),
        _vless_outbound("proxy-nl", "nl.example.com"),
    ]
    if blackhole:
        outbounds.append({"tag": "block", "protocol": "blackhole"})
    rules = [
        {"inboundTag": ["in-socks"],
         "domain": ["geosite:category-ads-all"], "outboundTag": "block"},
    ]
    routing: dict = {"rules": rules}
    if balancer:
        # tag="auto" — на него ссылается правило balancerTag; живое
        # xray -test (3D) отвергает балансировщик без тега.
        routing["balancers"] = [
            {"tag": "auto", "selector": list(selector),
             "fallbackTag": fallback, "strategy": {"type": "leastPing"}}]
    if balancer_rule:
        rules.insert(0, {"inboundTag": ["in-socks"], "balancerTag": "auto"})
    cfg = {"inbounds": inbounds, "outbounds": outbounds, "routing": routing}
    if balancer:
        cfg["observatory"] = {"subjectSelector": list(selector),
                              "probeInterval": "30s"}
    return cfg


CASES = [
    # (имя, конфиг, теги нод, индекс ноды)
    ("explicit_node0_with_conflict",
     _base_cfg(telegram_conflict=True), ["proxy-de", "proxy-nl"], 0),
    ("auto_balancer_covers_fallback_fixed",
     _base_cfg(), ["proxy-de", "proxy-nl"], -1),
    ("auto_balancer_uncovered_falls_to_first",
     _base_cfg(selector=("nl-only",)), ["proxy-de", "proxy-nl"], -1),
    ("balancer_rule_without_balancers",
     _base_cfg(balancer=False), ["proxy-de", "proxy-nl"], -1),
    ("no_nodes_balancer_rule",
     _base_cfg(), [], 0),
    ("no_nodes_no_balancer_block_only",
     _base_cfg(balancer=False, balancer_rule=False, blackhole=False),
     [], -1),
]


def load_monolith():
    """Загрузить монолит со стабами; HOME зафиксирован до импорта."""
    os.environ["HOME"] = GOLDEN_HOME
    loader = SourceFileLoader("omavpn_golden", str(MONOLITH))
    spec = importlib.util.spec_from_loader("omavpn_golden", loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def main() -> int:
    from bypass_manager.core.domain import xrayconfig

    monolith = load_monolith()
    xray_log = str(monolith.XRAY_LOG)

    captured = []
    failures = 0
    for name, cfg, node_tags, node_index in CASES:
        collected: list[str] = []
        monolith.get_configs = lambda _c=cfg: [copy.deepcopy(_c)]
        monolith.nodes = lambda _p, _t=node_tags: [{"tag": tag} for tag in _t]
        monolith.warn = lambda text, _c=collected: _c.append(str(text))
        golden = monolith.build_xray(0, node_index)

        core_cfg, core_warnings = xrayconfig.transform_subscription_config(
            copy.deepcopy(cfg), list(node_tags),
            node_index=node_index, xray_log=xray_log)
        if core_cfg != golden or core_warnings != collected:
            failures += 1
            print(f"РАСХОЖДЕНИЕ {name}:")
            if core_cfg != golden:
                for key in sorted(set(golden) | set(core_cfg)):
                    if golden.get(key) != core_cfg.get(key):
                        print(f"  ключ {key}:")
                        print(f"    монолит: {golden.get(key)!r:.200}")
                        print(f"    ядро:    {core_cfg.get(key)!r:.200}")
            if core_warnings != collected:
                print(f"  warnings: монолит={collected!r} ядро={core_warnings!r}")
            continue
        captured.append({
            "name": name,
            "cfg": cfg,
            "node_tags": list(node_tags),
            "node_index": node_index,
            "xray_log": xray_log,
            "expected_cfg": golden,
            "expected_warnings": collected,
        })
        print(f"OK {name}: предупреждений {len(collected)}")

    if failures:
        print(f"захват прерван: {failures} расхождений — golden не записан")
        return 1
    GOLDENS.parent.mkdir(parents=True, exist_ok=True)
    GOLDENS.write_text(
        json.dumps(captured, ensure_ascii=False, indent=2, sort_keys=True)
        + "\n", encoding="utf-8")
    print(f"записано кейсов: {len(captured)} → {GOLDENS.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
