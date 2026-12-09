"""Стандартные исключения маршрутизации: работают у всех без правки файлов.

Steam Remote Play не работает через туннель: клиент соединяется с пиром по IP,
а steamwebhelper определяет «домашнюю сеть» по внешнему адресу. Через VPN Steam
видит зарубежный IP и отказывается стримить («трансляция вне дома»). Поэтому
имена процессов Valve и подсети SDR-релеев встроены в CLI и попадают в конфиг
sing-box из коробки, без правки direct_processes.txt/direct_cidrs.txt: иначе
клиент не получает карту релеев и выбирает далёкий релей (лаги, потеря звука).

Тест загружает CLI как модуль с подменённым HOME: реальные конфиг и состояние
пользователя не читаются.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import ipaddress
import itertools
import json
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
CLI = REPO_ROOT / "bin" / "omavpn"

_counter = itertools.count()


def _load_cli():
    name = f"omavpn_cli_test_{next(_counter)}"
    loader = importlib.machinery.SourceFileLoader(name, str(CLI))
    spec = importlib.util.spec_from_loader(name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture()
def cli(tmp_path, monkeypatch):
    home = tmp_path / "home"
    home.mkdir()
    monkeypatch.setenv("HOME", str(home))
    return _load_cli()


def test_steam_processes_are_builtin(cli):
    """Steam идёт мимо туннеля даже без direct_processes.txt."""
    assert cli.direct_processes() == cli.BUILTIN_DIRECT_PROCESSES
    for name in ("steam", "steamwebhelper", "streaming_client",
                 "streaming_clien"):
        assert name in cli.direct_processes()


def test_file_adds_processes_without_dropping_builtin(cli):
    path = cli.CONF / "direct_processes.txt"
    path.parent.mkdir(parents=True)
    path.write_text("# свои процессы\nmygame\nsteam\n", encoding="utf-8")
    names = cli.direct_processes()
    assert "mygame" in names
    assert names.count("steam") == 1
    for builtin in cli.BUILTIN_DIRECT_PROCESSES:
        assert builtin in names


def test_private_ranges_never_enter_tunnel(cli):
    """Локальные сети не должны уходить в omavpn0 (иначе нет Remote Play по Wi-Fi)."""
    for cidr in ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
                 "169.254.0.0/16"):
        assert cidr in cli.PRIVATE_CIDRS


def test_valve_relays_are_builtin(cli):
    """Подсети SDR-релеев Valve идут напрямую без direct_cidrs.txt."""
    nets = cli.direct_cidrs()
    assert cli.BUILTIN_DIRECT_CIDRS
    for cidr in cli.BUILTIN_DIRECT_CIDRS:
        assert cidr in nets, cidr
    # точечные проверки, чтобы список не «усох» при правке
    for cidr in ("155.133.224.0/22", "162.254.192.0/21", "185.25.182.0/23"):
        assert cidr in nets


def test_builtin_cidrs_are_valid_and_unique(cli):
    for cidr in cli.BUILTIN_DIRECT_CIDRS:
        ipaddress.ip_network(cidr, strict=False)   # мусор упадёт здесь
    assert len(set(cli.BUILTIN_DIRECT_CIDRS)) == len(cli.BUILTIN_DIRECT_CIDRS)


def test_cidr_file_adds_without_dropping_builtin(cli):
    path = cli.CONF / "direct_cidrs.txt"
    path.parent.mkdir(parents=True)
    # 155.133.224.5/22 — та же сеть, что во встроенном списке: дубль снимаем.
    path.write_text("# свой домашний PC\n203.0.113.7\n155.133.224.5/22\n",
                    encoding="utf-8")
    nets = cli.direct_cidrs()
    assert "203.0.113.7/32" in nets
    assert nets.count("155.133.224.0/22") == 1
    for builtin in cli.BUILTIN_DIRECT_CIDRS:
        assert builtin in nets, builtin


def test_broken_cidr_line_is_skipped(cli):
    """Опечатка в файле не валит список и не теряет встроенные сети."""
    path = cli.CONF / "direct_cidrs.txt"
    path.parent.mkdir(parents=True)
    path.write_text("не-сеть\n999.1.1.1/8\n\n192.0.2.0/24\n", encoding="utf-8")
    nets = cli.direct_cidrs()
    assert "192.0.2.0/24" in nets
    assert "999.1.1.1/8" not in nets
    assert len(nets) == len(cli.BUILTIN_DIRECT_CIDRS) + 1


def test_steam_domains_are_always_direct(cli):
    """Домены SDR и авторизации Steam встроены: их не перетирает автотюн."""
    for dom in ("steampowered.com", "steamcontent.com", "steamstatic.com",
                "steamcommunity.com", "steamusercontent.com"):
        assert dom in cli.ALWAYS_DIRECT_DOMAINS, dom
        assert dom in cli.direct_domains(), dom


def _build_rules(cli, monkeypatch):
    """Правила sing-box без сети, systemctl и файлов пользователя."""
    monkeypatch.setattr(cli, "settings", lambda: {})
    monkeypatch.setattr(cli, "telegram_outbound",
                        lambda: {"outbound": "direct", "reason": "", "source": "test"})
    monkeypatch.setattr(cli, "server_endpoints", lambda index: ([], []))
    monkeypatch.setattr(cli, "refilter_rules", lambda: ([], []))
    monkeypatch.setattr(cli, "bootstrap_doh_ip", lambda: "")
    monkeypatch.setattr(cli, "zapret_active", lambda: True)
    return cli.build_singbox(0, False, "gvisor")["route"]["rules"]


def _rule_index(rules, *, cidrs=None, direct_suffixes=None):
    for index, rule in enumerate(rules):
        if cidrs is not None and rule.get("ip_cidr") == cidrs:
            return index
        if direct_suffixes is not None and rule.get("domain_suffix") == direct_suffixes:
            return index
    return -1


def test_steam_domains_reach_direct_rule(cli, monkeypatch):
    rules = _build_rules(cli, monkeypatch)
    index = _rule_index(rules, direct_suffixes=cli.direct_domains())
    assert index >= 0
    assert rules[index]["outbound"] == "direct"
    for dom in ("steampowered.com", "steamcommunity.com", "steamusercontent.com"):
        assert dom in rules[index]["domain_suffix"], dom


def test_valve_cidrs_rule_between_proxy_and_direct(cli, monkeypatch):
    """Подсети Valve — после proxy-оверрайдов, но до direct-доменов.

    Иначе явный `route set <домен> proxy` молча проигрывал бы подсети:
    ip_cidr-правило стоит раньше и забирает адрес в direct.
    """
    rules = _build_rules(cli, monkeypatch)
    proxy_index = _rule_index(rules, direct_suffixes=cli.proxy_domains())
    cidr_index = _rule_index(rules, cidrs=cli.direct_cidrs())
    direct_index = _rule_index(rules, direct_suffixes=cli.direct_domains())
    assert proxy_index >= 0 and cidr_index >= 0 and direct_index >= 0
    assert proxy_index < cidr_index < direct_index
    assert rules[cidr_index]["outbound"] == "direct"


def test_proxy_override_beats_always_direct_domain(cli, monkeypatch):
    """`route set steampowered.com proxy` сильнее встроенного always-direct."""
    conf = cli.CONF
    conf.mkdir(parents=True)
    (conf / "route_overrides.json").write_text(
        json.dumps({"steampowered.com": {"path": "proxy",
                                         "reason": "ручное правило", "ts": 1}}),
        encoding="utf-8")
    assert "steampowered.com" in cli.proxy_domains()
    assert "steampowered.com" not in cli.direct_domains()
    rules = _build_rules(cli, monkeypatch)
    matching = [r["outbound"] for r in rules
                if "steampowered.com" in r.get("domain_suffix", [])]
    assert matching == ["proxy"]


@pytest.mark.parametrize("confirmed,domain,override,expected", [
    (False, "youtube.com", None, "proxy"),
    (True, "googlevideo.com", None, "direct"),
    (False, "youtube.com", "direct", "direct"),
    (True, "googlevideo.com", "proxy", "proxy"),
    (True, "youtubei.googleapis.com", "direct", "proxy"),
])
def test_youtube_policy_agrees_in_route_list_and_generated_config(
        cli, monkeypatch, capsys, confirmed, domain, override, expected):
    monkeypatch.setattr(cli, "_youtube_wan", lambda: ("eth0", "network-a"))
    monkeypatch.setattr(cli, "zapret_active", lambda: True)
    if confirmed:
        cli.save_json(cli.YT_NETWORK_FILE, {"network": "network-a"})
    overrides = {domain: {"path": override, "reason": "manual", "ts": 1}} if override else {}
    cli.save_route_overrides(overrides)
    assert cli.main(["--json", "route", "list"]) == 0
    result = json.loads(capsys.readouterr().out)
    paths = {row["domain"]: row["path"] for row in result["routes"]}
    assert paths[domain] == expected, "route list reports the wrong effective path"
    rules = _build_rules(cli, monkeypatch)
    matched = next((r["outbound"] for r in rules if any(
        domain == suffix or domain.endswith("." + suffix)
        for suffix in r.get("domain_suffix", []))), "proxy")
    assert matched == expected, "new sing-box config takes the wrong path"


@pytest.mark.parametrize("fingerprint", ["", "network-before-switch"])
def test_direct_without_current_confirmation_does_not_restart(cli, monkeypatch, fingerprint):
    monkeypatch.setattr(cli, "_youtube_wan", lambda: ("eth0", "network-now"))
    monkeypatch.setattr(cli, "zapret_active", lambda: True)
    monkeypatch.setattr(cli, "_restart_after_route_change",
                        lambda: pytest.fail("unconfirmed direct must not restart VPN"))
    result = cli.youtube_set("direct", confirmed_network=fingerprint)
    assert result["ok"] is False
    assert not cli.YT_NETWORK_FILE.exists()


def test_new_config_drops_direct_after_network_change(cli, monkeypatch):
    network = ["network-a"]
    monkeypatch.setattr(cli, "_youtube_wan", lambda: ("eth0", network[0]))
    cli.save_json(cli.YT_NETWORK_FILE, {"network": "network-a"})
    assert any("youtube.com" in r.get("domain_suffix", []) and r.get("outbound") == "direct"
               for r in _build_rules(cli, monkeypatch))
    network[0] = "network-b"
    assert any("youtube.com" in r.get("domain_suffix", []) and r.get("outbound") == "proxy"
               for r in _build_rules(cli, monkeypatch))


# --------------------------------------------------------------------------- #
# Маршрут по умолчанию (final): его задаёт сценарий routing_mode
# --------------------------------------------------------------------------- #

#: Домен, которого нет ни в одном правиле: оверрайдов, списков и умолчаний.
UNKNOWN_DOMAIN = "not-in-any-rule.example"


def _write_settings(cli, data: dict) -> None:
    cli.CONF.mkdir(parents=True, exist_ok=True)
    cli.SETTINGS.write_text(json.dumps(data), encoding="utf-8")


@pytest.mark.parametrize("data,expected", [
    ({}, "direct"),                          # умолчание «Просто работает»
    ({"routing_mode": "normal"}, "direct"),
    ({"routing_mode": "ALL"}, "proxy"),      # регистр не важен
    ({"routing_mode": "опечатка"}, "direct"),
])
def test_route_final_follows_routing_mode(cli, data, expected):
    """route_final: normal → direct, all → proxy, мусор → normal без падения."""
    _write_settings(cli, data)
    assert cli.route_final() == expected


def test_unknown_routing_mode_warns_once_per_process(cli, capsys):
    """Опечатка в routing_mode предупреждает один раз, но читается каждый раз.

    Предупреждение на каждой сборке конфига и каждом `route list` — спам в
    аудите; при этом значение всё равно перечитывается, чтобы исправление
    настроек подхватилось без перезапуска процесса.
    """
    _write_settings(cli, {"routing_mode": "опечатка"})
    assert cli.routing_mode() == "normal"
    assert cli.routing_mode() == "normal"

    err = capsys.readouterr().err
    assert err.count("неизвестный routing_mode") == 1

    # Значение не закешировано: после правки настроек режим меняется.
    _write_settings(cli, {"routing_mode": "all"})
    assert cli.routing_mode() == "all"


@pytest.mark.parametrize("mode,expected", [("normal", "direct"), ("all", "proxy")])
def test_domain_outside_all_rules_takes_final(cli, monkeypatch, mode, expected):
    """Домен вне правил идёт по final сценария, источник — final, не «дыра»."""
    _write_settings(cli, {"routing_mode": mode})
    monkeypatch.setattr(cli, "route_overrides", lambda: {})
    rules = cli._domain_rules()
    assert cli._domain_route(UNKNOWN_DOMAIN, rules) == (expected, "final", "", 0)


def test_domain_route_honours_explicit_final(cli, monkeypatch):
    """`route list`/`direct_domains` читают mode один раз и передают final явно."""
    _write_settings(cli, {"routing_mode": "normal"})
    monkeypatch.setattr(cli, "route_overrides", lambda: {})
    rules = cli._domain_rules()
    assert cli._domain_route(UNKNOWN_DOMAIN, rules, "proxy") == (
        "proxy", "final", "", 0)


@pytest.mark.parametrize("mode", ["normal", "all"])
def test_route_list_does_not_invent_rows_for_unknown_domain(cli, monkeypatch, mode):
    """`route list` перечисляет только явные правила.

    Домен вне правил в списке не появляется: аудит маршрутов читает строки как
    «явные решения» и по ним не должен трогать то, что живёт на final. Сам
    путь для такого домена определён — см. test_domain_outside_all_rules_takes_final.
    """
    _write_settings(cli, {"routing_mode": mode})
    monkeypatch.setattr(cli, "route_overrides", lambda: {})
    rows = cli.route_entries()
    assert rows, "правила по умолчанию не должны быть пустыми"
    # В режиме all строки direct-доменов законно получают source=routing_mode
    # (direct-правила не ставятся), но строк для домена вне правил нет.
    known = {entry[0] for _, rule in cli._domain_rules() for entry in rule}
    assert UNKNOWN_DOMAIN not in {row["domain"] for row in rows}
    assert {row["domain"] for row in rows} <= known


@pytest.mark.parametrize("mode,expected", [("normal", "direct"), ("all", "proxy")])
def test_always_direct_domain_in_all_mode_takes_final(cli, monkeypatch, mode, expected):
    """В режиме all direct-правила в конфиг не попадают — и в `route list` тоже.

    Иначе `route list` показывал бы `direct` для steampowered.com и других
    доменов, хотя sing-box в этом режиме ставит только final=proxy, и панель
    с аудитом принимали бы решения по несуществующему пути. Источник в all —
    `routing_mode`: правило у домена есть, его подавляет режим, и это видно
    в причине. `final` здесь означал бы домен вообще без правил.
    """
    _write_settings(cli, {"routing_mode": mode})
    monkeypatch.setattr(cli, "route_overrides", lambda: {})
    rows = {row["domain"]: row for row in cli.route_entries()}
    row = rows["steampowered.com"]      # встроенный ALWAYS_DIRECT_DOMAINS
    assert row["path"] == expected
    if mode == "all":
        assert row["source"] == "routing_mode"
        assert "routing_mode=all" in row["reason"]
    else:
        assert row["source"] == "always"


@pytest.mark.parametrize("mode,empty", [("normal", False), ("all", True)])
def test_direct_domains_empty_in_all_mode(cli, monkeypatch, mode, empty):
    """В all прямых доменов нет: direct-правило в конфиг не ставится вовсе.

    Проверка ловит регрессию «список считался одинаково для обоих режимов»:
    тогда direct_domains() в all возвращал домены, которые на самом деле
    уходят в туннель (final=proxy).
    """
    _write_settings(cli, {"routing_mode": mode})
    monkeypatch.setattr(cli, "route_overrides", lambda: {})
    domains = cli.direct_domains()
    assert bool(domains) is not empty
    if not empty:
        assert "steampowered.com" in domains
