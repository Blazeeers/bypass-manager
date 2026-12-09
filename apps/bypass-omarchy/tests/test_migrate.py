"""Тесты миграции legacy-данных в схему 2 (всегда внутри OMAVPN_ROOT)."""

from __future__ import annotations

import json
import stat
from pathlib import Path

from omavpn_core import config, migrate, paths, state as state_mod


def _write(path: Path, text: str) -> None:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(text, encoding="utf-8")


def _write_json(path: Path, payload) -> None:
    _write(path, json.dumps(payload, ensure_ascii=False, indent=2))


def _fill_legacy(root: Path) -> None:
    conf = paths.config_dir(root)
    state_dir = paths.state_dir(root)

    _write_json(
        conf / "settings.json",
        {
            "profile_index": 1,
            "node_index": 2,
            "mode": "tun",
            "strict_route": False,
            "stack": "gvisor",
            "refilter": True,
        },
    )
    _write_json(
        conf / "route_overrides.json",
        {
            "example.org": "proxy",
            "direct.example": {"path": "direct", "reason": "аудит", "ts": 1700000000},
            "broken.example": {"path": "sideways"},
        },
    )
    _write(conf / "subscription", "https://example.invalid/sub/FAKE-NOT-A-SECRET\n")
    _write(conf / "direct_domains.txt", "one.example\n# comment\n\ntwo.example # inline\n")
    _write(conf / "direct_cidrs.txt", "10.0.0.0/8\n")
    _write(conf / "direct_processes.txt", "Telegram\n")

    _write_json(
        state_dir / "state.json",
        {
            "running": True,
            "last_error": "",
            "mode": "tun",
            "profile_index": 1,
            "node_index": 2,
            "started_at": 1700000100.5,
            "last_heal": 1700000200.0,
            "last_heal_actions": ["перезапуск VPN"],
        },
    )
    _write_json(
        state_dir / "telegram_probe.json",
        {
            "probed": True,
            "direct_ok": False,
            "iface": "wlp0",
            "net": "wifi-test",
            "ts": 1700000300.0,
            "endpoints": {},
            "reason": "прямой путь не проходит",
        },
    )
    _write_json(state_dir / "youtube_media.json", {"url": "", "ts": 0, "fails": 0})
    _write(state_dir / "refilter" / "refilter_domains.srs", "x" * 32)


def test_migrates_legacy_tree(sandbox):
    _fill_legacy(sandbox)

    report = migrate.migrate_legacy()

    assert report["written"] is True
    assert any("state.json.bak-" in path for path in report["backups"])
    assert any("state.json" in note for note in report["notes"])

    settings = config.load_settings().data
    assert settings["schema"] == 2
    assert settings["profile_index"] == 1
    assert settings["node_index"] == 2
    assert settings["blocked_list_enabled"] is True

    snapshot = state_mod.load_state()
    assert snapshot["schema"] == 2
    assert snapshot["rev"] == 1
    assert snapshot["vpn"]["state"] == "on"
    assert snapshot["vpn"]["started_at"] == 1700000100.5
    assert snapshot["vpn"]["profile_index"] == 1
    assert snapshot["vpn"]["node_index"] == 2
    assert snapshot["ok"] is True

    assert snapshot["activity"] == [
        {"ts": 1700000200, "kind": "heal", "text": "автолечение: перезапуск VPN"}
    ]
    assert snapshot["routes"]["overrides"] == [
        {"domain": "direct.example", "path": "direct", "reason": "аудит", "since": 1700000000},
        {"domain": "example.org", "path": "proxy", "reason": "", "since": 0},
    ]
    assert snapshot["routes"]["direct_count"] == 2
    assert snapshot["refilter"]["enabled"] is True
    assert snapshot["refilter"]["loaded"] is True
    assert snapshot["refilter"]["updated"] > 0
    assert snapshot["tgwsproxy"]["telegram"]["direct_ok"] is False
    assert snapshot["tgwsproxy"]["telegram"]["net"] == "wifi-test"

    # Старые файлы не удалены; новые — с правами 0600.
    assert (paths.config_dir(sandbox) / "direct_domains.txt").exists()
    assert stat.S_IMODE(paths.state_path(sandbox).stat().st_mode) == 0o600
    assert stat.S_IMODE(paths.settings_path(sandbox).stat().st_mode) == 0o600


def test_second_run_is_idempotent(sandbox):
    _fill_legacy(sandbox)
    first = migrate.migrate_legacy()
    assert first["written"] is True

    state_before = paths.state_path(sandbox).read_text(encoding="utf-8")
    settings_before = paths.settings_path(sandbox).read_text(encoding="utf-8")
    backups_before = sorted(p.name for p in paths.state_dir(sandbox).glob("state.json.bak-*"))
    rev_before = state_mod.load_state()["rev"]

    second = migrate.migrate_legacy()

    assert second["written"] is False
    assert paths.state_path(sandbox).read_text(encoding="utf-8") == state_before
    assert paths.settings_path(sandbox).read_text(encoding="utf-8") == settings_before
    assert sorted(p.name for p in paths.state_dir(sandbox).glob("state.json.bak-*")) == backups_before
    assert state_mod.load_state()["rev"] == rev_before


def test_corrupt_route_overrides_goes_to_notes(sandbox):
    _write(paths.route_overrides_path(sandbox), "{ broken")

    report = migrate.migrate_legacy()

    assert report["written"] is True
    assert any("route_overrides.json" in note for note in report["notes"])
    assert any("route_overrides.json.bak-" in path for path in report["backups"])
    assert state_mod.load_state()["routes"]["overrides"] == []
    # Битый файл на месте — миграция ничего не удаляет.
    assert paths.route_overrides_path(sandbox).read_text(encoding="utf-8") == "{ broken"


def test_corrupt_settings_are_backed_up_and_replaced_with_defaults(sandbox):
    _write(paths.settings_path(sandbox), "{ not json")

    report = migrate.migrate_legacy()

    assert report["written"] is True
    assert any("settings.json" in note for note in report["notes"])
    assert any("settings.json.bak-" in path for path in report["backups"])
    loaded = config.load_settings()
    assert loaded.ok is True
    assert loaded.data["schema"] == 2


def test_empty_root_creates_defaults(sandbox):
    report = migrate.migrate_legacy()

    assert report["written"] is True
    assert report["backups"] == []
    assert any("settings.json нет" in note for note in report["notes"])
    assert any("state.json нет" in note for note in report["notes"])
    assert config.load_settings().data["schema"] == 2
    snapshot = state_mod.load_state()
    assert snapshot["schema"] == 2
    assert snapshot["rev"] == 1
    assert snapshot["vpn"]["state"] == "off"


def test_v2_state_is_not_clobbered(sandbox):
    _fill_legacy(sandbox)
    migrate.migrate_legacy()

    snapshot = state_mod.load_state()
    snapshot["activity"].append({"ts": 1700000900, "kind": "heal", "text": "живое"})
    state_mod.save_state(snapshot)

    report = migrate.migrate_legacy()

    assert report["written"] is False
    assert state_mod.load_state()["activity"][-1]["text"] == "живое"


def test_subscription_is_not_read_into_state(sandbox):
    _fill_legacy(sandbox)
    migrate.migrate_legacy()

    raw = paths.state_path(sandbox).read_text(encoding="utf-8")

    assert "example.invalid" not in raw
    assert "FAKE-NOT-A-SECRET" not in raw
