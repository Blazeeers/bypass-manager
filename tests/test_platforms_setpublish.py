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
