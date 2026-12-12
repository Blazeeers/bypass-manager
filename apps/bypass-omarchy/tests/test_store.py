"""Тесты атомарного хранилища: запись, чтение, бэкап битого JSON, rev."""

from __future__ import annotations

import stat

import pytest
from omavpn_core import store


def _mode(path) -> int:
    return stat.S_IMODE(path.stat().st_mode)


def test_atomic_write_creates_private_file_and_dir(tmp_path):
    target = tmp_path / "conf" / "secret.json"

    store.atomic_write(target, "hello")

    assert target.read_text(encoding="utf-8") == "hello"
    assert _mode(target) == 0o600
    assert _mode(target.parent) == 0o700
    # Временных файлов рядом не осталось.
    assert not list(target.parent.glob(f".{target.name}.*.tmp"))


def test_atomic_write_overwrites_without_tmp_leftovers(tmp_path):
    target = tmp_path / "state.json"
    store.atomic_write(target, "one")
    store.atomic_write(target, "two")

    assert target.read_text(encoding="utf-8") == "two"
    assert not list(tmp_path.glob(".state.json.*.tmp"))


def test_load_corrupt_json_makes_backup_and_returns_default(tmp_path):
    target = tmp_path / "settings.json"
    target.write_text("{это не json", encoding="utf-8")

    result = store.load_json(target, default={"safe": True})

    assert result.ok is False
    assert result.data == {"safe": True}
    assert result.backup is not None
    assert result.backup.exists()
    assert result.backup.read_text(encoding="utf-8") == "{это не json"
    assert "битый JSON" in result.error
    # Оригинал не перезаписан и не удалён.
    assert target.read_text(encoding="utf-8") == "{это не json"


def test_corrupt_json_is_backed_up_once(tmp_path):
    target = tmp_path / "state.json"
    target.write_text("[]", encoding="utf-8")  # валидный JSON, но не объект — не битый
    target.write_text("{oops", encoding="utf-8")

    first = store.load_json(target)
    second = store.load_json(target)

    assert first.ok is False and first.backup is not None
    assert second.ok is False
    assert second.backup is None  # копия с теми же байтами уже есть
    assert len(list(tmp_path.glob("state.json.bak-*"))) == 1


def test_load_missing_file_is_not_an_error(tmp_path):
    result = store.load_json(tmp_path / "absent.json", default={"x": 1})

    assert result.ok is True
    assert result.missing is True
    assert result.data == {"x": 1}
    assert result.backup is None


def test_save_load_roundtrip_keeps_unicode(tmp_path):
    target = tmp_path / "state.json"
    payload = {"text": "проверка", "nested": {"n": 1}, "list": [1, "два"]}

    store.save_json(target, payload)
    loaded = store.load_json(target)

    assert loaded.ok is True
    assert loaded.data == payload
    raw = target.read_text(encoding="utf-8")
    assert "проверка" in raw  # ensure_ascii=False
    assert raw.endswith("\n")
    assert _mode(target) == 0o600


def test_bump_rev_increments_and_tolerates_garbage():
    state = {"rev": 4}
    assert store.bump_rev(state) == 5
    assert state["rev"] == 5

    assert store.bump_rev({"rev": "abc"}) == 1
    assert store.bump_rev({}) == 1
    assert store.bump_rev({"rev": -3}) == 1


def test_save_json_rejects_unserializable(tmp_path):
    target = tmp_path / "bad.json"
    with pytest.raises(TypeError):
        store.save_json(target, {"x": {1, 2}})
    assert not target.exists()


def test_load_utf16_file_is_corrupt_not_exception(tmp_path):
    target = tmp_path / "settings.json"
    raw = '{"mtu": 1400}'.encode("utf-16")
    target.write_bytes(raw)

    result = store.load_json(target, default={"safe": True})

    assert result.ok is False
    assert result.data == {"safe": True}
    assert result.backup is not None and result.backup.exists()
    assert result.backup.read_bytes() == raw
    assert "UTF-8" in result.error
    assert target.read_bytes() == raw


def test_store_delegates_to_core_identity():
    """Делегирование (хвост D-048/5E): omarchy store реэкспортирует API ядра
    (``bypass_manager.platforms.store``) — идентичность каждой публичной
    функции и класса ``JsonLoad`` (реэкспорт, не копия). Дрейф-пин: если
    реэкспорт сломается, потребители (config/history/state/transfer/migrate)
    получат чужой объект."""
    from bypass_manager.platforms import store as core_store

    for name in store.__all__:
        assert getattr(store, name) is getattr(core_store, name), name
