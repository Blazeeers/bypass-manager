"""xraygeneration: goldens генерации конфига (фаза 3, подшаги 3B/3C).

Два уровня сверки:
1. **Замороженные goldens** (``tests/goldens/xraygeneration_corpus.json``) —
   ядро против зафиксированного вывода tray; не требует вендоренного tray,
   захвачен ``tools/capture_goldens_xraygeneration.py`` с самосверкой.
2. **Живое сравнение** с вендоренным tray ``build_config`` — защита от
   дрейфа: tray изменился, goldens протухли — перезахват и разбор причин.

Шов 1 (D-026): ``servers`` передаётся ЯВНО — в ядре нет кэша приложения
``cached_servers()``, поэтому кейс ``servers=None`` несравним и не
покрывается; приложение передаёт свой кэш явно (фаза 3E).
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
TRAY_SRC = ROOT / "apps" / "bypass-tray" / "src"
GOLDEN = Path(__file__).resolve().parent / "goldens" / "xraygeneration_corpus.json"

from xraygen_corpus import CASES, case_inputs  # noqa: E402

from bypass_manager.core.domain import xraygeneration as core_gen  # noqa: E402


@pytest.fixture(scope="module")
def tray_xray():
    if not TRAY_SRC.is_dir():
        pytest.skip("нет вендоренного bypass-tray")
    if str(TRAY_SRC) not in sys.path:
        sys.path.insert(0, str(TRAY_SRC))
    from bypass_tray import xray
    return xray


def _run(tray_xray, name: str, overrides: dict) -> tuple[dict, list, dict, list]:
    server, kwargs = case_inputs(name, overrides)
    tray_out = tray_xray.build_config(server, **kwargs)
    core_out = core_gen.build_config(server, **kwargs)
    return (dict(tray_out), list(tray_out.warnings),
            dict(core_out), list(core_out.warnings))


def _golden_cases() -> list[dict]:
    return json.loads(GOLDEN.read_text(encoding="utf-8"))


@pytest.mark.parametrize("case", _golden_cases(),
                         ids=[case["name"] for case in _golden_cases()])
def test_frozen_golden(case: dict) -> None:
    """Замороженный golden: ядро против зафиксированного вывода tray."""
    out = core_gen.build_config(case["server"], **case["kwargs"])
    assert dict(out) == case["expected_cfg"], case["name"]
    assert list(out.warnings) == case["expected_warnings"], case["name"]


@pytest.mark.parametrize("name,overrides", CASES,
                         ids=[name for name, _ in CASES])
def test_build_config_matches_tray(tray_xray, name: str, overrides: dict) -> None:
    """Живое сравнение с tray — защита от дрейфа goldens."""
    tray_cfg, tray_warnings, core_cfg, core_warnings = _run(
        tray_xray, name, overrides)
    assert core_cfg == tray_cfg, name
    assert core_warnings == tray_warnings, name
    if name == "server_from_link":
        # отдельный outbound из разобранной ссылки действительно появился
        extra = [out for out in core_cfg["outbounds"]
                 if out.get("tag", "").startswith("proxy-nl2-")]
        assert len(extra) == 1, core_cfg["outbounds"]


def test_rules_order_telegram_above_ru(tray_xray) -> None:
    # geoip:telegram обязана стоять выше geoip:ru (часть подсетей Telegram
    # — российские) — проверяем прямо в выводе, а не только равенством.
    _, _, core_cfg, _ = _run(tray_xray, "blocked_default", {})
    rules = core_cfg["routing"]["rules"]
    telegram_idx = next(i for i, rule in enumerate(rules)
                        if rule.get("ip") == ["geoip:telegram"])
    ru_idx = next(i for i, rule in enumerate(rules)
                  if "geoip:ru" in (rule.get("ip") or []))
    assert telegram_idx < ru_idx


def test_servers_none_seam_graceful() -> None:
    # Шов 1 (D-026): в ядре нет кэша приложения — servers=None означает
    # пустой список; правило с именованным сервером честно откатывается
    # на текущий с предупреждением, конфиг собирается.
    server = {"name": "DE", "host": "de.example.com", "port": 443,
              "outbound": {"tag": "proxy", "protocol": "vless",
                           "settings": {}}}
    out = core_gen.build_config(
        server, port=10808,
        user_routes={"x.example.com": {"route": "proxy", "server": "NL"}})
    assert out["outbounds"][0]["tag"] == "direct"
    assert len(out.warnings) == 1
    assert "не найден" in out.warnings[0]


def test_first_outbound_is_default_route(tray_xray) -> None:
    # blocked: первым outbound идёт direct; all: proxy (catch-all правила нет).
    _, _, blocked_cfg, _ = _run(tray_xray, "blocked_default", {})
    assert blocked_cfg["outbounds"][0]["tag"] == "direct"
    _, _, all_cfg, _ = _run(tray_xray, "all_mode", {"routing_mode": "all"})
    assert all_cfg["outbounds"][0]["tag"] == "proxy"
