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


def _glob_cfg() -> dict:
    """Подписка: freedom первым, узлы a/b, группа с селектором «b*»."""
    return {
        "inbounds": [{"tag": "in-socks", "port": 9901,
                      "protocol": "socks"}],
        "outbounds": [
            {"tag": "direct", "protocol": "freedom"},
            {"tag": "a", "protocol": "vless"},
            {"tag": "b", "protocol": "vless"},
        ],
        "observatory": {"subjectSelector": ["b*"]},
        "routing": {
            "balancers": [{"tag": "auto", "selector": ["b*"],
                           "strategy": {"type": "leastPing"}}],
            "rules": [{"type": "field", "network": "tcp,udp",
                       "balancerTag": "auto"}],
        },
    }


class TestAuditC2dbaa8:
    """Регрессии аудита c2dbaa8 (R01–R04, R06)."""

    def test_r01_glob_selector_resolved_before_generation(self) -> None:
        # Xray не понимает «b*»: селектор обязан быть раскрыт в явные теги,
        # иначе группа даёт пустой набор и трафик уходит в прямой выход.
        cfg, warnings = xrayconfig.transform_subscription_config(
            _glob_cfg(), ["a", "b"], node_index=-1)
        bal = cfg["routing"]["balancers"][0]
        assert bal["selector"] == ["b"]
        assert cfg["observatory"]["subjectSelector"] == ["b"]
        assert any("раскрыт" in w for w in warnings), warnings

    def test_r01_unmatched_glob_does_not_reach_engine(self) -> None:
        # Шаблон без совпадений снимается: группа непокрыта, маршрут уходит
        # на первую ноду, а не в прямой выход.
        cfg = _glob_cfg()
        cfg["routing"]["balancers"][0]["selector"] = ["z*"]
        cfg, warnings = xrayconfig.transform_subscription_config(
            cfg, ["a", "b"], node_index=-1)
        rule = [r for r in cfg["routing"]["rules"]
                if r.get("network") == "tcp,udp"][0]
        assert "balancerTag" not in rule
        assert rule["outboundTag"] == "a"
        assert any("снят" in w for w in warnings), warnings

    def test_r02_explicit_choice_moves_common_rule(self) -> None:
        # Явный выбор B обязан менять и общее TCP/UDP-правило с узлом A.
        cfg = _glob_cfg()
        cfg["routing"]["balancers"] = []
        cfg.pop("observatory")
        cfg["routing"]["rules"] = [
            {"type": "field", "network": "tcp,udp", "outboundTag": "a"},
            {"domain": ["example.com"], "outboundTag": "a"},
        ]
        cfg, _ = xrayconfig.transform_subscription_config(
            cfg, ["a", "b"], node_index=1)
        rules = cfg["routing"]["rules"]
        common = [r for r in rules
                  if r.get("network") == "tcp,udp"]
        assert common and common[0]["outboundTag"] == "b"
        # Адресное исключение остаётся на своём выходе.
        exception = [r for r in rules if r.get("domain") == ["example.com"]]
        assert exception and exception[0]["outboundTag"] == "a"

    def test_r03_broken_group_leaves_healthy_alone(self) -> None:
        # Ошибка одной группы не меняет маршрут исправной.
        cfg = _glob_cfg()
        cfg["routing"]["balancers"] = [
            {"tag": "broken", "selector": ["z*"],
             "strategy": {"type": "leastPing"}},
            {"tag": "healthy", "selector": ["b"],
             "strategy": {"type": "leastPing"}},
        ]
        cfg.pop("observatory")
        cfg["routing"]["rules"] = [
            {"type": "field", "balancerTag": "broken"},
            {"type": "field", "balancerTag": "healthy"},
        ]
        cfg, warnings = xrayconfig.transform_subscription_config(
            cfg, ["a", "b"], node_index=-1)
        broken_rule = [r for r in cfg["routing"]["rules"]
                       if r.get("type") == "field"
                       and "balancerTag" not in r
                       and r.get("outboundTag")][0]
        healthy_rule = [r for r in cfg["routing"]["rules"]
                        if r.get("balancerTag") == "healthy"]
        assert broken_rule["outboundTag"] == "a"      # сломанная → первая нода
        assert healthy_rule, "исправная группа должна остаться маршрутом"
        assert any("исправные не тронуты" in w for w in warnings), warnings

    def test_r04_no_nodes_fails_closed(self) -> None:
        # Нод нет вовсе: туннель не поднимается, зависящий маршрут — в block,
        # с явным предупреждением (не «подключено» с прямым трафиком).
        cfg, warnings = xrayconfig.transform_subscription_config(
            _glob_cfg(), [], node_index=-1)
        rule = [r for r in cfg["routing"]["rules"]
                if r.get("network") == "tcp,udp"][0]
        assert "balancerTag" not in rule
        assert rule["outboundTag"] == "telegram-api-block"
        assert any("туннель не поднимается" in w for w in warnings), warnings

    def test_r06_two_socks_inbounds_get_unique_ports(self) -> None:
        # Два SOCKS-входа подписки не могут получить один порт.
        cfg = _glob_cfg()
        cfg["inbounds"] = [
            {"tag": "s1", "port": 9901, "protocol": "socks"},
            {"tag": "s2", "port": 9902, "protocol": "socks"},
            {"tag": "h1", "port": 9903, "protocol": "http"},
        ]
        cfg, _ = xrayconfig.transform_subscription_config(
            cfg, ["a", "b"], node_index=0)
        ports = [inb["port"] for inb in cfg["inbounds"]]
        assert len(ports) == len(set(ports)), ports
        assert xrayconfig.safe_int(cfg["inbounds"][0]["port"]) \
            == xrayconfig.SOCKS_PORT


class TestAuditD5d0ed4:
    """Регрессии повторного аудита d5d0ed4 (R01 — префикс-коллизия)."""

    def test_r01_prefix_collision_does_not_pull_direct_outbound(self) -> None:
        # Шаблон «b?» раскрывается в тег ноды «b1», но Xray сопоставляет
        # селектор по префиксу среди ВСЕХ выходов: freedom «b1-direct» тоже
        # подошёл бы под «b1» и тянул бы трафик напрямую. Ни один селектор
        # группы не должен быть префиксом служебного выхода.
        source = {
            "outbounds": [{"tag": "b1-direct", "protocol": "freedom"},
                          {"tag": "b1", "protocol": "vless"}],
            "routing": {"rules": [{"balancerTag": "pool", "network": "tcp,udp"}],
                        "balancers": [{"tag": "pool", "selector": ["b?"]}]},
        }
        out, warnings = xrayconfig.transform_subscription_config(
            source, ["b1"], node_index=-1)
        for group in out["routing"].get("balancers", []):
            assert not any("b1-direct".startswith(s) for s in group["selector"])
        # Прямой выход не тронут, нода осталась в группе под внутренним тегом.
        tags = {o["tag"] for o in out["outbounds"]}
        assert "b1-direct" in tags
        node_tag = next(o["tag"] for o in out["outbounds"]
                        if o.get("protocol") == "vless")
        assert node_tag != "b1"
        assert out["routing"]["balancers"][0]["selector"] == [node_tag]
        assert any("внутренний тег" in w for w in warnings), warnings

    def test_r01_no_collision_leaves_tags_untouched(self) -> None:
        # Контроль: тег ноды НЕ является префиксом служебного выхода —
        # переименования нет, состав группы прежний.
        cfg, warnings = xrayconfig.transform_subscription_config(
            _glob_cfg(), ["a", "b"], node_index=-1)
        assert cfg["routing"]["balancers"][0]["selector"] == ["b"]
        assert not any("внутренний тег" in w for w in warnings), warnings

    def test_r06_port_ceiling_unique(self) -> None:
        # Аудит d5d0ed4, R06: два SOCKS при socks_port=65535 не должны
        # получить один порт — поиск свободного во всём диапазоне.
        data = {"inbounds": [{"protocol": "socks"}, {"protocol": "socks"}]}
        out, _ = xrayconfig.transform_subscription_config(
            data, [], socks_port=65535)
        ports = [row["port"] for row in out["inbounds"]]
        assert len(ports) == len(set(ports)), ports
