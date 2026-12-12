"""Платформенный хелпер установки комплекта из архива
(``platforms/archive_install.py``): распаковка → размер → атомарная замена.

Хвост D-014/§5.4 (фаза 5, 6G.2). Связывает ``archives`` (распаковка) и
``setpublish`` (замена) в поток для компонентов-комплектов (tray xray).
Проверки: успешная установка с очисткой staging, отказ по минимальному
размеру (рабочий комплект цел), битый архив / отсутствующий member →
``False``, отображение имён (leaf → имя цели), отсутствие остатков staging.
"""

from __future__ import annotations

import zipfile

from bypass_manager.platforms import archive_install


def _make_zip(path, members: dict[str, bytes]) -> None:
    with zipfile.ZipFile(path, "w") as bundle:
        for name, data in members.items():
            bundle.writestr(name, data)


def test_install_archive_set_success_cleans_staging(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {
        "xray.exe": b"exe-content",
        "geoip.dat": b"geo-content",
        "geosite.dat": b"site-content",
    })
    target = tmp_path / "bin"
    target.mkdir()

    result = archive_install.install_archive_set(
        archive, target,
        members=["xray.exe", "geoip.dat", "geosite.dat"])

    assert result is True
    assert (target / "xray.exe").read_bytes() == b"exe-content"
    assert (target / "geoip.dat").read_bytes() == b"geo-content"
    assert (target / "geosite.dat").read_bytes() == b"site-content"
    # Временный staging убран.
    assert not list(tmp_path.glob(".archive-staging-*"))


def test_install_archive_set_replaces_old_and_cleans_backup(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"xray.exe": b"new"})
    target = tmp_path / "bin"
    target.mkdir()
    (target / "xray.exe").write_text("old")

    result = archive_install.install_archive_set(
        archive, target, members=["xray.exe"])

    assert result is True
    assert (target / "xray.exe").read_text() == "new"
    # Бэкап старого (<имя>.bak-<pid>, схема tray) убран после успеха.
    assert not list(target.glob("*.bak-*"))


def test_install_archive_set_size_check_rejects_and_preserves_old(
        tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"xray.exe": b"x" * 100})  # 100 байт
    target = tmp_path / "bin"
    target.mkdir()
    (target / "xray.exe").write_text("old-working")

    result = archive_install.install_archive_set(
        archive, target, members=["xray.exe"], min_file_bytes=1000)

    assert result is False
    # Отказ по размеру ДО замены: рабочий комплект цел.
    assert (target / "xray.exe").read_text() == "old-working"
    assert not list(tmp_path.glob(".archive-staging-*"))


def test_install_archive_set_corrupt_archive_returns_false(tmp_path) -> None:
    archive = tmp_path / "broken.zip"
    archive.write_bytes(b"eto ne zip")
    target = tmp_path / "bin"
    target.mkdir()
    (target / "xray.exe").write_text("old")

    result = archive_install.install_archive_set(
        archive, target, members=["xray.exe"])

    assert result is False
    assert (target / "xray.exe").read_text() == "old"


def test_install_archive_set_missing_member_returns_false(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"xray.exe": b"exe"})
    target = tmp_path / "bin"
    target.mkdir()

    result = archive_install.install_archive_set(
        archive, target, members=["xray.exe", "geosite.dat"])

    assert result is False
    assert not list(tmp_path.glob(".archive-staging-*"))


def test_install_archive_set_names_mapping(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"payload.bin": b"data"})
    target = tmp_path / "bin"
    target.mkdir()

    result = archive_install.install_archive_set(
        archive, target, members=["payload.bin"],
        names={"payload.bin": "renamed.exe"})

    assert result is True
    assert (target / "renamed.exe").read_bytes() == b"data"
    assert not (target / "payload.bin").exists()


def test_install_archive_set_nested_member_path(tmp_path) -> None:
    # member вложен (config/xray.exe): распаковка сохраняет путь, замена
    # кладёт в цель по leaf-имени.
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"config/xray.exe": b"exe"})
    target = tmp_path / "bin"
    target.mkdir()

    result = archive_install.install_archive_set(
        archive, target, members=["xray.exe"])

    assert result is True
    assert (target / "xray.exe").read_bytes() == b"exe"
    assert not list(tmp_path.glob(".archive-staging-*"))
