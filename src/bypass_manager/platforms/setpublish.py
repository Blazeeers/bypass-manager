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

import json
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


#: Имя журнала операции ``replace_set`` в целевом каталоге. Журнал фиксирует
#: ТОЧНЫЕ пути бэкапов операции и её фазу — по нему восстановление не трогает
#: чужие копии и не смешивает версии (issue #3 ревью, F02/F03).
_JOURNAL_NAME = ".replace-set-journal.json"


def _write_journal(target_dir: Path, phase: str, entries: list[dict]) -> None:
    """Best-effort запись журнала операции (фаза + точные пути бэкапов).

    Пишем без ``os.replace``: журнал — вспомогательный след, а не атомарная
    цель. При убийстве процесса он может остаться недописанным — восстановление
    трактует нечитаемый журнал как «операции не было» и ничего не возвращает
    (безопаснее, чем действовать по полузаписи).
    """
    try:
        (target_dir / _JOURNAL_NAME).write_text(
            json.dumps({"phase": phase, "backups": entries},
                       ensure_ascii=False),
            encoding="utf-8")
    except OSError:
        pass


def _remove_journal(target_dir: Path) -> None:
    try:
        (target_dir / _JOURNAL_NAME).unlink(missing_ok=True)
    except OSError:
        pass


def _recover_journal(target_dir: Path) -> None:
    """Восстановить прерванный ``replace_set`` по журналу операции.

    issue #3 ревью, F02/F03: журнал хранит ТОЧНЫЕ бэкапы операции, поэтому
    восстановление не трогает чужие копии (например, штамп времени store —
    его просто нет в журнале) и не смешивает версии:

    * фаза ``backed_up`` (замена не завершена) — возвращаем прежний комплект
      из записанных бэкапов;
    * фаза ``placed`` (все файлы на месте, прервана только очистка) —
      только завершаем очистку (удаляем бэкапы), успешную замену НЕ откатываем.

    Ошибки восстановления — best-effort: сбой одного бэкапа не роняет новую
    операцию. Журнал удаляется при полном восстановлении; при незавершённом
    (аудит c2dbaa8, F01) — сохраняется для повтора следующим вызовом.
    """
    path = target_dir / _JOURNAL_NAME
    if not path.exists():
        return
    try:
        journal = json.loads(path.read_text(encoding="utf-8"))
    except (OSError, ValueError):
        journal = None
    if isinstance(journal, dict):
        entries = journal.get("backups")
        if isinstance(entries, list):
            incomplete = False
            if journal.get("phase") == "placed":
                for entry in entries:
                    if not isinstance(entry, dict):
                        continue
                    backup = entry.get("backup")
                    if backup:
                        try:
                            os.unlink(backup)
                        except FileNotFoundError:
                            pass
                        except OSError:
                            incomplete = True
            else:
                # Аудит c2dbaa8, F01: восстановь ИСХОДНОЕ МНОЖЕСТВО путей.
                # Файлы с бэкапом возвращаются на место (перекрывая, если уже
                # поставлены новые); НОВЫЕ файлы (бэкапа не было) удаляются —
                # иначе рядом со старой версией остаётся файл новой версии.
                for entry in entries:
                    if not isinstance(entry, dict):
                        continue
                    backup = entry.get("backup")
                    original = entry.get("original")
                    target = entry.get("target")
                    if backup and original:
                        try:
                            os.replace(backup, original)
                        except FileNotFoundError:
                            # Бэкапа нет: если оригинал уже на месте — уже
                            # восстановлено, иначе потеря — неполное восстановление.
                            if not os.path.exists(original):
                                incomplete = True
                        except OSError:
                            incomplete = True
                    elif target:
                        try:
                            os.unlink(target)
                        except FileNotFoundError:
                            pass  # не успел встать — удалять нечего
                        except OSError:
                            incomplete = True
            # Аудит c2dbaa8, F01: журнал сохраняем при незавершённом
            # восстановлении — следующий вызов повторит попытку.
            if not incomplete:
                _remove_journal(target_dir)
            return
    _remove_journal(target_dir)


def _recover_orphaned_backups(target_dir: Path) -> None:
    """Восстановить прерванный ``replace_set`` из осиротевших бэкапов.

    Точка входа: если есть журнал операции — восстанавливаем строго по нему
    (ТОЧНЫЕ бэкапы, чужие копии не трогаем — issue #3 ревью, F02); если
    журнала нет — legacy-скан ``.bak-<число>`` для осиротевших бэкапов версий
    до введения журнала.
    """
    if (target_dir / _JOURNAL_NAME).exists():
        _recover_journal(target_dir)
        return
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
    атомарна относительно убийства процесса. Прерывание оставляет журнал
    операции ``.replace-set-journal.json`` с ТОЧНЫМИ путями бэкапов и фазой;
    следующий вызов ``replace_set`` восстанавливает прежний комплект строго
    по журналу до начала новой операции (чужие ``.bak-*`` рядом не
    трогает — issue #3 ревью, F02) и не смешивает версии: фаза ``placed``
    (все файлы уже на месте) только завершает очистку бэкапов, успешную
    замену не откатывает (F03).

    При сбое — ``False`` после отката (прежний комплект цел).
    """
    target_path = Path(target_dir)
    # issue #3 ревью, F04: карта имён проверяется ДО первой операции. Иначе
    # KeyError по ключу без имени возник уже после перемещения первого файла
    # в бэкап, а KeyError — не OSError — минул откат, и рабочий путь отсутствовал.
    if not staged:
        return True
    nameless = [str(leaf) for leaf in staged if leaf not in names]
    if nameless:
        raise ValueError("replace_set: неполная карта имён — нет целевого "
                         "имени для ключей: " + ", ".join(nameless))
    target_names = [str(names[leaf]) for leaf in staged]
    if len(set(target_names)) != len(target_names):
        raise ValueError("replace_set: дубли целевых имён в комплекте")
    if any(not os.path.exists(part) for part in staged.values()):
        # Отсутствующий исходник — отказ до каких-либо перемещений: каталог
        # остаётся неизменным (прежний откат и так сохранял комплект).
        return False
    #issue #3 ревью, F02/F03: восстановить прерванную операцию по журналу
    # (журнал хранит точные бэкапы — чужие копии не восстанавливаются).
    _recover_journal(target_path)
    backed_up: dict[str, Path] = {}
    placed: list[str] = []
    entries: list[dict] = []
    try:
        for leaf in staged:
            existing = target_path / names[leaf]
            # Аудит c2dbaa8, F01: в журнал попадает КАЖДАЯ цель комплекта
            # (путь + бэкап, если файл был), а не только заменённые. Тогда
            # восстановление верняет ИСХОДНЫЙ МНОЖЕСТВУЮ путей: новые файлы
            # (без бэкапа) удаляются, а не остаются рядом со старой версией.
            entry: dict[str, str] = {"target": str(existing)}
            if existing.is_file():
                bak = target_path / f"{existing.name}.bak-{os.getpid()}"
                os.replace(existing, bak)
                backed_up[leaf] = bak
                entry["original"] = str(existing)
                entry["backup"] = str(bak)
            entries.append(entry)
        # Журнал: все старые версии в бэкапах, замена ещё не началась.
        _write_journal(target_path, "backed_up", entries)
        for leaf, part in staged.items():
            os.replace(Path(part), target_path / names[leaf])
            placed.append(leaf)
        # Журнал: весь комплект на месте, осталась только очистка бэкапов.
        _write_journal(target_path, "placed", entries)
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
        _remove_journal(target_path)
        return False
    for bak in backed_up.values():
        try:
            bak.unlink(missing_ok=True)
        except OSError:
            pass
    _remove_journal(target_path)
    return True
