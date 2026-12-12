"""Установка комплекта из архива: распаковка → размер → атомарное
переключение — платформенный хелпер (хвост D-014/§5.4, фаза 5, 6G.2).

Связывает примитивы ``archives`` (безопасная распаковка) и ``setpublish``
(атомарная замена с бэкапом/откатом) в один поток для компонентов, где
комплект — несколько файлов в одном каталоге (tray xray: ``xray.exe`` +
``geoip.dat`` + ``geosite.dat`` → ``bin``).

Загрузка архива — забота вызывающего (механики разные: tray — ядровой
``ComponentInstaller`` через ``manager.fetch_verified_asset``, омальшн —
свой downloader; хелпер принимает уже скачанный файл). Переключение
«симлинк на версионированный каталог» (omavpn sing-box) — не уровень
каталога-файлов, а предметная логика приложения: омальшн composит
``setpublish.swap_staged`` напрямую.

Поток (нейтрально к вендоренному tray ``xray._download_core`` после
загрузки): безопасная распаковка выбранных members во временный staging
(в каталоге-родителе цели — атомарный rename внутри одной ФС), проверка
минимального размера каждого файла, атомарная замена комплекта в ``target``
(``setpublish.replace_set``: бэкап старого, откат набора при сбое). Любая
неудача — ``False`` (рабочий комплект цел, staging убран): битый архив,
небезопасный путь, спецфайл, отсутствующий member, файл меньше порога.
"""

from __future__ import annotations

import os
import shutil
from collections.abc import Mapping, Sequence
from pathlib import Path

from . import archives, setpublish
from .archives import ArchiveError


def install_archive_set(
    archive: str | os.PathLike[str],
    target: str | os.PathLike[str],
    *,
    members: Sequence[str],
    names: Mapping[str, str] | None = None,
    min_file_bytes: int = 0,
    backup_prefix: str = ".bak-",
) -> bool:
    """Распаковать комплект из ``archive`` и атомарно поставить в ``target``.

    ``members`` — leaf-имена файлов для распаковки (как ``archives.extract``);
    ``names`` — отображение leaf → имя файла цели в ``target`` (``None`` — имя
    цели равно leaf); ``min_file_bytes`` — минимальный размер каждого файла
    (``0`` — проверка отключена; файл меньше или равен порогу — отказ);
    ``backup_prefix`` — префикс бэкапа заменяемых файлов (``setpublish``).

    Возвращает ``True`` при успехе, ``False`` при любой неудаче (битый
    архив/небезопасный путь/спецфайл/отсутствующий member/малый файл/ошибка
    ФС) — рабочий комплект в ``target`` остаётся целым, временный staging
    убирается. Распаковку и замену ведёт во временном каталоге-родителя цели
    (атомарный ``os.replace`` внутри одной ФС).
    """
    archive_path = Path(archive)
    target_path = Path(target)
    target_path.mkdir(parents=True, exist_ok=True)
    staging = target_path.parent / \
        f".archive-staging-{archive_path.stem}-{os.getpid()}"
    try:
        placed = archives.extract(archive_path, staging, members=members)
        if min_file_bytes:
            for path in placed:
                if path.stat().st_size <= min_file_bytes:
                    return False
        staged = {path.name: path for path in placed}
        resolved = {
            leaf: (names[leaf] if names is not None and leaf in names
                   else leaf)
            for leaf in staged
        }
        return setpublish.replace_set(
            staged, target_path, resolved, backup_prefix=backup_prefix)
    except (ArchiveError, OSError):
        return False
    finally:
        shutil.rmtree(staging, ignore_errors=True)
