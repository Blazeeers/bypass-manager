"""Ядерный store (``platforms/store.py``): запись, чтение, бэкап битого JSON, rev.

Порт ``apps/bypass-omarchy/tests/test_store.py`` (логика побайтово идентична —
хвост D-048/5E, решение владельца 12.12.2026 «строить ядерный store +
делегировать»). Проверки POSIX-прав (0600/0700) под ``POSIX``-гардом: на
Windows ``chmod`` — no-op (store деградирует честно), поэтому права пинятся
только на POSIX (прецедент: ``test_platforms_common.py`` —
``test_secrets_file_mode_0600``). omarchy ``test_store.py`` проверяет ту же
поведёнку через делегирование (re-export) + identity-пин делегирования.
"""

from __future__ import annotations

import os
import stat

import pytest

from bypass_manager.platforms import store

POSIX = os.name != "nt"


def _mode(path) -> int:
    return stat.S_IMODE(path.stat().st_mode)


def test_atomic_write_creates_file_and_no_tmp_leftovers(tmp_path) -> None:
    target = tmp_path / "conf" / "secret.json"

    store.atomic_write(target, "hello")

    assert target.read_text(encoding="utf-8") == "hello"
    # Временных файлов рядом не осталось.
    assert not list(target.parent.glob(f".{target.name}.*.tmp"))
    if POSIX:
        # Права 0600/каталог 0700 — POSIX (на Windows chmod no-op).
        assert _mode(target) == 0o600
        assert _mode(target.parent) == 0o700


def test_atomic_write_overwrites_without_tmp_leftovers(tmp_path) -> None:
    target = tmp_path / "state.json"
    store.atomic_write(target, "one")
    store.atomic_write(target, "two")

    assert target.read_text(encoding="utf-8") == "two"
    assert not list(tmp_path.glob(".state.json.*.tmp"))


def test_load_corrupt_json_makes_backup_and_returns_default(tmp_path) -> None:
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


def test_corrupt_json_is_backed_up_once(tmp_path) -> None:
    target = tmp_path / "state.json"
    target.write_text("[]", encoding="utf-8")  # валидный JSON, но не объект — не битый
    target.write_text("{oops", encoding="utf-8")

    first = store.load_json(target)
    second = store.load_json(target)

    assert first.ok is False and first.backup is not None
    assert second.ok is False
    assert second.backup is None  # копия с теми же байтами уже есть
    assert len(list(tmp_path.glob("state.json.bak-*"))) == 1


def test_load_missing_file_is_not_an_error(tmp_path) -> None:
    result = store.load_json(tmp_path / "absent.json", default={"x": 1})

    assert result.ok is True
    assert result.missing is True
    assert result.data == {"x": 1}
    assert result.backup is None


def test_save_load_roundtrip_keeps_unicode(tmp_path) -> None:
    target = tmp_path / "state.json"
    payload = {"text": "проверка", "nested": {"n": 1}, "list": [1, "два"]}

    store.save_json(target, payload)
    loaded = store.load_json(target)

    assert loaded.ok is True
    assert loaded.data == payload
    raw = target.read_text(encoding="utf-8")
    assert "проверка" in raw  # ensure_ascii=False
    assert raw.endswith("\n")
    if POSIX:
        assert _mode(target) == 0o600


def test_bump_rev_increments_and_tolerates_garbage() -> None:
    state = {"rev": 4}
    assert store.bump_rev(state) == 5
    assert state["rev"] == 5

    assert store.bump_rev({"rev": "abc"}) == 1
    assert store.bump_rev({}) == 1
    assert store.bump_rev({"rev": -3}) == 1


def test_save_json_rejects_unserializable(tmp_path) -> None:
    target = tmp_path / "bad.json"
    with pytest.raises(TypeError):
        store.save_json(target, {"x": {1, 2}})
    assert not target.exists()


def test_load_utf16_file_is_corrupt_not_exception(tmp_path) -> None:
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


def test_file_lock_context_no_error(tmp_path) -> None:
    # Контекст работает без ошибки на всех ОС: POSIX — с захватом лока,
    # Windows (fcntl no-op) — вырожденно, но вызывающий код жив.
    target = tmp_path / "state.json"
    target.write_text("{}", encoding="utf-8")
    with store.file_lock(target):
        pass
    if POSIX:
        assert (tmp_path / "state.json.lock").exists()


@pytest.mark.skipif(not POSIX, reason="flock — POSIX")
def test_file_lock_holds_exclusive_lock(tmp_path) -> None:
    # Эксклюзивность: пока лок захвачен, второй неблокирующий flock на тот
    # же файл отклонён (EWOULDBLOCK); после выхода из контекста — проходит.
    # Ловит мутацию «fcntl-лок отключён» (лок-файл не создаётся / не flock).
    import fcntl

    target = tmp_path / "state.json"
    target.write_text("{}", encoding="utf-8")
    lock_path = target.with_name(target.name + ".lock")
    with store.file_lock(target):
        assert lock_path.exists()
        fd = os.open(lock_path, os.O_RDWR)
        try:
            with pytest.raises(OSError):
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        finally:
            os.close(fd)
    fd = os.open(lock_path, os.O_RDWR)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)  # не бросает
        fcntl.flock(fd, fcntl.LOCK_UN)
    finally:
        os.close(fd)
