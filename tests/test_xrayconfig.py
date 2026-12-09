"""xrayconfig: golden из монолита + хелперы (фаза 3, подшаг 3A).

Golden — ``tests/goldens/xrayconfig_transform.json``: захвачен
``tools/capture_goldens_xrayconfig.py`` с самосверкой (выход монолитного
``build_xray`` == выход ядра на тех же входах, 6 сценариев). Живое
сравнение с вендоренным монолитом — защита от дрейфа: если он изменится,
golden нужно перезахватить и сверить причины.
"""

from __future__ import annotations

import copy
import importlib.util
import json
from importlib.machinery import SourceFileLoader
from pathlib import Path

import pytest

from bypass_manager.core.domain import xrayconfig

ROOT = Path(__file__).resolve().parents[1]
GOLDEN = Path(__file__).resolve().parent / "goldens" / "xrayconfig_transform.json"
MONOLITH = ROOT / "apps" / "bypass-omarchy" / "bin" / "omavpn"


def _cases() -> list[dict]:
    return json.loads(GOLDEN.read_text(encoding="utf-8"))


@pytest.mark.parametrize("case", _cases(), ids=lambda case: case["name"])
def test_golden_transform(case: dict) -> None:
    cfg, warnings = xrayconfig.transform_subscription_config(
        copy.deepcopy(case["cfg"]), list(case["node_tags"]),
        node_index=case["node_index"], xray_log=case["xray_log"])
    assert cfg == case["expected_cfg"]
    assert warnings == case["expected_warnings"]


def _load_monolith(monkeypatch):
    """Загрузить вендоренный монолит со стабами; HOME зафиксирован.

    Монолит — linux-CLI (omarchy): на уровнях модуля у него ``fcntl`` и
    прочие unix-импорты — на Windows загрузка невозможна, тест честно
    скипается (CI windows это поймал на прогоне ee59739: 4 падения).
    """
    monkeypatch.setenv("HOME", "/golden-home-live")
    loader = SourceFileLoader("omavpn_live", str(MONOLITH))
    spec = importlib.util.spec_from_loader("omavpn_live", loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    try:
        loader.exec_module(module)
    except ImportError as exc:
        pytest.skip(f"вендоренный монолит не импортируется на этой платформе: {exc}")
    return module


@pytest.mark.skipif(not MONOLITH.is_file(), reason="нет вендоренного монолита")
def test_live_comparison_against_monolith(monkeypatch) -> None:
    """Защита от дрейфа: монолит и ядро обязаны давать один выход."""
    module = _load_monolith(monkeypatch)
    for case in _cases():
        collected: list[str] = []
        module.get_configs = lambda _c=case["cfg"]: [copy.deepcopy(_c)]
        module.nodes = lambda _p, _t=case["node_tags"]: [
            {"tag": tag} for tag in _t]
        module.warn = lambda text, _c=collected: _c.append(str(text))
        monolith_out = module.build_xray(0, case["node_index"])
        cfg, warnings = xrayconfig.transform_subscription_config(
            copy.deepcopy(case["cfg"]), list(case["node_tags"]),
            node_index=case["node_index"], xray_log=str(module.XRAY_LOG))
        assert cfg == monolith_out, case["name"]
        assert warnings == collected, case["name"]


class TestHelpers:
    def test_safe_int_rejects_bool_and_garbage(self) -> None:
        assert xrayconfig.safe_int(True, 7) == 7
        assert xrayconfig.safe_int("abc", 3) == 3
        assert xrayconfig.safe_int("12.9", 0) == 12
        assert xrayconfig.safe_int(5, 0, low=10) == 10
        assert xrayconfig.safe_int(50, 0, high=10) == 10

    def test_as_selectors(self) -> None:
        assert xrayconfig.as_selectors("proxy") == ["proxy"]
        assert xrayconfig.as_selectors(["a", 1, "", None]) == ["a", "1"]
        assert xrayconfig.as_selectors(None) == []

    def test_selector_matches(self) -> None:
        assert xrayconfig.selector_matches("proxy-de", "proxy") is True
        assert xrayconfig.selector_matches("proxy-de", "proxy-de") is True
        assert xrayconfig.selector_matches("proxy-de", "nl") is False
        assert xrayconfig.selector_matches("proxy-de", "prox*") is True
        assert xrayconfig.selector_matches("proxy-de", "") is False
