#!/usr/bin/env python3
"""Захват golden-конфигов routes с обеих сторон (фаза 4, подшаг 4B).

Паттерн 3C (``capture_goldens_xraygeneration.py``): входы — единый
источник ``tests/routes_corpus.py``; захват — из вендоренных источников
(``apps/bypass-tray/src/bypass_tray/routes.py`` и ``bin/omavpn``);
САМОВЕРИФИКАЦИЯ: каждый кейс сверяется с ядром до записи — расхождение
прерывает захват (golden пишется только когда vendored == core).

Стороны (D-031): tray-база и атомы omarchy расходятся по построению —
захват раздельный, каждая сторона сверяется со своим эталоном. Заметки
``parse_route_overrides``: у omarchy текст ``warn`` содержит префикс
имени файла — при сверке префикс отбрасывается (в ядре его нет: он
прикладной).

Запуск (Linux — omavpn не импортируется на Windows, fcntl):
    python3 tools/capture_goldens_routes.py
"""

from __future__ import annotations

import importlib.util
import json
import sys
import tempfile
from importlib.machinery import SourceFileLoader
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))
sys.path.insert(0, str(ROOT / "tests"))

import routes_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import config as core_config  # noqa: E402
from bypass_manager.core.domain import routes as core_routes  # noqa: E402

GOLDEN = ROOT / "tests" / "goldens" / "routes_corpus.json"
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
OMAVPN = ROOT / "apps" / "bypass-omarchy" / "bin" / "omavpn"

_failures: list[str] = []


def compare(side: str, name: str, case: str, vendored, core) -> None:
    if vendored != core:
        _failures.append(f"{side}/{name}/{case}: vendored={vendored!r} "
                         f"core={core!r}")


def load_tray_routes():
    sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import routes  # noqa: PLC0415
    return routes


def load_omavpn():
    loader = SourceFileLoader("omavpn_goldens_routes", str(OMAVPN))
    spec = importlib.util.spec_from_loader("omavpn_goldens_routes", loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def capture_tray(tray) -> dict:
    out: dict = {}

    out["clean_domain"] = [
        {"input": case, "output": tray.clean_domain(case)}
        for case in corpus.CLEAN_DOMAIN_CASES
    ]
    for index, case in enumerate(corpus.CLEAN_DOMAIN_CASES):
        compare("tray", "clean_domain", str(index),
                tray.clean_domain(case), core_routes.clean_domain(case))

    out["normalize_user_domain"] = [
        {"input": case, "output": tray.normalize_user_domain(case)}
        for case in corpus.NORMALIZE_USER_DOMAIN_CASES
    ]
    for index, case in enumerate(corpus.NORMALIZE_USER_DOMAIN_CASES):
        compare("tray", "normalize_user_domain", str(index),
                tray.normalize_user_domain(case),
                core_routes.normalize_user_domain(case))

    out["is_valid_domain"] = [
        {"input": case, "output": list(tray.is_valid_domain(case))}
        for case in corpus.IS_VALID_DOMAIN_CASES
    ]
    for index, case in enumerate(corpus.IS_VALID_DOMAIN_CASES):
        compare("tray", "is_valid_domain", str(index),
                list(tray.is_valid_domain(case)),
                list(core_routes.is_valid_domain(case)))

    out["normalise_routes"] = []
    for name, source in corpus.NORMALISE_ROUTES_CASES:
        result = tray.normalise_routes(source)
        out["normalise_routes"].append(
            {"name": name, "source": source, "output": result})
        compare("tray", "normalise_routes", name, result,
                core_routes.normalise_routes(source))

    out["routes_payload"] = []
    for name, routes_map, servers in corpus.ROUTES_PAYLOAD_CASES:
        result = tray.routes_payload(routes_map, servers)
        out["routes_payload"].append(
            {"name": name, "routes_map": routes_map, "servers": servers,
             "output": result})
        compare("tray", "routes_payload", name, result,
                core_routes.routes_payload(routes_map, servers))

    out["user_routes"] = []
    for name, cfg in corpus.USER_ROUTES_CASES:
        result = tray.user_routes(cfg)
        out["user_routes"].append({"name": name, "cfg": cfg,
                                   "output": [list(result[0]), list(result[1])]})
        compare("tray", "user_routes", name, [list(result[0]), list(result[1])],
                [list(core_routes.user_routes(cfg)[0]),
                 list(core_routes.user_routes(cfg)[1])])

    out["decide"] = []
    for direct_ok, proxy_ok in corpus.DECIDE_CASES:
        result = tray.decide(direct_ok, proxy_ok)
        out["decide"].append({"direct_ok": direct_ok, "proxy_ok": proxy_ok,
                              "output": result})
        compare("tray", "decide", f"{direct_ok}/{proxy_ok}", result,
                core_routes.decide(direct_ok, proxy_ok))

    out["decide_route"] = []
    for direct_ok, checked, proxy_ok in corpus.DECIDE_ROUTE_CASES:
        result = tray.decide_route(direct_ok, checked, proxy_ok)
        out["decide_route"].append({"direct_ok": direct_ok,
                                    "proxy_checked": checked,
                                    "proxy_ok": proxy_ok, "output": result})
        compare("tray", "decide_route", f"{direct_ok}/{checked}/{proxy_ok}",
                result, core_routes.decide_route(direct_ok, checked, proxy_ok))

    out["_is_stream_domain"] = []
    for name, blocked in corpus.STREAM_DOMAIN_CASES:
        result = tray._is_stream_domain(name, blocked)
        out["_is_stream_domain"].append(
            {"name": name, "blocked": sorted(blocked), "output": result})
        compare("tray", "_is_stream_domain", name, result,
                core_routes._is_stream_domain(name, blocked))
    return out


def capture_omarchy(cli) -> dict:
    out: dict = {}

    out["omarchy_norm_domain"] = [
        {"input": case, "output": cli.norm_domain(case)}
        for case in corpus.OMARCHY_NORM_DOMAIN_CASES
    ]
    for index, case in enumerate(corpus.OMARCHY_NORM_DOMAIN_CASES):
        compare("omarchy", "norm_domain", str(index), cli.norm_domain(case),
                core_routes.omarchy_norm_domain(case))

    out["omarchy_valid_domain"] = [
        {"input": case, "output": cli.valid_domain(case)}
        for case in corpus.OMARCHY_VALID_DOMAIN_CASES
    ]
    for index, case in enumerate(corpus.OMARCHY_VALID_DOMAIN_CASES):
        compare("omarchy", "valid_domain", str(index), cli.valid_domain(case),
                core_routes.omarchy_valid_domain(case))

    # parse_route_overrides: файл во временном каталоге, warn — в список;
    # префикс имени файла отбрасывается (в ядре его нет).
    out["parse_route_overrides"] = []
    with tempfile.TemporaryDirectory(prefix="routes-goldens-") as tmp:
        overrides_file = Path(tmp) / "route_overrides.json"
        original_file = cli.ROUTE_OVERRIDES_FILE
        try:
            for name, raw in corpus.PARSE_ROUTE_OVERRIDES_CASES:
                warnings: list[str] = []
                # привязка через аргумент по умолчанию — B023 (late binding)
                cli.warn = lambda text, _w=warnings: _w.append(str(text))
                cli.ROUTE_OVERRIDES_FILE = overrides_file
                overrides_file.write_text(
                    json.dumps(raw, ensure_ascii=False), encoding="utf-8")
                result = cli.route_overrides()
                prefix = f"{overrides_file}: "
                notes = [item[len(prefix):] if item.startswith(prefix)
                         else item for item in warnings]
                out["parse_route_overrides"].append(
                    {"name": name, "raw": raw, "result": result,
                     "notes": notes})
                core_notes: list[str] = []
                core_result = core_routes.parse_route_overrides(raw,
                                                                core_notes)
                compare("omarchy", "parse_route_overrides", name, result,
                        core_result)
                compare("omarchy", "parse_route_overrides-notes", name,
                        notes, core_notes)
        finally:
            cli.ROUTE_OVERRIDES_FILE = original_file

    out["omarchy_routing_mode"] = []
    for case in corpus.OMARCHY_ROUTING_MODE_CASES:
        original_settings = cli.settings
        try:
            cli.settings = lambda _c=case: {"routing_mode": _c}
            cli._ROUTING_MODE_WARNED = False  # «один раз на процесс» — сброс
            result = cli.routing_mode()
        finally:
            cli.settings = original_settings
        out["omarchy_routing_mode"].append({"input": case, "output": result})
        compare("omarchy", "routing_mode", repr(case), result,
                core_config.omarchy_routing_mode(case))

    out["omarchy_discord_via_is_vpn"] = []
    for case in corpus.OMARCHY_DISCORD_VIA_CASES:
        original_settings = cli.settings
        try:
            cli.settings = lambda _c=case: {"discord_via": _c}
            result = cli.discord_via_vpn()
        finally:
            cli.settings = original_settings
        out["omarchy_discord_via_is_vpn"].append({"input": case,
                                                  "output": result})
        compare("omarchy", "discord_via_is_vpn", repr(case), result,
                core_config.omarchy_discord_via_is_vpn(case))
    return out


def main() -> int:
    try:
        tray = load_tray_routes()
    except ImportError as exc:
        print(f"tray routes не импортируется: {exc}")
        return 1
    golden: dict = {"tray": capture_tray(tray)}
    print("OK tray-сторона захвачена")

    try:
        cli = load_omavpn()
    except ImportError as exc:
        print(f"omavpn не импортируется на этой платформе "
              f"(fcntl — правило CI windows): {exc}")
        print("golden пишется только на Linux — захват прерван")
        return 1
    golden["omarchy"] = capture_omarchy(cli)
    print("OK omarchy-сторона захвачена")

    if _failures:
        print("САМОВЕРИФИКАЦИЯ ПРОВАЛИВА — golden НЕ записан:")
        for item in _failures:
            print("  ", item)
        return 1

    GOLDEN.parent.mkdir(parents=True, exist_ok=True)
    GOLDEN.write_text(json.dumps(golden, ensure_ascii=False, indent=1,
                                 sort_keys=True) + "\n", encoding="utf-8")
    total = sum(len(items) for items in golden["tray"].values()) \
        + sum(len(items) for items in golden["omarchy"].values())
    print(f"записано кейсов: {total} → {GOLDEN.relative_to(ROOT)}")
    return 0


if __name__ == "__main__":
    sys.exit(main())
