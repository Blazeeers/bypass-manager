"""Перенос настроек (Ф5): экспорт без секретов, импорт с отчётом и лимитами."""

from __future__ import annotations

import json
from pathlib import Path

import pytest

from omavpn_core import config, paths, transfer

UUID = "123e4567-e89b-12d3-a456-426614174000"
VLESS = f"vless://{UUID}@de.example.com:443?pbk=PUBKEY_abcdef#Сервер"


def _saved(settings: dict | None = None) -> dict:
    saved = config.save_settings(settings or {})
    return config.load_settings().data


def test_export_excludes_secrets_and_masks_links():
    settings = _saved(
        {
            "mtu": 1400,
            "subscription_url": "https://sub.example.com/personal-token",
            "health_checks": [{"id": "site", "url": VLESS}],
        }
    )

    payload = transfer.export(settings)

    assert payload["version"] == 1
    assert payload["app"] == "omavpn"
    assert payload["secrets_included"] is False
    assert "subscription_url" not in payload["settings"]
    dumped = json.dumps(payload, ensure_ascii=False)
    assert UUID not in dumped
    assert "PUBKEY_abcdef" not in dumped
    assert "personal-token" not in dumped
    assert payload["settings"]["mtu"] == 1400


def test_export_with_secrets_keeps_values():
    settings = _saved(
        {"subscription_url": "https://sub.example.com/token", "health_checks": [{"url": VLESS}]}
    )
    payload = transfer.export(settings, include_secrets=True)
    assert payload["secrets_included"] is True
    assert payload["settings"]["subscription_url"] == "https://sub.example.com/token"
    assert payload["settings"]["health_checks"][0]["url"] == VLESS


def test_import_applies_valid_keys_and_makes_backup(sandbox):
    _saved({"mtu": 1400, "node_index": 2})
    target = paths.settings_path()
    before = target.read_bytes()

    payload = {
        "version": 1,
        "app": "omavpn",
        "settings": {"mtu": 1500, "youtube_via_vpn": False, "unknown": 1},
    }
    report = transfer.import_settings(config.load_settings().data, payload)

    assert report["ok"] is True
    assert set(report["applied"]) == {"mtu", "youtube_via_vpn"}
    assert "unknown" in report["skipped"]
    assert report["skipped_reasons"]["unknown"] == "неизвестный ключ"
    backup = Path(report["backup"])
    assert backup.exists() and backup.read_bytes() == before

    after = config.load_settings().data
    assert after["mtu"] == 1500
    assert after["youtube_via_vpn"] is False
    assert after["node_index"] == 2


def test_import_empty_does_not_touch_settings(sandbox):
    _saved({"mtu": 1400})
    target = paths.settings_path()
    before = target.read_bytes()

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {}},
    )

    assert report["ok"] is True and report["applied"] == []
    assert report["backup"] == "" and report["changed"] is False
    assert target.read_bytes() == before


@pytest.mark.parametrize(
    "payload",
    [
        "это не JSON",
        "[]",
        {"version": 9, "settings": {"mtu": 1400}},
        {"version": 1, "settings": []},
        {"version": 1, "app": "чужое", "settings": {"mtu": 1400}},
        {"version": 1},
    ],
)
def test_import_broken_payload_keeps_settings(sandbox, payload):
    _saved({"mtu": 1400})
    target = paths.settings_path()
    before = target.read_bytes()

    report = transfer.import_settings(config.load_settings().data, payload)

    assert report["ok"] is False and report["error"]
    assert report["applied"] == []
    assert target.read_bytes() == before


def test_import_size_limit(sandbox):
    _saved({"mtu": 1400})
    target = paths.settings_path()
    before = target.read_bytes()

    huge = "a" * (transfer.MAX_BYTES + 1)
    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"health_checks": [{"note": huge}]}},
    )
    assert report["ok"] is False and report["error"] == "payload_too_large"
    assert target.read_bytes() == before

    raw = transfer.import_settings(config.load_settings().data, "{" + huge)
    assert raw["ok"] is False and raw["error"] == "payload_too_large"


def test_import_link_limit(sandbox):
    _saved({"mtu": 1400})
    target = paths.settings_path()
    before = target.read_bytes()

    too_many = {
        "version": 1,
        "app": "omavpn",
        "settings": {
            "health_checks": [{"id": str(index), "url": VLESS} for index in range(501)]
        },
    }
    report = transfer.import_settings(config.load_settings().data, too_many)
    assert report["ok"] is False and report["error"] == "too_many_links"
    assert report["links"] == 501
    assert target.read_bytes() == before


def test_import_drops_non_dict_items_in_lists(sandbox):
    _saved({})
    report = transfer.import_settings(
        config.load_settings().data,
        {
            "version": 1,
            "app": "omavpn",
            "settings": {
                "profiles": [
                    {
                        "id": "ok",
                        "name": "Ok",
                        "kind": "game",
                        "path": "direct",
                        "domains": ["ok.example"],
                        "enabled": False,
                    },
                    "мусор",
                    3,
                ]
            },
        },
    )
    assert report["ok"] is True
    assert report["dropped"] == ["profiles"]
    assert [item["id"] for item in config.load_settings().data["profiles"]] == ["ok"]


def test_import_list_without_dicts_keeps_existing_profiles(sandbox):
    _saved({"profiles": [{"id": "Office", "name": "Office"}]})

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": ["Office"]}},
    )

    assert report["ok"] is True
    assert report["applied"] == []
    assert "profiles" in report["skipped"]
    assert "объект" in report["skipped_reasons"]["profiles"]
    assert [item["id"] for item in config.load_settings().data["profiles"]] == ["Office"]


def test_import_empty_list_still_clears_profiles(sandbox):
    _saved({"profiles": [{"id": "Office"}]})

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": []}},
    )

    assert report["ok"] is True
    assert report["applied"] == ["profiles"]
    assert config.load_settings().data["profiles"] == []


def test_export_with_secrets_includes_subscription_file(sandbox):
    _saved({})
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_text("https://example.invalid/demo\n", encoding="utf-8")

    payload = transfer.export(config.load_settings().data, include_secrets=True)

    assert payload["secrets_included"] is True
    assert payload["settings"]["subscription_url"] == "https://example.invalid/demo"

    plain = transfer.export(config.load_settings().data)
    assert "subscription_url" not in plain["settings"]
    assert "example.invalid" not in json.dumps(plain, ensure_ascii=False)


def test_import_with_secrets_writes_subscription_file(sandbox):
    _saved({})

    report = transfer.import_settings(
        config.load_settings().data,
        {
            "version": 1,
            "app": "omavpn",
            "secrets_included": True,
            "settings": {"subscription_url": "https://example.invalid/demo"},
        },
    )

    assert report["ok"] is True
    assert "subscription_url" in report["applied"]
    assert paths.subscription_path().read_text(encoding="utf-8").strip() == (
        "https://example.invalid/demo"
    )


def test_import_rejects_bad_subscription_url(sandbox):
    _saved({})

    report = transfer.import_settings(
        config.load_settings().data,
        {
            "version": 1,
            "app": "omavpn",
            "secrets_included": True,
            "settings": {"subscription_url": "ftp://example.invalid/demo"},
        },
    )

    assert report["ok"] is True
    assert report["applied"] == []
    assert "subscription_url" in report["skipped"]
    assert "http" in report["skipped_reasons"]["subscription_url"]
    assert not paths.subscription_path().exists()


def test_import_skips_bad_type_without_writing(sandbox):
    _saved({"mtu": 1400})
    target = paths.settings_path()
    before = target.read_bytes()

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"mtu": "abc"}},
    )
    assert report["ok"] is True and report["applied"] == []
    assert "mtu" in report["skipped"]
    assert target.read_bytes() == before


def test_import_does_not_apply_unmarked_secrets(sandbox):
    _saved({})
    target = paths.settings_path()
    before = target.read_bytes()

    report = transfer.import_settings(
        config.load_settings().data,
        {
            "version": 1,
            "app": "omavpn",
            "settings": {"subscription_url": "https://sub.example.com/token"},
        },
    )
    assert report["applied"] == []
    assert report["skipped_reasons"]["subscription_url"] == "секрет не включён в файл"
    assert target.read_bytes() == before


def test_import_requires_json_true_for_secrets(sandbox):
    _saved({})

    for flag in ("false", "true", 1, [True]):
        report = transfer.import_settings(
            config.load_settings().data,
            {
                "version": 1,
                "app": "omavpn",
                "secrets_included": flag,
                "settings": {"subscription_url": "https://example.invalid/demo"},
            },
        )
        assert report["ok"] is True
        assert report["applied"] == []
        assert report["secrets_included"] is False
        assert "subscription_url" in report["skipped"]
        assert not paths.subscription_path().exists()


def _write_overrides(entries: dict) -> None:
    path = paths.route_overrides_path()
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(json.dumps(entries), encoding="utf-8")


def _overrides() -> dict:
    return json.loads(paths.route_overrides_path().read_text(encoding="utf-8"))


def test_import_empty_profiles_prunes_their_routes(sandbox):
    _saved(
        {
            "profiles": [
                {
                    "id": "office",
                    "name": "Office",
                    "kind": "game",
                    "path": "direct",
                    "domains": ["example.com"],
                    "enabled": True,
                }
            ]
        }
    )
    _write_overrides(
        {
            "example.com": {"path": "direct", "reason": "profile:office", "ts": 1},
            "other.com": {"path": "proxy", "reason": "ручной", "ts": 2},
        }
    )

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": []}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["applied"] == ["profiles"]
    assert report["routes_removed"] == ["example.com"]
    overrides = _overrides()
    assert "example.com" not in overrides
    assert overrides["other.com"]["reason"] == "ручной"


def test_import_disabled_profile_prunes_routes_but_keeps_profile(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": True,
    }
    _saved({"profiles": [profile]})
    _write_overrides(
        {"example.com": {"path": "direct", "reason": "profile:office", "ts": 1}}
    )

    disabled = dict(profile, enabled=False)
    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [disabled]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_removed"] == ["example.com"]
    assert _overrides() == {}
    profiles = config.load_settings().data["profiles"]
    assert [item["id"] for item in profiles] == ["office"]
    assert profiles[0]["enabled"] is False


def test_import_keeps_routes_of_still_enabled_profile(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": True,
    }
    _saved({"profiles": [profile]})
    _write_overrides(
        {"example.com": {"path": "direct", "reason": "profile:office", "ts": 1}}
    )

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_removed"] == []
    assert "example.com" in _overrides()


def test_import_rejects_routing_change_of_enabled_profile(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["old.example"],
        "enabled": True,
    }
    _saved({"profiles": [profile]})
    _write_overrides(
        {
            "old.example": {
                "path": "direct",
                "reason": "profile:office",
                "ts": 1,
            }
        }
    )

    changed = dict(profile, path="proxy", domains=["new.example"])
    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [changed]}},
        root=sandbox,
    )

    assert report["ok"] is False
    assert report["error"] == "profile_active"
    assert report["profiles"] == ["office"]
    assert "выключите" in report["hint"]
    # Ни настройки, ни маршруты не изменились.
    saved = config.load_settings().data["profiles"][0]
    assert saved["domains"] == ["old.example"] and saved["path"] == "direct"
    assert set(_overrides()) == {"old.example"}


def test_import_allows_disabled_profile_routing_change(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["old.example"],
        "enabled": True,
    }
    _saved({"profiles": [profile]})
    _write_overrides(
        {
            "old.example": {
                "path": "direct",
                "reason": "profile:office",
                "ts": 1,
            }
        }
    )

    changed = dict(profile, enabled=False, path="proxy", domains=["new.example"])
    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [changed]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_removed"] == ["old.example"]
    assert _overrides() == {}
    saved = config.load_settings().data["profiles"][0]
    assert saved["domains"] == ["new.example"] and saved["enabled"] is False


def test_import_invalid_profile_object_keeps_working_profile(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": True,
    }
    _saved({"profiles": [profile]})
    _write_overrides(
        {"example.com": {"path": "direct", "reason": "profile:office", "ts": 1}}
    )

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [{}]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["applied"] == []
    assert "profiles" in report["skipped"]
    assert "id" in report["skipped_reasons"]["profiles"]
    assert [item["id"] for item in config.load_settings().data["profiles"]] == ["office"]
    assert set(_overrides()) == {"example.com"}


def test_import_enabled_profile_on_clean_root_restores_routes(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_applied"] == ["example.com"]
    assert report["routes_removed"] == []
    assert _overrides() == {
        "example.com": {
            "path": "proxy",
            "reason": "profile:office",
            "ts": _overrides()["example.com"]["ts"],
        }
    }
    saved = config.load_settings().data["profiles"][0]
    assert saved["enabled"] is True and saved["domains"] == ["example.com"]


def test_import_keeps_short_form_manual_override(sandbox):
    _write_overrides({"example.com": "direct"})
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_applied"] == []
    assert report["routes_kept"] == ["example.com"]
    assert _overrides() == {"example.com": "direct"}
    assert config.load_settings().data["profiles"][0]["enabled"] is True


@pytest.mark.parametrize(
    "manual",
    [
        "direct",
        {"path": "direct", "reason": "", "ts": 1},
    ],
)
def test_import_keeps_manual_override_with_equivalent_domain(sandbox, manual):
    _write_overrides({"EXAMPLE.com.": manual})
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_applied"] == []
    assert report["routes_kept"] == ["example.com"]
    data = _overrides()
    assert list(data) == ["EXAMPLE.com."]
    assert data["EXAMPLE.com."] == manual


def test_import_removes_stale_route_of_same_profile(sandbox):
    _saved({})
    _write_overrides(
        {
            "old.example": {"path": "direct", "reason": "profile:office", "ts": 1},
            "manual.example": "proxy",
            "audit.example": {"path": "direct", "reason": "аудит", "ts": 2},
        }
    )
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["new.example"],
        "enabled": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["routes_removed"] == ["old.example"]
    assert report["routes_applied"] == ["new.example"]
    data = _overrides()
    assert "old.example" not in data
    assert data["new.example"]["path"] == "proxy"
    assert data["new.example"]["reason"] == "profile:office"
    assert data["manual.example"] == "proxy"
    assert data["audit.example"]["reason"] == "аудит"


def test_import_enabled_process_only_is_refused(sandbox):
    _saved({})
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": True,
        "process_only": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is False
    assert report["error"] == "unsupported_process_rules"
    assert report["profiles"] == ["office"]
    assert "process_name" in report["hint"]
    assert config.load_settings().data["profiles"] == []
    assert not paths.route_overrides_path().exists()


def test_import_disabled_process_only_is_stored_without_route(sandbox):
    profile = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "proxy",
        "domains": ["example.com"],
        "enabled": False,
        "process_only": True,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [profile]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["applied"] == ["profiles"]
    saved = config.load_settings().data["profiles"][0]
    assert saved["process_only"] is True and saved["enabled"] is False
    assert report["routes_applied"] == []
    assert not paths.route_overrides_path().exists()


def test_import_mixed_profile_list_does_not_partially_replace(sandbox):
    """Один битый элемент отменяет всё поле: частичный список стёр бы остальных."""
    good = {
        "id": "office",
        "name": "Office",
        "kind": "game",
        "path": "direct",
        "domains": ["example.com"],
        "enabled": True,
    }
    _saved({"profiles": [good]})
    _write_overrides(
        {"example.com": {"path": "direct", "reason": "profile:office", "ts": 1}}
    )
    second = {
        "id": "twitch",
        "name": "Twitch",
        "kind": "stream",
        "path": "proxy",
        "domains": ["twitch.tv"],
        "enabled": False,
    }

    report = transfer.import_settings(
        config.load_settings().data,
        {"version": 1, "app": "omavpn", "settings": {"profiles": [second, {}]}},
        root=sandbox,
    )

    assert report["ok"] is True
    assert report["applied"] == []
    assert "profiles" in report["skipped"]
    assert "профиль #2" in report["skipped_reasons"]["profiles"]
    assert [item["id"] for item in config.load_settings().data["profiles"]] == ["office"]
    assert set(_overrides()) == {"example.com"}


def test_export_with_corrupt_subscription_reports_warning(sandbox):
    """Нечитаемая подписка не отменяет экспорт остальных настроек."""
    _saved({"mtu": 1400})
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_bytes(b"https://example.invalid/\xff\xfe")

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["secrets_included"] is True
    assert "subscription_url" not in payload["settings"]
    assert payload["settings"]["mtu"] == 1400
    assert payload["warnings"] and "не в UTF-8" in payload["warnings"][0]


def test_export_with_corrupt_subscription_drops_stale_url(sandbox):
    """Нечитаемая подписка убирает оба ключа подписки из настроек."""
    _saved(
        {
            "mtu": 1400,
            "subscription": "https://old.example.invalid/legacy",
            "subscription_url": "https://old.example.invalid/stale",
        }
    )
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_bytes(b"https://example.invalid/\xff\xfe")

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["warnings"] and "не в UTF-8" in payload["warnings"][0]
    assert "subscription_url" not in payload["settings"]
    assert "subscription" not in payload["settings"]
    assert payload["settings"]["mtu"] == 1400
    assert "old.example.invalid" not in json.dumps(payload, ensure_ascii=False)


def test_export_with_valid_subscription_keeps_url(sandbox):
    """Валидный файл подписки — адрес в экспорте есть, предупреждений нет."""
    _saved({"subscription_url": "https://old.example.invalid/stale"})
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_text("https://example.invalid/fresh\n", encoding="utf-8")

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["settings"]["subscription_url"] == "https://example.invalid/fresh"
    assert "warnings" not in payload


def test_export_with_file_subscription_beats_both_settings_keys(sandbox):
    """Валидный файл подписки — единственный адрес в переносе и при импорте."""
    _saved(
        {
            "mtu": 1400,
            "subscription": "https://old.example.invalid/legacy",
            "subscription_url": "https://newer.example.invalid/settings",
        }
    )
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_text("https://fresh.example.invalid/file\n", encoding="utf-8")

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["settings"]["subscription_url"] == (
        "https://fresh.example.invalid/file"
    )
    assert "subscription" not in payload["settings"]
    dumped = json.dumps(payload["settings"], ensure_ascii=False)
    assert "old.example.invalid" not in dumped
    assert "newer.example.invalid" not in dumped

    clean = sandbox / "clean"
    report = transfer.import_settings({}, payload, root=clean)

    assert report["ok"] is True
    assert "subscription_url" in report["applied"]
    assert paths.subscription_path(clean).read_text(encoding="utf-8").strip() == (
        "https://fresh.example.invalid/file"
    )


def test_export_without_subscription_file_keeps_modern_key(sandbox):
    """Нет файла подписки: главнее subscription_url, дубль не переносится."""
    _saved(
        {
            "subscription": "https://old.example.invalid/legacy",
            "subscription_url": "https://newer.example.invalid/settings",
        }
    )

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["settings"]["subscription_url"] == (
        "https://newer.example.invalid/settings"
    )
    assert "subscription" not in payload["settings"]
    assert "old.example.invalid" not in json.dumps(
        payload["settings"], ensure_ascii=False
    )

    clean = sandbox / "clean"
    report = transfer.import_settings({}, payload, root=clean)

    assert report["ok"] is True
    assert paths.subscription_path(clean).read_text(encoding="utf-8").strip() == (
        "https://newer.example.invalid/settings"
    )


def test_export_without_subscription_file_migrates_legacy_key(sandbox):
    """Нет файла подписки и нет subscription_url: legacy-ключ становится им."""
    _saved({"subscription": "https://legacy.example.invalid/token"})

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["settings"]["subscription_url"] == (
        "https://legacy.example.invalid/token"
    )
    assert "subscription" not in payload["settings"]

    clean = sandbox / "clean"
    report = transfer.import_settings({}, payload, root=clean)

    assert report["ok"] is True
    assert paths.subscription_path(clean).read_text(encoding="utf-8").strip() == (
        "https://legacy.example.invalid/token"
    )


def test_export_without_subscription_file_falls_back_to_valid_legacy(sandbox):
    """Невалидный subscription_url не вытесняет рабочий legacy-адрес."""
    _saved(
        {
            "subscription_url": "not-a-url",
            "subscription": "https://legacy.example.invalid/real-token",
        }
    )

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert payload["settings"]["subscription_url"] == (
        "https://legacy.example.invalid/real-token"
    )
    assert "subscription" not in payload["settings"]

    clean = sandbox / "clean"
    report = transfer.import_settings({}, payload, root=clean)

    assert report["ok"] is True
    assert paths.subscription_path(clean).read_text(encoding="utf-8").strip() == (
        "https://legacy.example.invalid/real-token"
    )


def test_export_without_subscription_file_drops_invalid_candidates(sandbox):
    """Оба адреса невалидны — в переносе нет ни одного ключа подписки."""
    _saved(
        {
            "subscription_url": "not-a-url",
            "subscription": "ftp://legacy.example.invalid/token",
        }
    )

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert "subscription_url" not in payload["settings"]
    assert "subscription" not in payload["settings"]
    dumped = json.dumps(payload, ensure_ascii=False)
    assert "not-a-url" not in dumped
    assert "legacy.example.invalid" not in dumped


def test_export_with_invalid_subscription_file_drops_addresses(sandbox):
    """Невалидное содержимое файла не экспортируется, причина — в warnings."""
    _saved(
        {
            "subscription_url": "https://old.example.invalid/stale",
            "subscription": "https://old.example.invalid/legacy",
        }
    )
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_text("not-a-url\n", encoding="utf-8")

    payload = transfer.export(
        config.load_settings().data, include_secrets=True, root=sandbox
    )

    assert "subscription_url" not in payload["settings"]
    assert "subscription" not in payload["settings"]
    assert payload["warnings"] and "невалидна" in payload["warnings"][0]
    assert "old.example.invalid" not in json.dumps(payload, ensure_ascii=False)


def test_import_with_secrets_repairs_corrupt_subscription(sandbox):
    """Валидный URL из файла переноса чинит испорченный файл подписки."""
    _saved({})
    subscription = paths.subscription_path()
    subscription.parent.mkdir(parents=True, exist_ok=True)
    subscription.write_bytes(b"\xff\xfe broken")

    report = transfer.import_settings(
        config.load_settings().data,
        {
            "version": 1,
            "app": "omavpn",
            "secrets_included": True,
            "settings": {"subscription_url": "https://example.invalid/demo"},
        },
        root=sandbox,
    )

    assert report["ok"] is True
    assert "subscription_url" in report["applied"]
    assert subscription.read_text(encoding="utf-8").strip() == (
        "https://example.invalid/demo"
    )
