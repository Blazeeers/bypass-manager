"""Ядерный примитив атомарной замены (``platforms/setpublish.py``): бэкап и
откат.

Хвост D-014/§5.4 (фаза 5, реализация 6G.1b). Семантика повторяет вендоренную
логику, примитив замещает (omavpn ``updater._swap_staged`` — одна цель +
откат; tray ``xray._replace_set`` — комплект + откат набора). Проверки:
атомарная замена с очисткой бэкапа, работа с симлинком, откат при сбое
(естественный — отсутствующий отложенный файл), комплект с частично новыми
файлами.
"""

from __future__ import annotations

import os

import pytest

from bypass_manager.platforms import setpublish


def test_swap_staged_replaces_and_cleans_backup(tmp_path) -> None:
    target = tmp_path / "bin"
    target.write_text("old")
    staged = tmp_path / "stage"
    staged.write_text("new")

    setpublish.swap_staged(staged, target, backup_prefix=".bak-")

    assert target.read_text() == "new"
    assert not staged.exists()  # потреблён (переименован в цель)
    assert not list(tmp_path.glob(".bak-*"))  # бэкап удалён


def test_swap_staged_missing_target_just_places(tmp_path) -> None:
    target = tmp_path / "bin"  # не существует
    staged = tmp_path / "stage"
    staged.write_text("new")

    setpublish.swap_staged(staged, target, backup_prefix=".bak-")

    assert target.read_text() == "new"
    assert not list(tmp_path.glob(".bak-*"))


def test_swap_staged_rollback_on_missing_staged(tmp_path) -> None:
    target = tmp_path / "bin"
    target.write_text("old")
    missing = tmp_path / "nonexistent-staged"  # не создан → сбой replace

    with pytest.raises(OSError):
        setpublish.swap_staged(missing, target, backup_prefix=".bak-")

    # Откат: прежняя версия возвращена на цель, бэкап-сосед не остался.
    assert target.read_text() == "old"
    assert not list(tmp_path.glob(".bak-*"))


def test_swap_staged_with_symlink(tmp_path) -> None:
    # staged — симлинк (кейс omavpn _restore_link): os.replace переносит сам
    # симлинк, не его цель.
    real = tmp_path / "real"
    real.mkdir()
    staged_link = tmp_path / "stage-link"
    os.symlink(str(real), str(staged_link))
    target = tmp_path / "current"

    setpublish.swap_staged(staged_link, target, backup_prefix=".bak-")

    assert target.is_symlink()
    link = os.readlink(str(target))
    if link.startswith("\\\\?\\"):
        # Windows: readlink возвращает extended-length путь с \\?\ префиксом.
        link = link[4:]
    assert link == str(real)
    assert not list(tmp_path.glob(".bak-*"))


def test_replace_set_success_cleans_backups(tmp_path) -> None:
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_c = tmp_path / "stage-c"  # c.dat раньше не было
    staged_c.write_text("new-c")

    result = setpublish.replace_set(
        {"a": staged_a, "c": staged_c}, target,
        {"a": "a.exe", "c": "c.dat"})

    assert result is True
    assert (target / "a.exe").read_text() == "new-a"
    assert (target / "c.dat").read_text() == "new-c"
    # Вендоренная схема tray: бэкапы <имя>.bak-<pid> удалены после успеха.
    assert not list(target.glob("*.bak-*"))


def test_replace_set_rollback_on_missing_part(tmp_path) -> None:
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    (target / "b.dat").write_text("old-b")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_b = tmp_path / "stage-b-missing"  # не создан → сбой в середине

    result = setpublish.replace_set(
        {"a": staged_a, "b": staged_b}, target,
        {"a": "a.exe", "b": "b.dat"})

    assert result is False
    # Откат набора: прежний рабочий комплект цел.
    assert (target / "a.exe").read_text() == "old-a"
    assert (target / "b.dat").read_text() == "old-b"
    # Откат потребил бэкапы <имя>.bak-<pid>.
    assert not list(target.glob("*.bak-*"))


# --- issue #3, пункт 5: прерывание процесса и восстановление -------------
# replace_set не атомарна на уровне процесса: убийство между бэкапом и
# заменой оставляет рабочий комплект в .bak-<pid>. Следующий вызов
# восстанавливает прежний комплект из осиротевших бэкапов.


def test_recover_orphaned_backups_restores_previous_set(tmp_path) -> None:
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe.bak-111").write_text("old-a")
    (target / "b.dat.bak-222").write_text("old-b")

    setpublish._recover_orphaned_backups(target)

    assert (target / "a.exe").read_text() == "old-a"
    assert (target / "b.dat").read_text() == "old-b"
    assert not list(target.glob("*.bak-*"))


def test_recover_orphaned_backups_ignores_foreign_suffixes(tmp_path) -> None:
    # Чужие *.bak-* (например, штамп времени store) не трогаем: восстанавливаем
    # только .bak-<число> — схему replace_set.
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe.bak-20261212-223222").write_text("store-backup")

    setpublish._recover_orphaned_backups(target)

    assert (target / "a.exe.bak-20261212-223222").is_file()
    assert not (target / "a.exe").exists()


def _interrupt_after(monkeypatch, setpublish, threshold: int):
    """Подменить os.replace так, чтобы он поднял KeyboardInterrupt на
    threshold-м вызове (имитация убийства процесса: обработчик OSError не
    выполнится). Возвращает (real_replace, calls)."""
    real_replace = os.replace
    calls = {"n": 0}

    def interrupting(src, dst, *args, **kwargs):
        calls["n"] += 1
        if calls["n"] > threshold:
            raise KeyboardInterrupt("process interrupted")
        return real_replace(src, dst, *args, **kwargs)

    monkeypatch.setattr(setpublish.os, "replace", interrupting)
    return real_replace


def test_recover_after_interrupt_after_backup(tmp_path, monkeypatch) -> None:
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    (target / "b.dat").write_text("old-b")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_b = tmp_path / "stage-b"
    staged_b.write_text("new-b")

    real_replace = _interrupt_after(monkeypatch, setpublish, 2)
    with pytest.raises(KeyboardInterrupt):
        setpublish.replace_set({"a": staged_a, "b": staged_b}, target,
                               {"a": "a.exe", "b": "b.dat"})
    monkeypatch.setattr(setpublish.os, "replace", real_replace)

    # Прервано после бэкапа: целевых путей нет, старые файлы в бэкапах.
    assert not (target / "a.exe").exists()
    assert not (target / "b.dat").exists()
    assert len(list(target.glob("*.bak-*"))) == 2

    setpublish._recover_orphaned_backups(target)
    assert (target / "a.exe").read_text() == "old-a"
    assert (target / "b.dat").read_text() == "old-b"
    assert not list(target.glob("*.bak-*"))


def test_recover_after_interrupt_after_first_replace(
        tmp_path, monkeypatch) -> None:
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    (target / "b.dat").write_text("old-b")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_b = tmp_path / "stage-b"
    staged_b.write_text("new-b")

    real_replace = _interrupt_after(monkeypatch, setpublish, 3)
    with pytest.raises(KeyboardInterrupt):
        setpublish.replace_set({"a": staged_a, "b": staged_b}, target,
                               {"a": "a.exe", "b": "b.dat"})
    monkeypatch.setattr(setpublish.os, "replace", real_replace)

    # Прервано после первой замены: a.exe новый, b.dat отсутствует,
    # оба старых файла в бэкапах.
    assert (target / "a.exe").read_text() == "new-a"
    assert not (target / "b.dat").exists()
    assert len(list(target.glob("*.bak-*"))) == 2

    setpublish._recover_orphaned_backups(target)
    assert (target / "a.exe").read_text() == "old-a"
    assert (target / "b.dat").read_text() == "old-b"
    assert not list(target.glob("*.bak-*"))


def test_replace_set_next_call_recovers_interrupted(
        tmp_path, monkeypatch) -> None:
    # Следующий вызов replace_set восстанавливает прерванную операцию на
    # входе и доводит новую до конца (осиротевших бэкапов не остаётся).
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    (target / "b.dat").write_text("old-b")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_b = tmp_path / "stage-b"
    staged_b.write_text("new-b")

    real_replace = _interrupt_after(monkeypatch, setpublish, 2)
    with pytest.raises(KeyboardInterrupt):
        setpublish.replace_set({"a": staged_a, "b": staged_b}, target,
                               {"a": "a.exe", "b": "b.dat"})
    monkeypatch.setattr(setpublish.os, "replace", real_replace)

    result = setpublish.replace_set({"a": staged_a, "b": staged_b}, target,
                                    {"a": "a.exe", "b": "b.dat"})
    assert result is True
    assert (target / "a.exe").read_text() == "new-a"
    assert (target / "b.dat").read_text() == "new-b"
    assert not list(target.glob("*.bak-*"))


# --- аудит c2dbaa8, F01: восстановление возвращает ИСХОДНОЕ МНОЖЕСТВО ------
# Прерывание между установкой нового файла и заменой старого не должно
# оставлять файл новой версии рядом со старой версией: новые файлы (без
# бэкапа) удаляются, заменённые возвращаются из бэкапов.


def test_f01_recover_deletes_new_file_left_by_interrupt(
        tmp_path, monkeypatch) -> None:
    # Комплект: a.exe (был) + c.dat (НОВОГО файла раньше не было). Прерывание
    # после установки a.exe (c.dat ещё не поставлен). Восстановление: a.exe —
    # старая версия из бэкапа, c.dat отсутствует (исходное множество).
    target = tmp_path / "bin"
    target.mkdir()
    (target / "a.exe").write_text("old-a")
    staged_a = tmp_path / "stage-a"
    staged_a.write_text("new-a")
    staged_c = tmp_path / "stage-c"
    staged_c.write_text("new-c")

    real_replace = _interrupt_after(monkeypatch, setpublish, 2)
    with pytest.raises(KeyboardInterrupt):
        setpublish.replace_set({"a": staged_a, "c": staged_c}, target,
                               {"a": "a.exe", "c": "c.dat"})
    monkeypatch.setattr(setpublish.os, "replace", real_replace)

    # Прервано после установки a.exe: a.exe новый, c.dat не поставлен.
    assert (target / "a.exe").read_text() == "new-a"
    assert not (target / "c.dat").exists()

    setpublish._recover_orphaned_backups(target)
    # Исходное множество: a.exe — старая версия, c.dat отсутствует.
    assert (target / "a.exe").read_text() == "old-a"
    assert not (target / "c.dat").exists()
    assert not list(target.glob("*.bak-*"))


def test_f01_recover_removes_placed_new_file(tmp_path) -> None:
    # Новый файл уже УСТАНОВЛЕН (c.dat новой версии на месте), а операция
    # прервана до записи фазы placed. Восстановление по журналу удаляет
    # новый файл (бэкапа у него не было) и возвращает заменённый.
    import json

    target = tmp_path / "bin"
    target.mkdir()
    # Сценарий прерывания: a.exe забэкаплен (old-a), на его место поставлен
    # new-a; c.dat (нового файла) тоже поставлен. Операция прервана.
    (target / "a.exe").write_text("new-a")
    backup = target / "a.exe.bak-999"
    backup.write_text("old-a")
    (target / "c.dat").write_text("new-c")  # новый файл уже поставлен
    journal = {
        "phase": "backed_up",
        "backups": [
            {"target": str(target / "a.exe"), "original": str(target / "a.exe"),
             "backup": str(backup)},
            {"target": str(target / "c.dat")},  # новый файл — без бэкапа
        ],
    }
    (target / setpublish._JOURNAL_NAME).write_text(
        json.dumps(journal), encoding="utf-8")

    setpublish._recover_journal(target)

    # Исходное множество восстановлено: a.exe — старая версия, c.dat удалён.
    assert (target / "a.exe").read_text() == "old-a"
    assert not (target / "c.dat").exists()
    assert not backup.exists()
    assert not (target / setpublish._JOURNAL_NAME).exists()


def test_f01_journal_kept_when_recovery_incomplete(tmp_path) -> None:
    # Незавершённое восстановление (бэкап потерян, оригинала нет) — журнал
    # сохраняется для повтора следующим вызовом.
    import json

    target = tmp_path / "bin"
    target.mkdir()
    missing_backup = target / "a.exe.bak-999"  # бэкап НЕ создан (потерян)
    journal = {
        "phase": "backed_up",
        "backups": [
            {"target": str(target / "a.exe"), "original": str(target / "a.exe"),
             "backup": str(missing_backup)},
        ],
    }
    (target / setpublish._JOURNAL_NAME).write_text(
        json.dumps(journal), encoding="utf-8")

    setpublish._recover_journal(target)

    # Восстановление неполное → журнал сохранён.
    assert (target / setpublish._JOURNAL_NAME).exists()
