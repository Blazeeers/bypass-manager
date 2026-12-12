"""Механизм миграции данных на портах (PLAN.md §11, фаза 4, подшаг 4A).

Референс — ``lib/omavpn_core/migrate.py`` + ``store.py`` bypass-omarchy 4.1.2:
чтение старого файла, преобразование, бэкап перед записью, запись только при
реальном изменении содержимого, отчёт ``{written, backups, notes}``.
Правила референса сохранены:

* битый файл (не UTF-8 / битый JSON) не бросает: копия в ``*.bak-<stamp>``
  (с дедупликацией по содержимому — повторное чтение не плодит копии),
  читатель получает умолчание и заметку;
* старый файл никогда не удаляется;
* повторный запуск на тех же данных: ``written=False``, бэкапов нет;
* секреты не читаются и не печатаются (решение о чтении — за вызывающим).

Портирование: I/O — только примитивы существующего порта ``Fs``
(``exists``/``read_text``/``read_bytes``/``write_text``/``listdir``);
имена бэкапов и дедупликация — семантика omarchy ``backup_file``
(``<имя>.bak-<stamp>[-N]``), режим прав — забота адаптера Fs (фаза 5).
Преобразование — чистые функции домена (``core/domain/migrate.py``) или
callable приложения; ошибка преобразования НЕ глотается (это баг кода, а
«битый файл» — его покрывает ``load_json``).
"""

from __future__ import annotations

import json
from collections.abc import Callable
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any

from bypass_manager.core.domain.migrate import json_norm
from bypass_manager.core.services.ports import Fs

__all__ = [
    "JsonLoad",
    "MigrationReport",
    "load_json",
    "backup_file",
    "migrate_json_file",
]


@dataclass(frozen=True)
class JsonLoad:
    """Результат чтения JSON: данные плюс честный статус (семантика omarchy).

    ``data`` — прочитанный объект либо ``default``. ``missing`` — файла не было
    вовсе (это не ошибка). ``ok=False`` — файл был, но не читается или не JSON;
    тогда ``backup`` — путь сохранённой копии (если удалось), ``error`` —
    причина. ``unreadable`` — файл не читается по-другому (права, OSError):
    это НЕ порча, содержимое могло быть валидным, поэтому миграция такой файл
    не заменяет (issue #3 ревью, F01).
    """

    data: Any
    ok: bool = True
    missing: bool = False
    backup: Path | None = None
    error: str = ""
    unreadable: bool = False


@dataclass
class MigrationReport:
    """Отчёт миграции (omarchy ``migrate_legacy``: written/backups/notes)."""

    written: bool = False
    backups: list[Path] = field(default_factory=list)
    notes: list[str] = field(default_factory=list)


def _unique_backup_path(fs: Fs, path: Path, stamp: str) -> Path:
    """``<имя>.bak-<stamp>`` с счётчиком при совпадении (omarchy)."""
    candidate = path.with_name(f"{path.name}.bak-{stamp}")
    existing = set()
    try:
        existing = {item.name for item in fs.listdir(path.parent)}
    except OSError:
        pass
    counter = 1
    while candidate.name in existing:
        candidate = path.with_name(f"{path.name}.bak-{stamp}-{counter}")
        counter += 1
    return candidate


def _same_content_backup_exists(fs: Fs, source: Path) -> bool:
    """Есть ли уже ``*.bak-*`` с тем же содержимым (omarchy-дедупликация).

    Повторное чтение одного битого файла (миграция, затем штатное чтение)
    не должно плодить копии с одинаковыми байтами.
    """
    try:
        original = fs.read_bytes(source)
    except OSError:
        return False
    try:
        candidates = fs.listdir(source.parent)
    except OSError:
        return False
    for candidate in candidates:
        if not candidate.name.startswith(f"{source.name}.bak-"):
            continue
        try:
            # без is_file(): чтение каталога даёт OSError — тот же пропуск;
            # так механика работает и с фейковой Fs (тесты), и с реальной.
            if fs.read_bytes(candidate) == original:
                return True
        except OSError:
            continue
    return False


def backup_file(fs: Fs, path: Path, stamp: str) -> Path:
    """Скопировать файл в ``<имя>.bak-<stamp>[-N]`` и вернуть путь копии.

    Копия не перезаписывает существующую (omarchy ``backup_file``); режим
    прав копии — забота адаптера Fs (секретные файлы — 0600, фаза 5).
    """
    target = _unique_backup_path(fs, path, stamp)
    data = fs.read_bytes(path)
    fs.write_bytes(target, data, atomic=True)
    return target


def load_json(fs: Fs, path: Path, default: Any = None,
              stamp: str = "") -> JsonLoad:
    """Прочитать JSON, не падая на битом файле (omarchy ``load_json``).

    ``missing`` — файла нет (умолчания, без бэкапа); битый файл (не UTF-8 или
    битый JSON) — копия ``*.bak-<stamp>`` с дедупликацией по содержимому и
    ``ok=False``; нечитаемый по-другому (права, OSError) — ``ok=False`` без
    копии. Исключений наружу не бросается.
    """
    if not fs.exists(path):
        return JsonLoad(data=default, ok=True, missing=True)
    try:
        raw = fs.read_text(path)
    except UnicodeDecodeError as exc:
        # UTF-16/UTF-32 или мусор в байтах: порча файла, лечится бэкапом
        # (omarchy store.load_json).
        return _corrupt(fs, path, default, stamp, f"не UTF-8: {exc}")
    except OSError as exc:
        # Нечитаемо (права и т.п.) — это не порча: копии нет, честная ошибка.
        # unreadable=True — миграция не имеет права заменять такой файл.
        return JsonLoad(data=default, ok=False, unreadable=True,
                        error=f"не читается: {exc}")
    try:
        parsed = json.loads(raw)
    except (ValueError, UnicodeDecodeError) as exc:
        return _corrupt(fs, path, default, stamp, f"битый JSON: {exc}")
    return JsonLoad(data=parsed, ok=True)


def _corrupt(fs: Fs, path: Path, default: Any, stamp: str,
             error: str) -> JsonLoad:
    """Битый файл: копия и обязательный ``ok=False`` (omarchy ``_corrupt``)."""
    backup: Path | None = None
    message = error
    if not stamp:
        message += "; бэкап пропущен: нет stamp"
    elif _same_content_backup_exists(fs, path):
        message += "; копия уже есть"
    else:
        try:
            backup = backup_file(fs, path, stamp)
        except OSError as exc:  # бэкап не удался — файл всё равно не битый
            message += f"; бэкап не удался: {exc}"
    return JsonLoad(data=default, ok=False, backup=backup, error=message)


def _save_json(fs: Fs, path: Path, obj: Any) -> None:
    """Формат omarchy ``save_json``: UTF-8, indent 2, завершающий перевод."""
    payload = json.dumps(obj, ensure_ascii=False, indent=2,
                         sort_keys=False) + "\n"
    fs.write_text(path, payload, atomic=True)


def migrate_json_file(
    fs: Fs,
    path: Path,
    transform: Callable[[Any, list[str]], Any],
    *,
    default: Any = None,
    stamp: str,
    missing_note: str = "",
) -> tuple[Any, MigrationReport]:
    """Миграция одного JSON-файла: ``(значение, отчёт)``.

    Порядок (семантика omarchy ``migrate_legacy`` для settings/state):
    чтение (``load_json``) → ``transform(data, notes)`` → если содержимое
    изменилось — бэкап прежнего файла и запись; иначе — без записи.
    Битый/отсутствующий файл: заметка в отчёте, ``transform`` получает
    ``default``. Запись — только когда ``json_norm`` различает старое и
    новое (повторный запуск: ``written=False``).

    ``transform`` — чистая функция домена или callable приложения:
    ``(данные, notes) -> новое значение``. Исключение внутри ``transform``
    наружу НЕ глотается: это баг кода, а не «битый файл».
    """
    report = MigrationReport()
    load = load_json(fs, path, default, stamp=stamp)
    if load.backup is not None:
        report.backups.append(load.backup)
        report.notes.append(f"{path.name}: {load.error}")
    elif not load.ok:
        report.notes.append(f"{path.name}: {load.error}")
    elif load.missing:
        report.notes.append(missing_note or f"{path.name} нет — создаю умолчания")

    # issue #3 ревью, F01: нечитаемый файл (права/OSError) — это не порча,
    # его содержимое могло быть валидным. Запись прекращаем (иначе default
    # затёр бы данные, которые просто не удалось прочитать), но transform к
    # умолчаниям применяем — вызывающий получает значение и честный отчёт
    # (written=False, заметка о причине), как в штатной семантике.
    if load.unreadable:
        return transform(load.data, report.notes), report

    data = load.data
    # issue #3 ревью, F08: снимок ДО вызова transform. Преобразователь, меняющий
    # данные на месте и возвращающий тот же объект, делал сравнение
    # json_norm(data) != json_norm(new) сравнением объекта с самим собой:
    # written=False, и файл оставался со старым содержимым.
    before = json_norm(data)
    new = transform(data, report.notes)
    changed = (load.missing or not load.ok
               or before != json_norm(new))
    if not changed:
        return new, report

    # issue #3 ревью, F01: битый файл заменяем только после подтверждённой
    # копии — новой (``load.backup`` из ``_corrupt``) либо проверенного
    # совпадения с уже существующим бэкапом. Без этого запись затёрла бы
    # повреждённые байты без возможности восстановления.
    if not load.ok and not load.missing and load.backup is None:
        if not _same_content_backup_exists(fs, path):
            report.notes.append(
                f"{path.name}: битый файл без подтверждённой копии — "
                f"содержимое не заменяю")
            return new, report

    if load.ok and not load.missing and stamp:
        backup = backup_file(fs, path, stamp)
        report.backups.append(backup)
        report.notes.append(f"{path.name}: копия {backup.name}")
    _save_json(fs, path, new)
    report.written = True
    return new, report
