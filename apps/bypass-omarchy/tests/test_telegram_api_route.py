"""Встроенный профиль Bot API: вход в Xray и правило sing-box.

Bot API (api.telegram.org) провайдер режет напрямую, а process-правило
Telegram Desktop/tg-ws-proxy его не покрывает. Поэтому CLI поднимает в текущем
Xray отдельный локальный HTTP-вход `telegram-api` на 127.0.0.1:10810, через
который разрешён ровно `api.telegram.org`, а всё остальное закрыто block; в
sing-box добавлено правило `api.telegram.org → proxy` до всех direct-правил.

Всё на фикстурах: реальная подписка и живой VPN не читаются. Xray/sing-box
запускаются только на `-test`/`check` с временным конфигом, если бинарь есть.
"""

from __future__ import annotations

import copy
import importlib.machinery
import importlib.util
import itertools
import json
import os
import shutil
import subprocess
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
CLI = REPO_ROOT / "bin" / "omavpn"

_counter = itertools.count()

# Приватный адрес: Xray 26.x отказывается принимать vless без TLS на публичный
# IP («prohibited unless the server address is a private IP or domain»).
NODE_ADDRESS = "10.0.0.10"
NODE_UUID = "b831381d-6324-4d53-ad4f-8cda48b30811"


def _load_cli():
    name = f"omavpn_cli_test_{next(_counter)}"
    loader = importlib.machinery.SourceFileLoader(name, str(CLI))
    spec = importlib.util.spec_from_loader(name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture()
def cli():
    """CLI как модуль; конфиг/состояние — в песочнице OMAVPN_ROOT (conftest)."""
    return _load_cli()


def _binary(name: str) -> str:
    """Путь к бинарю: PATH или пользовательская установка omavpn."""
    candidates = [shutil.which(name),
                  str(Path.home() / ".local/share/omavpn/bin" / name)]
    for path in candidates:
        if path and Path(path).is_file() and os.access(path, os.X_OK):
            return path
    return ""


def _xray_ok(cfg: dict, tmp_path: Path) -> None:
    """`xray -test` на собранном конфиге; без бинаря — пропуск, не падение."""
    binary = _binary("xray")
    if not binary:
        pytest.skip("xray не установлен — проверена структура, конфиг не прогонялся")
    tested = copy.deepcopy(cfg)
    # log.error в песочнице указывает в несуществующий каталог — Xray на этом
    # падает раньше проверки самого конфига
    tested["log"] = {"loglevel": "warning",
                     "error": str(tmp_path / "xray.log"), "access": "none"}
    path = tmp_path / "xray-test.json"
    path.write_text(json.dumps(tested), encoding="utf-8")
    proc = subprocess.run([binary, "run", "-c", str(path), "-test"],
                          capture_output=True, text=True, timeout=60)
    assert proc.returncode == 0, proc.stderr or proc.stdout


def _node(tag: str, address: str = NODE_ADDRESS) -> dict:
    return {"tag": tag, "protocol": "vless",
            "settings": {"vnext": [{"address": address, "port": 443,
                                    "users": [{"id": NODE_UUID,
                                               "encryption": "none"}]}]}}


def _subscription(nodes=("node-a", "node-b"), *, routing=None, inbounds=None,
                  outbounds=None, observatory=None) -> dict:
    if outbounds is None:
        outbounds = [_node(tag) for tag in nodes]
        outbounds.append({"tag": "direct", "protocol": "freedom"})
    cfg = {"outbounds": outbounds}
    if routing is not None:
        cfg["routing"] = routing
    if inbounds is not None:
        cfg["inbounds"] = inbounds
    if observatory is not None:
        cfg["observatory"] = observatory
    return cfg


def _use(cli, monkeypatch, cfg: dict) -> None:
    monkeypatch.setattr(cli, "get_configs", lambda: [cfg])


# --------------------------------------------------------------------------- #
# build_xray: вход Bot API и правила маршрутизации
# --------------------------------------------------------------------------- #

def test_explicit_node_routes_bot_api_through_selected_outbound(cli, monkeypatch,
                                                                tmp_path):
    cfg = _subscription(routing={"rules": [
        {"type": "field", "domain": ["example.org"], "outboundTag": "node-b"}]})
    _use(cli, monkeypatch, cfg)
    built = cli.build_xray(0, 1)            # явно выбрана вторая нода

    api = [i for i in built["inbounds"] if i.get("tag") == cli.TELEGRAM_API_TAG]
    assert len(api) == 1, "вход Bot API должен быть ровно один"
    assert api[0]["protocol"] == "http"
    assert api[0]["listen"] == "127.0.0.1"
    assert api[0]["port"] == 10810 == cli.TELEGRAM_API_PORT

    rules = built["routing"]["rules"]
    # issue #3 ревью, R04: точное имя Bot API — `full:<домен>`.
    assert rules[0] == {"inboundTag": [cli.TELEGRAM_API_TAG],
                        "domain": ["full:" + cli.TELEGRAM_API_DOMAIN],
                        "outboundTag": "node-b"}
    # второй — block; ссылается на реальный blackhole-выход
    blackholes = {o.get("tag") for o in built["outbounds"]
                  if o.get("protocol") == "blackhole"}
    assert rules[1].get("inboundTag") == [cli.TELEGRAM_API_TAG]
    assert "domain" not in rules[1] and "balancerTag" not in rules[1]
    assert rules[1]["outboundTag"] in blackholes
    # третий — глобальное правило домена для остальных входов Xray
    assert rules[2] == {"domain": ["full:" + cli.TELEGRAM_API_DOMAIN],
                        "outboundTag": "node-b"}
    # правила подписки стоят после вставленных и не потеряны
    assert rules[3]["domain"] == ["example.org"]
    _xray_ok(built, tmp_path)


def test_auto_mode_uses_subscription_balancer_tag(cli, monkeypatch, tmp_path):
    cfg = _subscription(
        observatory={"subjectSelector": ["node"],
                     "probeUrl": "https://www.gstatic.com/generate_204",
                     "probeInterval": "1m"},
        routing={
            "balancers": [{"tag": "auto-bal", "selector": ["node"],
                           "strategy": {"type": "leastPing"},
                           "fallbackTag": "node-a"}],
            # одно только `balancerTag` Xray 26.x считает правилом «без полей»;
            # реальная подписка всегда добавляет условие — повторяем это здесь
            "rules": [{"type": "field", "network": "tcp",
                       "balancerTag": "auto-bal"}],
        })
    _use(cli, monkeypatch, cfg)
    built = cli.build_xray(0, -1)           # «Авто»: балансировщик остаётся

    assert built["routing"].get("balancers"), "«Авто» не должно падать на ноду"
    rules = built["routing"]["rules"]
    for index in (0, 2):                    # вход+домен и глобальное правило
        assert rules[index]["balancerTag"] == "auto-bal", index
        assert "outboundTag" not in rules[index], index
    assert rules[1].get("inboundTag") == [cli.TELEGRAM_API_TAG]
    # выдуманного выхода «proxy» в правилах Bot API нет
    assert not any(rule.get("outboundTag") == "proxy" for rule in rules)
    _xray_ok(built, tmp_path)


def test_subscription_without_routing_gets_blackhole(cli, monkeypatch, tmp_path):
    """Подписка без routing и без своего block: добавляем blackhole сами."""
    _use(cli, monkeypatch, {"outbounds": [_node("only"),
                                          {"tag": "direct", "protocol": "freedom"}]})
    built = cli.build_xray(0, 0)

    tags = {o.get("tag"): o for o in built["outbounds"]}
    assert tags[cli.TELEGRAM_API_BLOCK_TAG]["protocol"] == "blackhole"
    # чужие outbounds подписки на месте
    assert "only" in tags and "direct" in tags

    rules = built["routing"]["rules"]
    assert rules[0]["outboundTag"] == "only"
    assert rules[1]["outboundTag"] == cli.TELEGRAM_API_BLOCK_TAG
    assert rules[2]["outboundTag"] == "only"
    _xray_ok(built, tmp_path)


def test_auto_without_balancer_routes_bot_api_to_first_node(cli, monkeypatch,
                                                            tmp_path):
    """«Авто» без балансировщика: Bot API ведём на первую ноду, не в block.

    Подписка без routing и balancers: balancerTag взять неоткуда, а вход без
    выхода закрыт в block — Bot API не работал бы вовсе на живом туннеле.
    Глобальные правила подписки при этом не переписываются: своих правил у неё
    нет, поэтому в списке остаются только наши три.
    """
    _use(cli, monkeypatch, _subscription())   # ни routing, ни balancers
    built = cli.build_xray(0, -1)             # «Авто»

    rules = built["routing"]["rules"]
    # issue #3 ревью, R04: точное имя Bot API — `full:<домен>`.
    assert rules[0] == {"inboundTag": [cli.TELEGRAM_API_TAG],
                        "domain": ["full:" + cli.TELEGRAM_API_DOMAIN],
                        "outboundTag": "node-a"}
    assert rules[1].get("inboundTag") == [cli.TELEGRAM_API_TAG]
    assert rules[1].get("outboundTag") == cli.TELEGRAM_API_BLOCK_TAG
    assert rules[2] == {"domain": ["full:" + cli.TELEGRAM_API_DOMAIN],
                        "outboundTag": "node-a"}
    # «Авто» не выдумывает балансировщик там, где его в подписке нет
    assert "balancers" not in built["routing"]
    _xray_ok(built, tmp_path)


def test_bot_api_inbound_is_never_duplicated(cli, monkeypatch):
    """Подписка принесла вход с нашим тегом и чужой вход на 10810 — оба лишние."""
    inbounds = [
        {"tag": "socks-in", "listen": "0.0.0.0", "port": 1080, "protocol": "socks",
         "settings": {"udp": False}},
        {"tag": cli.TELEGRAM_API_TAG, "listen": "0.0.0.0", "port": 9999,
         "protocol": "socks"},
        # socks/http текущий код переводит на рабочие порты CLI, поэтому
        # «чужой порт 10810» проверяем протоколом, который он не переписывает
        {"tag": "foreign", "listen": "0.0.0.0", "port": 10810,
         "protocol": "dokodemo-door",
         "settings": {"address": "127.0.0.1", "port": 80, "network": "tcp"}},
    ]
    _use(cli, monkeypatch, _subscription(inbounds=inbounds, routing={"rules": []}))
    built = cli.build_xray(0, 0)

    api = [i for i in built["inbounds"] if i.get("tag") == cli.TELEGRAM_API_TAG]
    assert len(api) == 1
    assert api[0]["port"] == cli.TELEGRAM_API_PORT
    assert [i["port"] for i in built["inbounds"]].count(cli.TELEGRAM_API_PORT) == 1
    assert "foreign" not in [i.get("tag") for i in built["inbounds"]]
    assert "socks-in" in [i.get("tag") for i in built["inbounds"]]
    assert all(i["listen"] == "127.0.0.1" for i in built["inbounds"])


def test_probe_config_has_no_bot_api_port_or_rules(cli, monkeypatch, tmp_path):
    """Временный Xray пробы не должен занимать 10810 и тащить наши правила."""
    _use(cli, monkeypatch, _subscription(routing={"rules": [
        {"type": "field", "domain": ["example.org"], "outboundTag": "node-b"}]}))
    built = cli.build_xray(0, 1)
    assert any(i.get("tag") == cli.TELEGRAM_API_TAG for i in built["inbounds"])

    cli._strip_telegram_api(built)
    assert not any(cli._num(i.get("port")) == cli.TELEGRAM_API_PORT
                   for i in built["inbounds"])
    assert all(i.get("tag") != cli.TELEGRAM_API_TAG for i in built["inbounds"])
    rules = built["routing"]["rules"]
    assert rules, "правила подписки должны остаться"
    assert all(cli.TELEGRAM_API_TAG not in (r.get("inboundTag") or [])
               for r in rules)
    # issue #3 ревью, R04: правило Bot API может быть в обоих форматах домена.
    assert not any(r.get("domain") in ([cli.TELEGRAM_API_DOMAIN],
                                       ["full:" + cli.TELEGRAM_API_DOMAIN])
                   for r in rules)
    assert cli.TELEGRAM_API_BLOCK_TAG not in {o.get("tag")
                                              for o in built["outbounds"]}
    assert any(r.get("domain") == ["example.org"] for r in rules)
    _xray_ok(built, tmp_path)


# --------------------------------------------------------------------------- #
# build_singbox: правило api.telegram.org → proxy до direct-исключений
# --------------------------------------------------------------------------- #

def _singbox_rules(cli, monkeypatch, mode: str, *, refilter: bool = False) -> dict:
    """Правила sing-box без сети, systemctl и файлов пользователя."""
    monkeypatch.setattr(cli, "settings", lambda: {"routing_mode": mode})
    monkeypatch.setattr(cli, "telegram_outbound",
                        lambda: {"outbound": "direct", "reason": "",
                                 "source": "test"})
    monkeypatch.setattr(cli, "server_endpoints", lambda index: ([], []))
    if refilter:
        # Разбор `sing-box check` локального .srs здесь не нужен: проверяем
        # только порядок правил, поэтому набор-заглушка.
        monkeypatch.setattr(cli, "refilter_rules", lambda: (
            [{"tag": cli.REFILTER_TAG_DOMAIN, "type": "remote",
              "format": "binary", "url": "https://example.invalid/refilter.srs"}],
            [{"rule_set": [cli.REFILTER_TAG_DOMAIN], "outbound": "proxy"}]))
    else:
        monkeypatch.setattr(cli, "refilter_rules", lambda: ([], []))
    monkeypatch.setattr(cli, "bootstrap_doh_ip", lambda: "")
    monkeypatch.setattr(cli, "zapret_active", lambda: True)
    return cli.build_singbox(0, False, "gvisor")


def _first_index(rules, predicate) -> int:
    return next((i for i, rule in enumerate(rules) if predicate(rule)), -1)


@pytest.mark.parametrize("mode", ["normal", "all"])
def test_bot_api_rule_precedes_direct_and_telegram_rules(cli, monkeypatch, mode):
    cfg = _singbox_rules(cli, monkeypatch, mode, refilter=(mode == "normal"))
    rules = cfg["route"]["rules"]

    api = _first_index(rules, lambda r: r.get("domain") == [cli.TELEGRAM_API_DOMAIN])
    assert api >= 0, "правила для api.telegram.org нет"
    assert rules[api]["outbound"] == "proxy"
    assert sum(1 for r in rules
               if r.get("domain") == [cli.TELEGRAM_API_DOMAIN]) == 1

    direct_ip = _first_index(rules, lambda r: r.get("ip_is_private") is True
                             and r.get("outbound") == "direct")
    telegram = _first_index(rules, lambda r: r.get("process_name") == cli.TELEGRAM_PROCESSES)
    assert direct_ip >= 0 and telegram >= 0
    assert api < direct_ip, "direct-правило переигрывает Bot API"
    assert api < telegram, "процессное правило Telegram переигрывает Bot API"
    if mode == "normal":
        refilter = _first_index(rules, lambda r: "rule_set" in r)
        assert refilter >= 0
        assert api < refilter, "Re:filter переигрывает Bot API"


@pytest.mark.parametrize("mode", ["normal", "all"])
def test_singbox_config_with_bot_api_rule_passes_check(cli, monkeypatch, mode,
                                                       tmp_path):
    binary = _binary("sing-box")
    if not binary:
        pytest.skip("sing-box не установлен — проверена структура, конфиг не прогонялся")
    cfg = _singbox_rules(cli, monkeypatch, mode)
    path = tmp_path / f"singbox-{mode}.json"
    path.write_text(json.dumps(cfg), encoding="utf-8")
    proc = subprocess.run([binary, "check", "-c", str(path)],
                          capture_output=True, text=True, timeout=60)
    assert proc.returncode == 0, proc.stderr or proc.stdout
