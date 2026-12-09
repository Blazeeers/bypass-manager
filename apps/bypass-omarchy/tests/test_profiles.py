"""Профили (Ф3): шаблоны, хранение, apply/remove — только на моках.

Ни один тест не запускает ``bin/omavpn``: ``vpn.run_omavpn`` подменяется
функцией-заглушкой, которая копит аргументы и отдаёт заранее заданные
ответы. Реальные ``~/.config/omavpn`` и живой VPN не трогаются: настройки
пишутся в песочницу ``OMAVPN_ROOT`` (фикстура ``sandbox``).
"""

from __future__ import annotations

import json
import re
from pathlib import Path

import pytest

from omavpn_core import config, paths, profiles, vpn

PROFILE_REASON = "profile:"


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
        """Вызовы, в которых подряд идут указанные слова (``route set`` и т. п.)."""
        return [call for call in self.calls if _has_sequence(call, words)]


def _has_sequence(args: list[str], words: tuple[str, ...]) -> bool:
    size = len(words)
    return any(args[i : i + size] == list(words) for i in range(len(args) - size + 1))


def route_list(*overrides: dict) -> str:
    """Ответ ``omavpn --json route list``."""
    return json.dumps({"ok": True, "overrides": list(overrides)})


def override(domain: str, path: str, reason: str = "") -> dict:
    return {"domain": domain, "path": path, "reason": reason, "ts": 1765000000}


@pytest.fixture
def settings(sandbox):
    return config.load_settings().data


# --- шаблоны ---------------------------------------------------------------


def test_builtin_templates_are_valid():
    items = profiles.templates()
    assert len(items) == len(profiles.BUILTIN_TEMPLATES)
    ids = [item["id"] for item in items]
    assert len(set(ids)) == len(ids)
    # первый десяток остался на месте
    assert {"cs2", "dota2", "valorant", "roblox", "warframe", "minecraft",
            "steam-downloads", "twitch", "obs", "discord-voice"} <= set(ids)
    for item in items:
        assert item["kind"] in profiles.KINDS, item["id"]
        assert item["path"] in profiles.PATHS, item["id"]
        assert isinstance(item["process_only"], bool)
        assert isinstance(item["description"], str) and item["description"]
        # домены в шаблоне уже нормализованы и валидны
        assert item["domains"] == profiles.normalize_domains(item["domains"])
    # все виды представлены, включая service
    kinds = {item["kind"] for item in items}
    assert kinds == set(profiles.KINDS)
    assert "service" in kinds
    # процессные профили не притворяются доменными
    for name in ("cs2", "valorant", "obs", "discord-voice"):
        item = profiles.template(name)
        assert item["process_only"] is True
        assert item["domains"] == []


def test_template_ids_and_domains_are_clean():
    """id — kebab-case; домены нормализуемы, у доменных шаблонов непусты."""
    for item in profiles.BUILTIN_TEMPLATES:
        assert re.fullmatch(r"[a-z0-9-]+", item["id"]), item["id"]
        assert isinstance(item["domains"], list), item["id"]
        assert item["domains"] == profiles.normalize_domains(item["domains"])
        if not item["process_only"]:
            assert item["domains"], item["id"]


def test_templates_do_not_share_domains():
    """Один домен — максимум в одном шаблоне: профили не пересекаются."""
    owner: dict[str, str] = {}
    for item in profiles.BUILTIN_TEMPLATES:
        for domain in item["domains"]:
            assert domain not in owner, (
                f"домен {domain} есть и в {owner.get(domain)}, и в {item['id']}"
            )
            owner[domain] = item["id"]


def test_steam_remoteplay_template():
    """Remote Play: домены SDR/авторизации идут напрямую, сессия — не домен."""
    item = profiles.template("steam-remoteplay")
    assert item is not None
    assert item["kind"] == "stream"
    assert item["path"] == "direct"
    assert item["process_only"] is False
    # api.steampowered.com отдаёт карту SDR-релеев — без него клиент выбирает
    # далёкий релей; community/usercontent — авторизация и аватары.
    assert {"steampowered.com", "steamcommunity.com",
            "steamusercontent.com"} <= set(item["domains"])
    for domain in item["domains"]:
        assert profiles.DOMAIN_RE.fullmatch(domain), domain
    # слишком широкий CDN не берём: под akamaihd.net весь чужой трафик
    assert "akamaihd.net" not in item["domains"]
    ids = [tpl["id"] for tpl in profiles.templates()]
    assert ids.count("steam-remoteplay") == 1


def test_template_lookup_returns_copy():
    first = profiles.template("twitch")
    assert first["domains"]
    first["domains"].append("example.com")
    assert "example.com" not in profiles.template("twitch")["domains"]
    assert profiles.template("nope") is None
    assert profiles.template("") is None


# --- первичный засев -------------------------------------------------------


def test_seed_profiles_fills_domain_templates():
    settings: dict = {}
    expected = [tpl for tpl in profiles.BUILTIN_TEMPLATES
                if tpl["path"] == "proxy" and not tpl["process_only"] and tpl["domains"]]

    assert profiles._seed_profiles(settings) == len(expected)

    seeded = settings["profiles"]
    assert [item["id"] for item in seeded] == [tpl["id"] for tpl in expected]
    assert len({item["id"] for item in seeded}) == len(seeded)
    for item, tpl in zip(seeded, expected):
        assert item["domains"] == tpl["domains"]
        assert item["kind"] == tpl["kind"] and item["path"] == tpl["path"]
        assert item["enabled"] is False
        assert item["builtin"] is True
        assert item["process_only"] is False
        assert isinstance(item["created_at"], int)

    # засеваем только то, что уводится через туннель: direct-профилей нет
    assert {item["path"] for item in seeded} == {"proxy"}
    ids = {item["id"] for item in seeded}
    assert not ids & {"dota2", "minecraft", "warframe", "steam-downloads", "roblox"}
    assert {"twitch", "epic-games", "battlenet", "coinbase"} <= ids
    # API-эндпоинты LLM тоже туннельные — попадают в засев
    assert {"openai-api", "gemini-api"} <= ids

    # повторный засев на тех же настройках ничего не добавляет
    assert profiles._seed_profiles(settings) == 0
    assert len(settings["profiles"]) == len(expected)


def test_seed_profiles_keeps_existing_profiles(settings):
    profiles.create(settings, "Мой Twitch", "stream", "proxy", ["twitch.tv"])
    before = json.loads(json.dumps(settings["profiles"]))

    assert profiles._seed_profiles(settings) == 0
    assert settings["profiles"] == before


def test_domain_normalization():
    assert profiles.normalize_domain("  Twitch.TV ") == "twitch.tv"
    assert profiles.normalize_domain("example.com.") == "example.com"
    for bad in ("", "   ", "https://x.com", "x.com/path", "a..b", ".x.com",
                "x y.com", "* .x.com", "192.168.0.1", "пример.рф", None, 42):
        with pytest.raises(profiles.ProfileError):
            profiles.normalize_domain(bad)
    assert profiles.normalize_domains(["A.com", "a.com", "b.com"]) == ["a.com", "b.com"]
    with pytest.raises(profiles.ProfileError):
        profiles.normalize_domains("a.com")


# --- создание/правка/удаление ---------------------------------------------


def test_create_update_delete_persist_in_settings(settings):
    created = profiles.create(
        settings, "Мой Twitch", "stream", "proxy", ["Twitch.tv", "ttvnw.net"],
        template_id="twitch",
    )
    assert created["ok"] is True
    profile = created["profile"]
    assert profile["domains"] == ["twitch.tv", "ttvnw.net"]
    assert profile["enabled"] is False
    assert profile["builtin"] is True
    assert isinstance(profile["created_at"], int)
    assert profile["id"] == "twitch"

    on_disk = config.load_settings().data["profiles"]
    assert [item["id"] for item in on_disk] == ["twitch"]

    renamed = profiles.update(settings, "twitch", name="Стримы")
    assert renamed["profile"]["name"] == "Стримы"
    assert renamed["profile"]["builtin"] is False

    second = profiles.create(settings, "Копия", "stream", "proxy", ["twitchsvc.net"],
                             template_id="twitch")
    assert second["profile"]["id"] == "twitch-2"

    deleted = profiles.delete(settings, "twitch")
    assert deleted["ok"] is True and deleted["deleted"] is True
    assert [item["id"] for item in config.load_settings().data["profiles"]] == ["twitch-2"]


def test_create_rejects_garbage(settings):
    with pytest.raises(profiles.ProfileError):
        profiles.create(settings, "", "game", "proxy", ["a.com"])
    with pytest.raises(profiles.ProfileError):
        profiles.create(settings, "x", "sandbox-game", "proxy", ["a.com"])
    with pytest.raises(profiles.ProfileError):
        profiles.create(settings, "x", "game", "tun", ["a.com"])
    with pytest.raises(profiles.ProfileError):
        profiles.create(settings, "x", "game", "proxy", ["https://a.com/x"])
    assert config.load_settings().data["profiles"] == []


def test_create_refuses_taken_domain(settings):
    """Домен одного профиля нельзя занять вторым: оверрайд живёт по домену."""
    first = profiles.create(settings, "A", "game", "proxy", ["shared.example"])["profile"]
    result = profiles.create(settings, "B", "game", "direct",
                             ["shared.example", "b.example"])

    assert result["ok"] is False and result["error"] == "domain_taken"
    assert result["domains"] == ["shared.example"]
    assert result["taken_by"] == {"shared.example": first["id"]}
    assert "shared.example" in result["hint"]
    assert [item["id"] for item in config.load_settings().data["profiles"]] == [first["id"]]


def test_update_refuses_taken_domain_but_ignores_own(settings):
    first = profiles.create(settings, "A", "game", "proxy", ["shared.example"])["profile"]
    second = profiles.create(settings, "B", "game", "direct", ["b.example"])["profile"]

    own = profiles.update(settings, second["id"], domains=["b.example", "b2.example"])
    assert own["ok"] is True
    assert own["profile"]["domains"] == ["b.example", "b2.example"]

    taken = profiles.update(settings, second["id"],
                            domains=["b.example", "shared.example"])
    assert taken["ok"] is False and taken["error"] == "domain_taken"
    assert taken["taken_by"] == {"shared.example": first["id"]}
    assert profiles.find(settings, second["id"])["domains"] == ["b.example", "b2.example"]


def test_update_removes_stale_own_override(settings, monkeypatch):
    """Замена domains снимает свои оверрайды со старых доменов."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["old.example", "keep.example"])["profile"]
    reason = f"{PROFILE_REASON}{profile['id']}"
    fake = FakeRun(route_list(override("old.example", "proxy", reason)),
                   '{"ok": true}')
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.update(settings, profile["id"], domains=["keep.example"])

    assert result["ok"] is True and result["removed"] == ["old.example"]
    assert result["profile"]["domains"] == ["keep.example"]
    unsets = fake.commands("route", "unset")
    assert len(unsets) == 1 and "old.example" in unsets[0]


def test_update_keeps_domains_when_stale_unset_fails(settings, monkeypatch):
    """Не удалось снять старый маршрут — набор доменов не меняется, ошибка честная."""
    profile = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["old.example", "keep.example"])["profile"]
    reason = f"{PROFILE_REASON}{profile['id']}"
    fake = FakeRun(route_list(override("old.example", "proxy", reason)),
                   (1, "", "boom"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.update(settings, profile["id"], domains=["keep.example"])

    assert result["ok"] is False and result["error"] == "route_unset_failed"
    assert profiles.find(settings, profile["id"])["domains"] == ["old.example",
                                                                 "keep.example"]


def test_update_refuses_when_route_list_unreadable(settings, monkeypatch):
    profile = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["old.example", "keep.example"])["profile"]
    fake = FakeRun((1, "", "boom"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.update(settings, profile["id"], domains=["keep.example"])

    assert result["ok"] is False and result["error"] == "route_list_unreadable"
    assert profiles.find(settings, profile["id"])["domains"] == ["old.example",
                                                                 "keep.example"]


def test_update_unknown_and_active_profile(settings):
    assert profiles.update(settings, "нет", name="x")["error"] == "not_found"

    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    profiles.find(settings, created["id"])["enabled"] = True
    config.save_settings(settings)
    result = profiles.update(settings, created["id"], domains=["other.com"])
    assert result["ok"] is False and result["error"] == "profile_active"


# --- apply -----------------------------------------------------------------


def test_apply_builds_route_set_without_restart(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["twitch.tv", "ttvnw.net"])["profile"]
    fake = FakeRun(route_list())
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is True
    assert result["applied"] == ["twitch.tv", "ttvnw.net"]
    assert result["changed"] is True
    sets = fake.commands("route", "set")
    assert len(sets) == 2
    for call, domain in zip(sets, ["twitch.tv", "ttvnw.net"]):
        assert call[0] == "--json"
        assert domain in call
        assert "proxy" in call
        assert "--no-restart" in call
        assert profile_reason(call) == f"{PROFILE_REASON}{created['id']}"
    # сохранённое состояние: профиль включён
    stored = config.load_settings().data["profiles"][0]
    assert stored["enabled"] is True


def profile_reason(call: list[str]) -> str:
    assert "--reason" in call
    return call[call.index("--reason") + 1]


def test_apply_is_idempotent(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["twitch.tv", "ttvnw.net"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    fake = FakeRun(route_list(
        override("twitch.tv", "proxy", reason),
        override("ttvnw.net", "proxy", reason),
    ))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is True
    assert result["skipped"] == ["twitch.tv", "ttvnw.net"]
    assert result["applied"] == [] and result["changed"] is False
    assert fake.commands("route", "set") == []
    assert len(fake.calls) == 1  # только чтение route list


def test_apply_keeps_foreign_override(settings, monkeypatch):
    """Чужой оверрайд (аудит/ручной) не перезаписываем: он сильнее профиля."""
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    fake = FakeRun(route_list(override("twitch.tv", "direct", "аудит")))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is False
    assert result["error"] == "domain_conflict"
    assert result["applied"] == [] and result["changed"] is False
    assert result["kept"] == ["twitch.tv"] and result["kept_count"] == 1
    assert fake.commands("route", "set") == []
    # ни одного своего правила не поставлено — профиль не «включён»
    assert config.load_settings().data["profiles"][0]["enabled"] is False
    assert "twitch.tv" in result["hint"]


def test_apply_keeps_domain_of_another_profile(settings, monkeypatch):
    """Домен занят старым профилем (profile:<id>) — тоже чужое, не трогаем."""
    created = profiles.create(settings, "Steam Remote Play", "stream", "direct",
                              ["steampowered.com", "steamcommunity.com"])["profile"]
    fake = FakeRun(route_list(
        override("steampowered.com", "direct",
                 f"{PROFILE_REASON}steam-downloads"),
    ))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is True
    assert result["applied"] == ["steamcommunity.com"]
    assert result["kept"] == ["steampowered.com"]
    assert len(fake.commands("route", "set")) == 1
    assert config.load_settings().data["profiles"][0]["enabled"] is True


def test_apply_updates_own_override_path(settings, monkeypatch):
    """Своя запись с другим путём — не чужая: профиль вправе её поправить."""
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    fake = FakeRun(route_list(override("twitch.tv", "direct", reason)))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["applied"] == ["twitch.tv"]
    assert result["kept"] == []
    assert len(fake.commands("route", "set")) == 1


def test_apply_process_only_is_refused_without_commands(settings, monkeypatch):
    cs2 = profiles.template("cs2")
    created = profiles.create(settings, cs2["name"], cs2["kind"], cs2["path"], cs2["domains"],
                              process_only=True, template_id="cs2")["profile"]
    fake = FakeRun()
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is False
    assert result["error"] == profiles.UNSUPPORTED_PROCESS_RULES
    assert fake.calls == []
    assert config.load_settings().data["profiles"][0]["enabled"] is False


def test_apply_partial_failure_keeps_profile_disabled(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["twitch.tv", "ttvnw.net"])["profile"]
    fake = FakeRun(
        route_list(),
        '{"ok": true, "domain": "twitch.tv", "path": "proxy"}',
        (1, "", "omavpn: занято"),
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.apply(settings, created["id"])

    assert result["ok"] is False
    assert [item["domain"] for item in result["failed"]] == ["ttvnw.net"]
    assert result["applied"] == ["twitch.tv"]
    assert config.load_settings().data["profiles"][0]["enabled"] is False


def test_apply_unknown_profile(settings, monkeypatch):
    fake = FakeRun()
    monkeypatch.setattr(vpn, "run_omavpn", fake)
    assert profiles.apply(settings, "нет")["error"] == "not_found"
    assert fake.calls == []


# --- remove ----------------------------------------------------------------


def test_remove_unsets_only_own_overrides(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy",
                              ["twitch.tv", "ttvnw.net"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    fake = FakeRun(route_list(
        override("twitch.tv", "proxy", reason),
        # тот же домен, но правило пользователя — его не трогаем
        override("ttvnw.net", "direct", "ручное правило"),
    ))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.remove(settings, created["id"])

    assert result["ok"] is True
    assert result["removed"] == ["twitch.tv"]
    assert result["kept"] == ["ttvnw.net"]
    unsets = fake.commands("route", "unset")
    assert len(unsets) == 1
    assert "twitch.tv" in unsets[0]
    assert "--no-restart" in unsets[0]
    assert unsets[0][0] == "--json"


def test_remove_preserves_concurrent_cli_setting(settings, monkeypatch):
    """Снятие маршрутов не должно затирать настройку, изменённую параллельно.

    Пока `remove` снимает правила, второй процесс (CLI, панель) законно пишет
    свой ключ. Запись всего старого снимка вернула бы его назад — как было в
    `apply` до исправления.
    """
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun(route_list(
        override("twitch.tv", "proxy", reason))))

    def unset(*args, **kwargs):
        fresh = config.load_settings().data
        fresh["strict_route"] = True
        config.save_settings(fresh)
        return True, ""

    monkeypatch.setattr(profiles, "_route_unset", unset)

    result = profiles.remove(settings, created["id"])

    assert result["ok"] is True
    disk = config.load_settings().data
    assert disk["strict_route"] is True
    assert [item["id"] for item in disk["profiles"]] == [created["id"]]
    assert disk["profiles"][0]["enabled"] is False


def test_remove_does_nothing_when_route_list_unreadable(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    fake = FakeRun((1, "", "boom"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.remove(settings, created["id"])

    assert result["ok"] is False
    assert result["removed"] == []
    assert fake.commands("route", "unset") == []


def test_delete_applied_profile_removes_routes_first(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    fake = FakeRun(
        route_list(override("twitch.tv", "proxy", reason)),
        '{"ok": true, "domain": "twitch.tv", "removed": true}',
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.delete(settings, created["id"])

    assert result["ok"] is True
    assert result["routes_removed"] == ["twitch.tv"]
    assert result["changed"] is True
    assert [call[2] for call in fake.calls] == ["list", "unset"]
    assert fake.commands("route", "unset")
    assert config.load_settings().data["profiles"] == []


def test_delete_preserves_concurrent_cli_setting(settings, monkeypatch):
    """Удаление профиля не затирает параллельную правку настроек.

    `delete` снимает маршруты, и в это время второй процесс может писать
    настройки. Профиль должен исчезнуть, а чужая правка — остаться.
    """
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    reason = f"{PROFILE_REASON}{created['id']}"
    fake = FakeRun(
        route_list(override("twitch.tv", "proxy", reason)),
        '{"ok": true, "domain": "twitch.tv", "removed": true}',
    )
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    def unset(*args, **kwargs):
        fresh = config.load_settings().data
        fresh["strict_route"] = True
        config.save_settings(fresh)
        return True, ""

    monkeypatch.setattr(profiles, "_route_unset", unset)

    result = profiles.delete(settings, created["id"])

    assert result["ok"] is True
    disk = config.load_settings().data
    assert disk["strict_route"] is True
    assert [item for item in disk["profiles"] if item.get("id") == created["id"]] == []


def test_delete_keeps_profile_when_remove_fails(settings, monkeypatch):
    created = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    fake = FakeRun((1, "", "нет связи"))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.delete(settings, created["id"])

    assert result["ok"] is False
    assert [item["id"] for item in config.load_settings().data["profiles"]] == [created["id"]]


# --- active / reconcile ----------------------------------------------------


def test_active_ignores_disabled_profile_with_markers(settings, monkeypatch):
    first = profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])["profile"]
    second = profiles.create(settings, "Roblox", "game", "proxy", ["roblox.com"])["profile"]
    profiles.find(settings, first["id"])["enabled"] = True
    profiles.find(settings, second["id"])["enabled"] = False
    config.save_settings(settings)
    fake = FakeRun(route_list(
        override("twitch.tv", "proxy", f"{PROFILE_REASON}{first['id']}"),
        override("roblox.com", "proxy", f"{PROFILE_REASON}{second['id']}"),
        override("example.com", "direct", "аудит"),
    ))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.active(settings)

    assert result["ok"] is True
    assert [item["id"] for item in result["profiles"]] == [first["id"]]
    assert result["orphans"] == [second["id"]]
    assert len(fake.calls) == 1


def test_active_reports_read_failure(settings, monkeypatch):
    profiles.create(settings, "Twitch", "stream", "proxy", ["twitch.tv"])
    monkeypatch.setattr(vpn, "run_omavpn", FakeRun((1, "", "boom")))
    result = profiles.active(settings)
    assert result["ok"] is False
    assert result["profiles"] == []


# --- безопасность ----------------------------------------------------------

def test_never_touches_real_paths(sandbox):
    """Настройки пишутся только внутрь OMAVPN_ROOT, реальный HOME не тронут."""
    created = profiles.create(config.load_settings().data, "Twitch", "stream", "proxy",
                              ["twitch.tv"])["profile"]
    settings_file = paths.settings_path()
    assert settings_file.is_relative_to(Path(sandbox))
    assert json.loads(settings_file.read_text(encoding="utf-8"))["profiles"][0]["id"] == (
        created["id"]
    )


def test_active_reports_markers_of_missing_profile(settings, monkeypatch):
    fake = FakeRun(route_list(override("gone.com", "proxy", f"{PROFILE_REASON}gone")))
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = profiles.active(settings)

    assert result["profiles"] == []
    assert result["orphans"] == ["gone"]
    assert result["orphan_domains"] == {"gone": ["gone.com"]}


# --- reconcile_routes ------------------------------------------------------


def _write_overrides(entries: dict) -> None:
    path = paths.route_overrides_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(entries), encoding="utf-8")


def _read_overrides() -> dict:
    return json.loads(paths.route_overrides_path().read_text(encoding="utf-8"))


def test_reconcile_routes_prunes_orphans_and_keeps_manual(sandbox):
    _write_overrides(
        {
            "gone.com": {"path": "proxy", "reason": "profile:gone", "ts": 1},
            "old.com": {"path": "proxy", "reason": "profile:office", "ts": 1},
            "kept.com": {"path": "proxy", "reason": "profile:office", "ts": 1},
            "manual.com": {"path": "direct", "reason": "", "ts": 1},
        }
    )
    entries = [
        {
            "id": "office",
            "enabled": True,
            "path": "proxy",
            "domains": ["kept.com", "new.com"],
        }
    ]

    result = profiles.reconcile_routes(entries, root=sandbox)

    assert result["ok"] is True
    assert result["removed"] == ["gone.com", "old.com"]
    assert result["applied"] == ["new.com"]
    assert result["kept"] == []
    assert result["changed"] is True
    overrides = _read_overrides()
    assert set(overrides) == {"kept.com", "manual.com", "new.com"}
    assert overrides["manual.com"]["path"] == "direct"
    assert overrides["new.com"]["reason"] == "profile:office"


def test_reconcile_routes_does_not_take_ctrl_lock_when_locked(sandbox, monkeypatch):
    def boom(path):  # pragma: no cover - вызов означал бы повторный flock
        raise AssertionError("ctrl.lock взят повторно")

    monkeypatch.setattr(profiles.store, "file_lock", boom)

    result = profiles.reconcile_routes(
        [{"id": "office", "enabled": True, "path": "proxy", "domains": ["a.com"]}],
        root=sandbox,
        locked=True,
    )

    assert result["ok"] is True
    assert result["applied"] == ["a.com"]


def test_reconcile_routes_takes_ctrl_lock_by_default(sandbox, monkeypatch):
    seen: list[str] = []
    real = profiles.store.file_lock

    def spy(path):
        seen.append(str(path))
        return real(path)

    monkeypatch.setattr(profiles.store, "file_lock", spy)

    profiles.reconcile_routes(
        [{"id": "office", "enabled": True, "path": "proxy", "domains": ["a.com"]}],
        root=sandbox,
    )

    assert seen and seen[0].endswith("ctrl")
