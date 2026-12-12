"""Ядерный примитив распаковки (``platforms/archives.py``): безопасность и
выборка.

Хвост D-014/§5.4 (фаза 5, реализация 6G). Семантика повторяет вендоренную
логику, примитив замещает (omavpn ``updater._safe_members_zip`` /
``_safe_extract_tar`` — zip-slip + спецфайлы + ``data_filter``; tray
``xray._download_core`` — выборка members по leaf-имени). Проверки:
распаковка всего архива и выборки, zip-slip/tar-traversal, отказ спецфайлов
tar, битый архив → ``ArchiveError`` (честный отказ без полуправого файла).
"""

from __future__ import annotations

import io
import os
import tarfile
import zipfile

import pytest

from bypass_manager.platforms import archives
from bypass_manager.platforms.archives import ArchiveError

SEP = os.sep


def _rel(path) -> str:
    return str(path)


def _make_zip(path, members: dict[str, bytes]) -> None:
    with zipfile.ZipFile(path, "w") as bundle:
        for name, data in members.items():
            bundle.writestr(name, data)


def _make_tar_gz(path, files: dict[str, bytes],
                 symlink: tuple[str, str] | None = None) -> None:
    with tarfile.open(path, "w:gz") as tar:
        for name, data in files.items():
            info = tarfile.TarInfo(name=name)
            info.size = len(data)
            tar.addfile(info, io.BytesIO(data))
        if symlink is not None:
            link = tarfile.TarInfo(name=symlink[0])
            link.type = tarfile.SYMTYPE
            link.linkname = symlink[1]
            tar.addfile(link)


def test_zip_extract_all_members_preserves_paths(tmp_path) -> None:
    archive = tmp_path / "bundle.zip"
    _make_zip(archive, {"a.txt": b"aaa", "cfg/b.txt": b"bbb"})
    dest = tmp_path / "out"

    placed = archives.extract(archive, dest)

    assert sorted(_rel(p.relative_to(dest)) for p in placed) == \
        sorted(["a.txt", f"cfg{SEP}b.txt"])
    assert (dest / "a.txt").read_bytes() == b"aaa"
    assert (dest / "cfg" / "b.txt").read_bytes() == b"bbb"


def test_zip_extract_selected_by_leaf_nested_path(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {
        "config/xray.exe": b"exe",
        "config/geoip.dat": b"geo",
        "README.md": b"readme",
    })
    dest = tmp_path / "stage"

    placed = archives.extract(archive, dest,
                              members=["xray.exe", "geoip.dat"])

    # Выборка по leaf: вложенные пути сохранены, README не распакован.
    assert sorted(p.name for p in placed) == ["geoip.dat", "xray.exe"]
    assert (dest / "config" / "xray.exe").read_bytes() == b"exe"
    assert not (dest / "README.md").exists()


def test_zip_selected_missing_member_raises(tmp_path) -> None:
    archive = tmp_path / "core.zip"
    _make_zip(archive, {"xray.exe": b"exe"})
    dest = tmp_path / "stage"

    with pytest.raises(ArchiveError, match="нет файлов"):
        archives.extract(archive, dest, members=["xray.exe", "geosite.dat"])


def test_zip_slip_member_rejected(tmp_path) -> None:
    archive = tmp_path / "evil.zip"
    _make_zip(archive, {"../../evil.txt": b"pwn", "ok.txt": b"ok"})
    dest = tmp_path / "out"

    with pytest.raises(ArchiveError, match="небезопасный путь"):
        archives.extract(archive, dest)
    # Ничего не записано за пределы dest.
    assert not (tmp_path / "evil.txt").exists()


def test_tar_gz_extract_all_members(tmp_path) -> None:
    archive = tmp_path / "bundle.tar.gz"
    _make_tar_gz(archive, {"bin/app": b"app", "share/data": b"data"})
    dest = tmp_path / "out"

    placed = archives.extract(archive, dest)

    assert sorted(_rel(p.relative_to(dest)) for p in placed) == \
        sorted([f"bin{SEP}app", f"share{SEP}data"])
    assert (dest / "bin" / "app").read_bytes() == b"app"


def test_tar_gz_extract_selected_by_leaf(tmp_path) -> None:
    archive = tmp_path / "core.tar.gz"
    _make_tar_gz(archive, {
        "pkg/sing-box": b"bin",
        "pkg/geoip.dat": b"geo",
        "pkg/extra": b"x",
    })
    dest = tmp_path / "stage"

    placed = archives.extract(archive, dest, members=["sing-box"])

    assert [p.name for p in placed] == ["sing-box"]
    assert (dest / "pkg" / "sing-box").read_bytes() == b"bin"
    assert not (dest / "pkg" / "extra").exists()


def test_tar_symlink_member_rejected(tmp_path) -> None:
    archive = tmp_path / "evil.tar.gz"
    _make_tar_gz(archive, {"ok.txt": b"ok"}, symlink=("link", "/etc/passwd"))
    dest = tmp_path / "out"

    with pytest.raises(ArchiveError, match="спецфайл"):
        archives.extract(archive, dest)


def test_tar_path_traversal_rejected(tmp_path) -> None:
    archive = tmp_path / "evil.tar.gz"
    _make_tar_gz(archive, {"../../evil.txt": b"pwn"})
    dest = tmp_path / "out"

    with pytest.raises(ArchiveError, match="небезопасный путь"):
        archives.extract(archive, dest)
    assert not (tmp_path / "evil.txt").exists()


def test_corrupt_zip_raises_archive_error(tmp_path) -> None:
    archive = tmp_path / "broken.zip"
    archive.write_bytes(b"eto ne zip-arkhiv vpolne")
    dest = tmp_path / "out"

    with pytest.raises(ArchiveError, match="не удалось распаковать"):
        archives.extract(archive, dest)


def test_corrupt_tar_raises_archive_error(tmp_path) -> None:
    archive = tmp_path / "broken.tar.gz"
    archive.write_bytes(b"eto ne tar-arkhiv vpolne")
    dest = tmp_path / "out"

    with pytest.raises(ArchiveError, match="не удалось распаковать"):
        archives.extract(archive, dest)


def test_dest_created_when_missing(tmp_path) -> None:
    archive = tmp_path / "bundle.zip"
    _make_zip(archive, {"a.txt": b"a"})
    dest = tmp_path / "deep" / "nested" / "out"

    archives.extract(archive, dest)

    assert (dest / "a.txt").read_bytes() == b"a"


def test_extract_format_forces_zip_on_tar_name(tmp_path) -> None:
    # Настоящий zip с именем «.tar.gz»: определение по расширению ушло бы
    # в tar; format="zip" принудительно задаёт zip-ветку (ненадёжные имена
    # артефактов — омальшн именует скачанное по suffix URL).
    archive = tmp_path / "misnamed.tar.gz"
    _make_zip(archive, {"a.txt": b"a"})

    placed = archives.extract(archive, tmp_path / "out", format="zip")

    assert (tmp_path / "out" / "a.txt").read_bytes() == b"a"
    assert placed


def test_extract_format_forces_tar_on_zip_name(tmp_path) -> None:
    archive = tmp_path / "misnamed.zip"
    _make_tar_gz(archive, {"a.txt": b"a"})

    placed = archives.extract(archive, tmp_path / "out", format="tar")

    assert (tmp_path / "out" / "a.txt").read_bytes() == b"a"
    assert placed


def test_extract_unknown_format_raises_value_error(tmp_path) -> None:
    archive = tmp_path / "bundle.zip"
    _make_zip(archive, {"a.txt": b"a"})

    with pytest.raises(ValueError, match="неизвестный формат"):
        archives.extract(archive, tmp_path / "out", format="rar")
