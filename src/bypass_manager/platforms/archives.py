"""Безопасная распаковка архивов компонентов (zip/tar.gz) — примитив.

Хвост D-014/§5.4 (фаза 5, реализация 6G): ядровой загрузчик ставит ОДИН
ассет (``ComponentInstaller``); распаковка архивов (xray zip, sing-box
tar.gz) и переключение комплекта — забота платформенных адаптеров. Этот
модуль — примитив распаковки; переключение комплекта — ``setpublish``
(отдельный подшаг 6G.1b).

Безопасность (критично — архив из внешнего релиза может быть подменён):
* **zip-slip / tar-traversal**: путь каждого member резолвится и обязан
  лежать внутри ``dest`` (иначе ``../`` уводит запись за каталог) —
  источник: omavpn ``updater._safe_members_zip`` / ``_safe_extract_tar``;
* **спецфайлы tar** (symlink/hardlink/char/block/fifo) отклоняются целиком:
  симлинк внутри архива может указывать наружу, а запись через него прошла
  бы уже после проверки пути — источник: omavpn ``_safe_extract_tar``;
* ``data_filter`` (Python 3.11.4+) для tar-распаковки всего архива — чистит
  права/владельцев/пути; на старых Python откат к ручной проверке (спецфайлы
  уже отклонены, пути —``_safe_target``);
* честная ошибка (:class:`ArchiveError`) — битый архив/небезопасный путь/
  отсутствующий выбранный файл не оставляет полуправого файла (распаковка
  в staging-каталог, который вызывающий заменяет атомарно).

Формат — по расширению (``.zip`` / ``.tar.gz`` / ``.tgz`` / ``.tar``) либо
явно через ``format`` (``"zip"``/``"tar"``) — для артефактов с ненадёжным
именем (омальшн именует скачанное по suffix URL: «zapret2-v1.0.8.tar.gz»
становится «zapret.gz»; вызывающий сниффит магическими байтами и передаёт
формат явно). Имена файлов манифестные (``Xray-windows-64.zip``,
``sing-box-…-linux-amd64.tar.gz``). Выборка ``members`` — по leaf-имени
(путь в архиве может быть вложенным, ``config/xray.exe``); распакованные
файлы кладутся с сохранением относительного пути member'а, вызывающий
раскладывает их в комплект сам.
"""

from __future__ import annotations

import tarfile
import zipfile
from collections.abc import Sequence
from pathlib import Path


class ArchiveError(Exception):
    """Распаковка невозможна: битый архив, небезопасный путь, спецфайл."""


def _is_tar(name: str) -> bool:
    lower = name.lower()
    return lower.endswith(".tar.gz") or lower.endswith(".tgz") \
        or lower.endswith(".tar")


def _safe_target(dest: Path, member_path: str) -> Path:
    """Целевой путь member внутри ``dest``; выход за каталог — ArchiveError.

    Защита от zip-slip/tar-traversal: резолвим ``dest/member`` и требуем,
    чтобы он лежал в ``dest`` (или совпадал с ним).
    """
    root = dest.resolve()
    target = (dest / member_path).resolve()
    if root not in target.parents and target != root:
        raise ArchiveError(f"небезопасный путь в архиве: {member_path}")
    return target


def _copy_stream(src, dst, chunk: int = 1024 * 256) -> None:
    while True:
        block = src.read(chunk)
        if not block:
            break
        dst.write(block)


def _missing(wanted: dict[str, str], found: set[str]) -> list[str]:
    return [orig for low, orig in wanted.items() if low not in found]


def _extract_zip(archive: Path, dest: Path,
                 members: Sequence[str] | None) -> list[Path]:
    """Распаковка zip. Валидация пути каждого member (zip-slip) до записи;
    ``members=None`` — весь архив (``extractall``), иначе выборка по leaf."""
    wanted = {name.lower(): name for name in members} if members is not None \
        else None
    with zipfile.ZipFile(archive) as bundle:
        infos = bundle.infolist()
        for info in infos:
            _safe_target(dest, info.filename)
        if wanted is None:
            bundle.extractall(dest)
            return [dest / info.filename for info in infos
                    if not info.is_dir()]
        selected: dict[str, zipfile.ZipInfo] = {}
        for info in infos:
            if info.is_dir():
                continue
            leaf = info.filename.rsplit("/", 1)[-1].lower()
            if leaf in wanted and leaf not in selected:
                selected[leaf] = info
        missing = _missing(wanted, set(selected))
        if missing:
            raise ArchiveError(f"в архиве нет файлов: {', '.join(missing)}")
        placed: list[Path] = []
        for info in selected.values():
            target = dest / info.filename
            target.parent.mkdir(parents=True, exist_ok=True)
            with bundle.open(info) as src, open(target, "wb") as dst:
                _copy_stream(src, dst)
            placed.append(target)
        return placed


def _extract_tar(archive: Path, dest: Path,
                 members: Sequence[str] | None) -> list[Path]:
    """Распаковка tar.gz. Спецфайлы отклонены + пути проверены по всем
    members; ``members=None`` — весь архив (``extractall``+``data_filter``),
    иначе выборка по leaf."""
    wanted = {name.lower(): name for name in members} if members is not None \
        else None
    with tarfile.open(archive) as tar:
        all_members = tar.getmembers()
        for member in all_members:
            if member.issym() or member.islnk() or member.ischr() \
                    or member.isblk() or member.isfifo():
                raise ArchiveError(f"спецфайл в архиве: {member.name}")
            _safe_target(dest, member.name)
        if wanted is None:
            if hasattr(tarfile, "data_filter"):
                tar.extractall(dest, filter="data")
            else:
                tar.extractall(dest)
            return [dest / member.name for member in all_members
                    if not member.isdir()]
        selected: dict[str, tarfile.TarInfo] = {}
        for member in all_members:
            if member.isdir():
                continue
            leaf = member.name.rsplit("/", 1)[-1].lower()
            if leaf in wanted and leaf not in selected:
                selected[leaf] = member
        missing = _missing(wanted, set(selected))
        if missing:
            raise ArchiveError(f"в архиве нет файлов: {', '.join(missing)}")
        data_filter = "data" if hasattr(tarfile, "data_filter") else None
        placed: list[Path] = []
        for member in selected.values():
            if data_filter is not None:
                tar.extract(member, dest, filter=data_filter)
            else:
                tar.extract(member, dest)
            placed.append(dest / member.name)
        return placed


def extract(archive: str | Path, dest: str | Path, *,
            members: Sequence[str] | None = None,
            format: str | None = None) -> list[Path]:
    """Безопасно распаковать zip/tar.gz в ``dest``.

    ``members`` — leaf-имена файлов для выборки (``None`` — весь архив);
    имена в архиве могут быть вложенными (сравнивается leaf). Формат — по
    расширению архива; ``format`` (``"zip"``/``"tar"``) принудительно задаёт
    ветку распаковки — для артефактов с ненадёжным именем (см. модульный
    докстринг). Возвращает список распакованных путей (в ``dest``, с
    сохранением относительного пути member'а).

    Битый архив, небезопасный путь (zip-slip/traversal), спецфайл tar,
    отсутствующий выбранный файл — :class:`ArchiveError`. Распаковку следует
    вести в staging-каталог: вызывающий заменяет комплект атомарно, и при
    сбоде рабочий каталог остаётся целым.
    """
    if format is not None and format not in ("zip", "tar"):
        raise ValueError(f"неизвестный формат архива: {format!r}")
    archive_path = Path(archive)
    dest_path = Path(dest)
    dest_path.mkdir(parents=True, exist_ok=True)
    try:
        if format == "tar" \
                or (format is None and _is_tar(archive_path.name)):
            return _extract_tar(archive_path, dest_path, members)
        return _extract_zip(archive_path, dest_path, members)
    except ArchiveError:
        raise
    except (zipfile.BadZipFile, tarfile.TarError, EOFError, OSError) as exc:
        raise ArchiveError(
            f"не удалось распаковать {archive_path.name}: {exc}") from exc
