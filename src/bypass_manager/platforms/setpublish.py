"""Атомарная замена файлов/каталогов/ссылок с бэкапом и откатом — примитив.

Хвост D-014/§5.4 (фаза 5, реализация 6G.1b): распаковав архив (``archives``),
поставить новый комплект на место старого — забота платформенных адаптеров.
Фундаментальная операция — атомарная подмена пути (:func:`os.replace` /
rename атомарны только в пределах одной ФС), с сохранением прежней версии до
успеха и откатом при сбое.

Источники (байто-поведение):
* omavpn ``updater._swap_staged`` — одна цель (файл/каталог/symlink), прежняя
  версия отдаляется в свободный сосед (:func:`_unique_sibling`), при сбое
  replace — откат;
* tray ``xray._replace_set`` — уровень комплекта: бэкап каждого старого
  файла, замена всего набора, при сбое любой замены — откат набора (прежний
  рабочий комплект цел).

Схемы бэкапов — вендоренные, по Source-приложению: ``swap_staged`` —
свободный сосед с префиксом (omavpn ``.omavpn-restore-old-*``),
``replace_set`` — ``<имя>.bak-<pid>`` рядом с целью (tray ``*.bak-*``);
имена пинятся тестами приложений (6G.3), наблюдаемое поведение
(прежняя версия сохранена, откат при сбое) — байтово то же.

Соглашения об ошибках соответствуют потребителям (минимальный дифф
делегирования): :func:`swap_staged` после отката бросает исключение (omavpn
``_restore_*`` не меняет обработку), :func:`replace_set` после отката
возвращает ``False`` (tray ``_download_core`` не меняет
``return _replace_set(...)``). При сбое рабочий комплект цел.
"""

from __future__ import annotations

import os
import shutil
import time
from collections.abc import Mapping
from pathlib import Path


def _unique_sibling(path: Path, prefix: str) -> Path:
    """Свободное имя рядом с ``path`` (та же ФС): ``prefix``+pid+ts, +n при
    занятости. Источник: omavpn ``updater._unique_sibling``."""
    n = 1
    candidate = path.parent / f"{prefix}{os.getpid()}-{int(time.time())}"
    while os.path.lexists(candidate):
        candidate = path.parent / \
            f"{prefix}{os.getpid()}-{int(time.time())}-{n}"
        n += 1
    return candidate


def _remove_path(path: Path) -> None:
    """Удалить бэкап: symlink/файл — unlink, каталог — rmtree.

    Источник: omavpn ``updater._remove_path``.
    """
    if os.path.islink(path) or os.path.isfile(path):
        os.unlink(path)
    elif os.path.isdir(path):
        shutil.rmtree(path)


def swap_staged(staged: str | os.PathLike[str],
                target: str | os.PathLike[str], *,
                backup_prefix: str) -> None:
    """Атомарно поставить ``staged`` на место ``target``, сохранив старое.

    Если ``target`` существует — отдаляется в свободный сосед
    (``backup_prefix``), затем ``os.replace(staged, target)``. При сбое —
    откат (прежняя версия возвращается на ``target``). При успехе — бэкап
    удаляется (best-effort). ``staged`` потребляется (переименовывается).

    При сбое replace — исключение после отката (рабочая цель цел).
    """
    staged_path = Path(staged)
    target_path = Path(target)
    target_path.parent.mkdir(parents=True, exist_ok=True)
    old: Path | None = None
    if os.path.lexists(target_path):
        old = _unique_sibling(target_path, backup_prefix)
        os.replace(target_path, old)
    try:
        os.replace(staged_path, target_path)
    except OSError:
        if old is not None:
            try:
                os.replace(old, target_path)
            except OSError:
                pass
        raise
    if old is not None:
        try:
            _remove_path(old)
        except OSError:
            # Новая цель уже на месте; старую копию уберём best-effort.
            pass


def _recover_orphaned_backups(target_dir: Path) -> None:
    """Восстановить прежний комплект из осиротевших бэкапов ``<имя>.bak-<pid>``.

    issue #3, пункт 5: ``replace_set`` не атомарна на уровне процесса — если
    процесс убит между бэкапом и заменой (или во время неё), обработчик
    OSError не выполнится, и рабочий комплект останется в бэкапах, а целевые
    пути будут отсутствовать или частично новыми. Следующий вызов
    ``replace_set`` перед началом новой операции восстанавливает прежний
    комплект из осиротевших бэкапов (атомарный ``os.replace`` на каждый файл).

    Ошибки восстановления — best-effort: сбой восстановления одного бэкапа
    не должен ронять новую операцию. Бэкапы с суффиксом ``.bak-<число>``
    принадлежат именно ``replace_set`` (схема tray); чужие ``*.bak-*``
    (например, штамп времени store) не трогаем.
    """
    try:
        entries = list(target_dir.iterdir())
    except OSError:
        return
    for entry in entries:
        base, separator, suffix = entry.name.rpartition(".bak-")
        if not separator or not base or not suffix.isdigit():
            continue
        if not entry.is_file():
            continue
        try:
            os.replace(entry, target_dir / base)
        except OSError:
            pass


def replace_set(staged: Mapping[str, str | os.PathLike[str]],
                target_dir: str | os.PathLike[str],
                names: Mapping[str, str]) -> bool:
    """Атомарно заменить комплект файлов (tray ``_replace_set``).

    ``staged[leaf]`` — путь к отложенному файлу; ``names[leaf]`` — имя файла
    цели в ``target_dir``. Сначала все старые версии отдаляются в бэкапы
    ``<имя>.bak-<pid>`` рядом с целью (вендоренная схема tray), затем
    заменяется весь набор; при сбое любой замены — откат (прежний рабочий
    комплект цел: установленные файлы возвращаются из бэкапов или удаляются,
    неотставленные бэкапы возвращаются на место). При успехе — бэкапы
    удаляются. Все переходы — ``os.replace``; исключения отката —
    best-effort.

    Границы гарантии атомарности (issue #3, пункт 5): замена атомарна
    ОТНОСИТЕЛЬНО ИСКЛЮЧЕНИЙ (откат возвращает прежний комплект), но НЕ
    атомарна относительно убийства процесса. Прерывание между бэкапом и
    заменой (или во время неё) оставляет рабочий комплект в бэкапах
    ``.bak-<pid>``; следующий вызов ``replace_set`` восстанавливает прежний
    комплект из осиротевших бэкапов до начала новой операции. Прерывание
    после полной замены, но до очистки бэкапов, на следующем вызове
    откатит на прежний комплект — обновление будет повторено (целостность
    важнее единоразовости).

    При сбое — ``False`` после отката (прежний комплект цел).
    """
    target_path = Path(target_dir)
    #issue #3, пункт 5: восстановить прежний комплект, если предыдущая
    # операция была прервана убийством процесса (осиротевшие .bak-<pid>).
    _recover_orphaned_backups(target_path)
    backed_up: dict[str, Path] = {}
    placed: list[str] = []
    try:
        for leaf in staged:
            existing = target_path / names[leaf]
            if existing.is_file():
                bak = target_path / f"{existing.name}.bak-{os.getpid()}"
                os.replace(existing, bak)
                backed_up[leaf] = bak
        for leaf, part in staged.items():
            os.replace(Path(part), target_path / names[leaf])
            placed.append(leaf)
    except OSError:
        for leaf in placed:
            placed_path = target_path / names[leaf]
            try:
                if leaf in backed_up:
                    os.replace(backed_up[leaf], placed_path)
                else:
                    placed_path.unlink(missing_ok=True)
            except OSError:
                pass
        for leaf, bak in backed_up.items():
            if leaf not in placed:
                try:
                    os.replace(bak, target_path / names[leaf])
                except OSError:
                    pass
        return False
    for bak in backed_up.values():
        try:
            bak.unlink(missing_ok=True)
        except OSError:
            pass
    return True
