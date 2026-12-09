"""Приоритеты профилей маршрутов: шаблоны, конфликты, порядок правил sing-box.

Матрица проверок (Ф3/маршрутизация):

* A1–A3 — встроенные шаблоны, первичный засев, «шаблон → кастомный»;
* B4–B8 — кастомные профили и конфликты доменов, ручные оверрайды, update/delete;
* C9–C13 — итоговый конфиг sing-box: порядок правил, кто побеждает, сбои CLI.

Две песочницы, как и в соседних тестах:

* ``sandbox`` (conftest) — ``OMAVPN_ROOT`` для ``omavpn_core``: настройки и
  профили пишутся только туда;
* ``cli`` — подменённый ``HOME`` и CLI, загруженный как модуль: ``build_singbox``
  читает ``route_overrides.json``/``direct_domains.txt`` из песочницы.

Реальные ``~/.config``, ``~/.local`` и живой VPN не трогаются, ``sing-box`` и сеть
не запускаются. Три сценария поначалу были помечены ``xfail`` по найденным
дефектам ``apply``/``update``; дефекты исправлены в коде, маркеры сняты —
сценарии проходят по-настоящему.
"""

from __future__ import annotations

import copy
import importlib.machinery
import importlib.util
import itertools
import json
import os
from pathlib import Path

import pytest

from omavpn_core import config, profiles, vpn

REPO_ROOT = Path(__file__).resolve().parents[1]
CLI = REPO_ROOT / "bin" / "omavpn"
PROFILE_REASON = "profile:"

_cli_counter = itertools.count()


# --------------------------------------------------------------------------- #
# Общие помощники: поддельный CLI и ответы route list
# --------------------------------------------------------------------------- #

class FakeRun:
    """Подмена ``vpn.run_omavpn``: копит аргументы, отдаёт очередь ответов."""

    def __init__(self, *payloads: str | tuple[int, str, str]) -> None:
        self.calls: list[list[str]] = []
        self.payloads = list(payloads)

    def __call__(self, args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        self.calls.append([str(item) for item in args])
        payload = self.payloads.pop(0) if self.payloads else '{"ok": true}'
        if isinstance(payload, tuple):
            return payload
        return 0, payload, ""

    def commands(self, *words: str) -> list[list[str]]:
        return [call for call in self.calls if _has_sequence(call, words)]


def _has_sequence(args: list[str], words: tuple[str, ...]) -> bool:
    size = len(words)
    return any(args[i : i + size] == list(words) for i in range(len(args) - size + 1))


def route_list(*overrides: dict) -> str:
    return json.dumps({"ok": True, "overrides": list(overrides)})


def override(domain: str, path: str, reason: str = "") -> dict:
    return {"domain": domain, "path": path, "reason": reason, "ts": 1765000000}


def _legacy_profile(settings: dict, name: str, kind: str, path: str,
                    domains: list[str], profile_id: str) -> dict:
    """Профиль в обход ``create``: состояние, оставшееся от старых версий.

    ``create`` теперь отклоняет домен, занятый другим профилем (``domain_taken``),
    но у пользователей такие пары могли остаться с прошлых версий (или
    приехать переносом настроек). Матрица проверяет, что apply/remove ведут
    себя на них предсказуемо, поэтому второй профиль кладём прямо в настройки.
    """
    item = {
        "id": profile_id, "name": name, "kind": kind, "path": path,
        "domains": list(domains), "process_only": False, "builtin": False,
        "enabled": False, "created_at": 1765000000,
    }
    settings.setdefault("profiles", []).append(item)
    config.save_settings(settings)
    return item


@pytest.fixture
def settings(sandbox) -> dict:
    return config.load_settings().data


def _load_cli():
    name = f"omavpn_profile_priority_{next(_cli_counter)}"
    loader = importlib.machinery.SourceFileLoader(name, str(CLI))
    spec = importlib.util.spec_from_loader(name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture()
def cli(tmp_path, monkeypatch):
    """CLI-модуль с HOME внутри tmp_path: файлы маршрутов — в песочнице."""
    home = tmp_path / "home"
    home.mkdir()
    monkeypatch.setenv("HOME", str(home))
    return _load_cli()


def _conf_dir() -> Path:
    """Каталог настроек, который видит CLI: сначала OMAVPN_ROOT, потом HOME.

    Тот же приоритет, что у ``bin/omavpn`` (``OMAVPN_ROOT`` — песочница).
    """
    root = os.environ.get("OMAVPN_ROOT", "").strip()
    return Path(root or os.environ["HOME"]) / ".config" / "omavpn"


def _write_override_file(overrides: dict[str, dict]) -> None:
    conf = _conf_dir()
    conf.mkdir(parents=True, exist_ok=True)
    (conf / "route_overrides.json").write_text(
        json.dumps(overrides), encoding="utf-8"
    )


def _write_direct_domains(text: str) -> None:
    conf = _conf_dir()
    conf.mkdir(parents=True, exist_ok=True)
    (conf / "direct_domains.txt").write_text(text, encoding="utf-8")


def _build_config(cli, monkeypatch, *, refilter=None) -> dict:
    """Конфиг sing-box без сети, systemctl и чтения настоящей подписки."""
    monkeypatch.setattr(cli, "settings", lambda: {})
    monkeypatch.setattr(cli, "telegram_outbound",
                        lambda: {"outbound": "direct", "reason": "", "source": "test"})
    monkeypatch.setattr(cli, "server_endpoints", lambda index: ([], []))
    monkeypatch.setattr(cli, "refilter_rules", lambda: refilter or ([], []))
    monkeypatch.setattr(cli, "bootstrap_doh_ip", lambda: "")
    monkeypatch.setattr(cli, "zapret_active", lambda: True)
    return cli.build_singbox(0, False, "gvisor")


def _rule_index(rules: list[dict], **expected) -> int:
    """Индекс правила, у которого все перечисленные поля совпадают."""
    for index, rule in enumerate(rules):
        if all(rule.get(key) == value for key, value in expected.items()):
            return index
    return -1


# --------------------------------------------------------------------------- #
# A. Встроенные шаблоны
# --------------------------------------------------------------------------- #

def test_all_templates_are_valid_and_domains_are_disjoint():
    """A1: id уникальны, kind/path из допустимых, домены валидны и не пересекаются."""
    items = profiles.templates()
    assert len(items) == len(profiles.BUILTIN_TEMPLATES)
    ids = [item["id"] for item in items]
    assert len(set(ids)) == len(ids)

    owner: dict[str, str] = {}
    for item in items:
        assert item["kind"] in profiles.KINDS, item["id"]
        assert item["path"] in profiles.PATHS, item["id"]
        assert isinstance(item["process_only"], bool), item["id"]
        assert item["domains"] == profiles.normalize_domains(item["domains"]), item["id"]
        for domain in item["domains"]:
            assert profiles.DOMAIN_RE.fullmatch(domain), (item["id"], domain)
            assert domain not in owner, (
                f"домен {domain} есть и в {owner.get(domain)}, и в {item['id']}"
            )
            owner[domain] = item["id"]


def test_seed_profiles_is_idempotent_and_does_not_resurrect_deleted():
    """A2: засев один раз, повтор ничего не добавляет, удалённый профиль не возвращается."""
    settings: dict = {}
    first = profiles._seed_profiles(settings)
    assert first > 0
    seeded_ids = [item["id"] for item in settings["profiles"]]
    assert len(seeded_ids) == first

    assert profiles._seed_profiles(settings) == 0
    assert [item["id"] for item in settings["profiles"]] == seeded_ids

    # пользователь удалил один профиль — повторный засев не воскрешает его
    deleted = seeded_ids[0]
    settings["profiles"] = [item for item in settings["profiles"] if item["id"] != deleted]
    assert profiles._seed_profiles(settings) == 0
    assert deleted not in [item["id"] for item in settings["profiles"]]


def test_seed_profiles_keeps_existing_profiles(settings):
    """A2: при наличии профилей пользователя засев не трогает список вообще."""
    user = profiles.create(settings, "Свой", "game", "proxy", ["my.example"])["profile"]
    before = copy.deepcopy(settings["profiles"])
    assert profiles._seed_profiles(settings) == 0
    assert settings["profiles"] == before
    assert profiles.find(settings, user["id"]) is not None


def test_template_profile_becomes_custom_after_update(settings, monkeypatch):
    """A3: правка снимает builtin; домены включённого профиля менять нельзя."""
    tpl = profiles.template("twitch")
    created = profiles.create(
        settings, tpl["name"], tpl["kind"], tpl["path"], tpl["domains"],
        template_id="twitch",
    )["profile"]
    assert created["builtin"] is True
    reason = f"{PROFILE_REASON}{created['id']}"

    fake = FakeRun(route_list(), '{"ok": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    assert profiles.apply(settings, "twitch")["ok"] is True

    refused = profiles.update(settings, "twitch", domains=["ttvnw.net"])
    assert refused["ok"] is False and refused["error"] == "profile_active"
    assert profiles.find(settings, "twitch")["domains"] == tpl["domains"]

    renamed = profiles.update(settings, "twitch", name="Стримы")
    assert renamed["ok"] is True
    assert renamed["profile"]["builtin"] is False

    fake = FakeRun(route_list(override("twitch.tv", "proxy", reason)), '{"ok": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    assert profiles.remove(settings, "twitch")["removed"] == ["twitch.tv"]

    edited = profiles.update(settings, "twitch", domains=["ttvnw.net"])
    assert edited["ok"] is True
    assert edited["profile"]["builtin"] is False
    assert edited["profile"]["domains"] == ["ttvnw.net"]


# --------------------------------------------------------------------------- #
# B. Кастомные профили и конфликты доменов
# --------------------------------------------------------------------------- #

def test_conflicting_profiles_first_apply_wins_different_paths(settings, monkeypatch):
    """B4: домен у двух профилей с разными путями — побеждает первый apply.

    Второй профиль получает ``kept`` и остаётся выключенным: чужой оверрайд
    (в том числе другого профиля) не перезаписывается.
    """
    proxy = profiles.create(settings, "Прокси", "game", "proxy", ["shared.example"])["profile"]
    direct = _legacy_profile(settings, "Прямо", "game", "direct",
                             ["shared.example"], "direct-legacy")
    proxy_reason = f"{PROFILE_REASON}{proxy['id']}"

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list()))
    first = profiles.apply(settings, proxy["id"])
    assert first["ok"] is True and first["applied"] == ["shared.example"]

    monkeypatch.setattr(
        vpn, "run_omavpn",
        FakeRun(route_list(override("shared.example", "proxy", proxy_reason))),
    )
    second = profiles.apply(settings, direct["id"])
    assert second["kept"] == ["shared.example"]
    assert second["applied"] == [] and second["changed"] is False
    assert profiles.find(settings, direct["id"])["enabled"] is False


def test_conflicting_apply_refuses_with_domain_conflict(settings, monkeypatch):
    """B4: все домены заняты чужим правилом — честный отказ, а не ложный успех."""
    proxy = profiles.create(settings, "Прокси", "game", "proxy", ["shared.example"])["profile"]
    direct = _legacy_profile(settings, "Прямо", "game", "direct",
                             ["shared.example"], "direct-legacy")
    proxy_reason = f"{PROFILE_REASON}{proxy['id']}"

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list()))
    profiles.apply(settings, proxy["id"])

    monkeypatch.setattr(
        vpn, "run_omavpn",
        FakeRun(route_list(override("shared.example", "proxy", proxy_reason))),
    )
    result = profiles.apply(settings, direct["id"])

    assert result["ok"] is False and result["error"] == "domain_conflict"
    assert result["changed"] is False
    assert result["kept"] == ["shared.example"] and result["kept_count"] == 1
    assert proxy["id"] in result["hint"]      # видно, кто держит домен
    assert profiles.find(settings, direct["id"])["enabled"] is False


def test_removing_non_owner_keeps_override(settings, monkeypatch):
    """B4: снятие профиля, который домен не занимал, чужой оверрайд не трогает."""
    owner = profiles.create(settings, "Прокси", "game", "proxy", ["shared.example"])["profile"]
    other = _legacy_profile(settings, "Прямо", "game", "direct",
                            ["shared.example"], "direct-legacy")
    owner_reason = f"{PROFILE_REASON}{owner['id']}"
    profiles.find(settings, owner["id"])["enabled"] = True
    config.save_settings(settings)

    fake = FakeRun(route_list(override("shared.example", "proxy", owner_reason)))
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    result = profiles.remove(settings, other["id"])

    assert result["ok"] is True
    assert result["removed"] == [] and result["kept"] == ["shared.example"]
    assert fake.commands("route", "unset") == []
    assert profiles.find(settings, owner["id"])["enabled"] is True


def test_removing_owner_leaves_domain_unrouted(settings, monkeypatch):
    """B4: после снятия владельца домен не достаётся второму профилю.

    Фактическое поведение: оверрайд снят, второй профиль остаётся выключенным,
    ``active`` не показывает ни активного профиля, ни сироту. Домен уходит в
    ``final=proxy`` — то есть заявка второго профиля теряется молча, пока
    пользователь сам не вызовет apply ещё раз.
    """
    proxy = profiles.create(settings, "Прокси", "game", "proxy", ["shared.example"])["profile"]
    direct = _legacy_profile(settings, "Прямо", "game", "direct",
                             ["shared.example"], "direct-legacy")
    proxy_reason = f"{PROFILE_REASON}{proxy['id']}"

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list()))
    profiles.apply(settings, proxy["id"])
    monkeypatch.setattr(
        vpn, "run_omavpn",
        FakeRun(route_list(override("shared.example", "proxy", proxy_reason))),
    )
    profiles.apply(settings, direct["id"])

    fake = FakeRun(route_list(override("shared.example", "proxy", proxy_reason)))
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    removed = profiles.remove(settings, proxy["id"])
    assert removed["removed"] == ["shared.example"]
    assert len(fake.commands("route", "unset")) == 1

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list()))
    state = profiles.active(settings)
    assert state["profiles"] == [] and state["orphans"] == []
    assert profiles.find(settings, direct["id"])["enabled"] is False


def test_same_domain_same_path_does_not_merge(settings, monkeypatch):
    """B5: одинаковый домен и путь — второй профиль всё равно «чужой».

    Домены не объединяются: второй профиль получает ``kept``, а не ``skipped``,
    хотя целевой путь совпадает. Снятие первого уводит домен из маршрутов.
    """
    first = profiles.create(settings, "A", "game", "proxy", ["same.example"])["profile"]
    second = _legacy_profile(settings, "B", "game", "proxy", ["same.example"], "b-legacy")
    reason = f"{PROFILE_REASON}{first['id']}"

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list()))
    assert profiles.apply(settings, first["id"])["applied"] == ["same.example"]

    monkeypatch.setattr(
        vpn, "run_omavpn", FakeRun(route_list(override("same.example", "proxy", reason)))
    )
    result = profiles.apply(settings, second["id"])
    assert result["skipped"] == [] and result["kept"] == ["same.example"]
    assert profiles.find(settings, second["id"])["enabled"] is False


def test_manual_override_survives_apply_and_remove(settings, monkeypatch):
    """B6: ручной оверрайд (причина без profile:) сильнее профиля и не снимается."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]

    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list(override("twitch.tv", "direct", ""))))
    applied = profiles.apply(settings, profile["id"])
    assert applied["applied"] == [] and applied["kept"] == ["twitch.tv"]
    assert profiles.find(settings, profile["id"])["enabled"] is False

    fake = FakeRun(route_list(override("twitch.tv", "direct", "")))
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    removed = profiles.remove(settings, profile["id"])
    assert removed["removed"] == [] and removed["kept"] == ["twitch.tv"]
    assert fake.commands("route", "unset") == []


def test_update_does_not_leave_old_domain_orphaned(settings, monkeypatch):
    """B7: после update старый домен своего профиля снимается, а не висит сиротой."""
    profile = profiles.create(
        settings, "Twitch", "stream", "proxy", ["old.example", "gone.example"]
    )["profile"]
    reason = f"{PROFILE_REASON}{profile['id']}"

    # Частичный сбой apply: old.example поставлен, gone.example — нет; профиль
    # сохраняется выключенным (так же ведёт себя реальный apply).
    fake = FakeRun(
        route_list(),
        '{"ok": true, "domain": "old.example", "path": "proxy"}',
        (1, "", "omavpn: занято"),
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    failed = profiles.apply(settings, profile["id"])
    assert failed["ok"] is False
    assert profiles.find(settings, profile["id"])["enabled"] is False

    # update читает маршруты и снимает свой оверрайд со старого домена.
    fake = FakeRun(route_list(override("old.example", "proxy", reason)),
                   '{"ok": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    updated = profiles.update(settings, profile["id"], domains=["new.example"])
    assert updated["ok"] is True
    assert updated["removed"] == ["old.example"]
    assert updated["profile"]["domains"] == ["new.example"]
    assert fake.commands("route", "unset")

    # Даже если старая запись как-то пережила update, remove её подберёт:
    # сироты со своей причиной снимаются вместе с доменами профиля.
    fake = FakeRun(route_list(override("old.example", "proxy", reason)))
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    removed = profiles.remove(settings, profile["id"])
    assert "old.example" in removed["removed"]
    assert len(fake.commands("route", "unset")) == 1
    # Фактически: removed == [], old.example остаётся в route_overrides.json.


def test_delete_enabled_profile_removes_only_own_routes(settings, monkeypatch):
    """B8: delete включённого профиля снимает свои маршруты, чужие — целы."""
    profile = profiles.create(
        settings, "Twitch", "stream", "proxy", ["twitch.tv", "ttvnw.net"]
    )["profile"]
    reason = f"{PROFILE_REASON}{profile['id']}"
    profiles.find(settings, profile["id"])["enabled"] = True
    config.save_settings(settings)

    fake = FakeRun(
        route_list(
            override("twitch.tv", "proxy", reason),
            override("ttvnw.net", "proxy", "ручное правило"),
        ),
        '{"ok": true, "domain": "twitch.tv", "removed": true}',
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    result = profiles.delete(settings, profile["id"])

    assert result["ok"] is True and result["deleted"] is True
    assert result["routes_removed"] == ["twitch.tv"]
    assert len(fake.commands("route", "unset")) == 1
    assert "ttvnw.net" not in fake.commands("route", "unset")[0]
    assert [call[2] for call in fake.calls] == ["list", "unset"]
    assert config.load_settings().data["profiles"] == []


def test_delete_keeps_profile_when_unset_fails(settings, monkeypatch):
    """B8: не удалось снять маршрут — профиль не удаляется."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    reason = f"{PROFILE_REASON}{profile['id']}"
    fake = FakeRun(
        route_list(override("twitch.tv", "proxy", reason)),
        (1, "", "не снялось"),
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.delete(settings, profile["id"])

    assert result["ok"] is False
    assert [item["id"] for item in config.load_settings().data["profiles"]] == [profile["id"]]


# --------------------------------------------------------------------------- #
# C. Приоритет в собранном конфиге sing-box
# --------------------------------------------------------------------------- #

def test_rule_order_is_proxy_valve_direct_refilter(cli, monkeypatch):
    """C9: proxy-оверрайды → Valve CIDR → direct-домены → Telegram/xray/SMTP → Re:filter."""
    refilter = (
        [{"tag": "refilter-domain", "type": "local", "format": "binary",
          "path": "/tmp/refilter-domain.srs"}],
        [{"rule_set": ["refilter-domain"], "outbound": "proxy"}],
    )
    cfg = _build_config(cli, monkeypatch, refilter=refilter)
    rules = cfg["route"]["rules"]

    forced = _rule_index(rules, outbound="proxy",
                         domain_suffix=cli.proxy_domains())
    valve = _rule_index(rules, outbound="direct", ip_cidr=cli.direct_cidrs())
    direct = _rule_index(rules, outbound="direct",
                         domain_suffix=cli.direct_domains())
    telegram = _rule_index(rules, process_name=cli.TELEGRAM_PROCESSES)
    xray = _rule_index(rules, process_name=["xray"])
    smtp = _rule_index(rules, port=[25, 465, 587])
    refilter_rule = _rule_index(rules, rule_set=["refilter-domain"])

    assert -1 not in (forced, valve, direct, telegram, xray, smtp, refilter_rule)
    # оверрайд домена обязан побеждать подсети Valve и direct-домены
    assert forced < valve < direct
    # direct-исключения идут раньше Re:filter, а Telegram/xray/SMTP не переставлены
    assert direct < telegram < xray < smtp < refilter_rule


def test_profile_domains_land_in_their_rules(cli, monkeypatch):
    """C10: direct-домен профиля — в direct-правиле, proxy — в forced, без дубля."""
    _write_override_file({
        "dota2.com": {"path": "direct", "reason": "profile:dota2", "ts": 1},
        "twitch.tv": {"path": "proxy", "reason": "profile:twitch", "ts": 1},
    })
    cfg = _build_config(cli, monkeypatch)
    rules = cfg["route"]["rules"]

    # ALWAYS_PROXY_DOMAINS живут отдельным proxy-правилом (порядок групп задаёт
    # `_domain_rules`), поэтому forced здесь — правило с оверрайдами профиля,
    # без «всегда proxy». Порядок относительно direct проверяется по нему.
    forced_domains = [dom for dom in cli.proxy_domains()
                      if dom not in cli.ALWAYS_PROXY_DOMAINS]
    forced_index = _rule_index(rules, outbound="proxy",
                               domain_suffix=forced_domains)
    direct_index = _rule_index(rules, outbound="direct",
                               domain_suffix=cli.direct_domains())
    assert forced_index >= 0 and direct_index >= 0
    assert forced_index < direct_index

    forced = rules[forced_index]["domain_suffix"]
    direct = rules[direct_index]["domain_suffix"]
    assert "twitch.tv" in forced
    assert "twitch.tv" not in direct
    assert "dota2.com" in direct
    assert "dota2.com" not in forced


def test_steam_stays_direct_after_autotune_rewrites_file(cli, monkeypatch):
    """C11: перезапись direct_domains.txt не убирает Steam из прямого маршрута."""
    # zapret-autotune в режиме «обход не работает» оставляет файл без доменов:
    # DEFAULT_DIRECT_DOMAINS тогда не подставляется.
    _write_direct_domains("# zapret-autotune: стратегия vpn, прямых доменов нет\n")

    direct_domains = cli.direct_domains()
    assert "discord.com" not in direct_domains  # файл действительно перекрыл умолчания
    for domain in ("steampowered.com", "steamcommunity.com", "steamusercontent.com"):
        assert domain in direct_domains, domain

    cidrs = cli.direct_cidrs()
    for cidr in ("155.133.224.0/22", "162.254.192.0/21", "185.25.182.0/23"):
        assert cidr in cidrs, cidr

    processes = cli.direct_processes()
    for name in ("steam", "steamwebhelper", "streaming_client"):
        assert name in processes, name

    cfg = _build_config(cli, monkeypatch)
    rules = cfg["route"]["rules"]
    valve = _rule_index(rules, outbound="direct", ip_cidr=cli.direct_cidrs())
    direct = _rule_index(rules, outbound="direct", domain_suffix=cli.direct_domains())
    process_rule = _rule_index(rules, outbound="direct", process_name=cli.direct_processes())
    assert -1 not in (valve, direct, process_rule)
    assert process_rule < direct
    for domain in ("steampowered.com", "steamcommunity.com"):
        assert domain in rules[direct]["domain_suffix"], domain


def test_unknown_domain_falls_to_final_direct(cli, monkeypatch):
    """C12: домен вне профилей и списков попадает в final, а не в «дыру».

    С 4.0.6 (issue #6) маршрут по умолчанию задаёт сценарий: в режиме normal
    («Просто работает», он же по умолчанию) final = direct. Раньше final был
    жёстко proxy, и обычный трафик без правил уходил в туннель.
    """
    unknown = "not-in-any-list.example"
    _write_override_file({
        "dota2.com": {"path": "direct", "reason": "profile:dota2", "ts": 1},
    })
    cfg = _build_config(cli, monkeypatch)
    rules = cfg["route"]["rules"]

    assert cfg["route"]["final"] == "direct"
    assert unknown not in cli.direct_domains()
    assert unknown not in cli.proxy_domains()
    for rule in rules:
        suffixes = rule.get("domain_suffix")
        if suffixes:
            assert unknown not in suffixes, rule


def test_apply_refuses_when_route_list_unreadable(settings, monkeypatch):
    """C13: сбой чтения маршрутов — apply не ставит маршруты и возвращает ошибку."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    fake = FakeRun((1, "", "boom"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, profile["id"])

    assert result["ok"] is False
    assert result["error"] == "route_list_unreadable"
    assert "boom" in result["hint"]
    assert fake.commands("route", "set") == []
    assert fake.commands("route", "unset") == []
    assert config.load_settings().data["profiles"][0]["enabled"] is False


def test_remove_does_not_touch_routes_when_route_list_unreadable(settings, monkeypatch):
    """C13: сбой чтения маршрутов — remove ничего не снимает и честно падает."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    profiles.find(settings, profile["id"])["enabled"] = True
    config.save_settings(settings)
    fake = FakeRun((1, "", "boom"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.remove(settings, profile["id"])

    assert result["ok"] is False
    assert result["error"]
    assert result["removed"] == []
    assert fake.commands("route", "unset") == []
    assert profiles.find(config.load_settings().data, profile["id"])["enabled"] is True
