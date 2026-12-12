"""Атомарное чтение/запись JSON с бэкапом битых файлов (платформенный примитив).

Правила (SPEC 2.10):

* запись атомарная: временный файл в том же каталоге + ``os.replace``;
* недописанный/битый JSON не перезаписывается молча — копия уходит в
  ``*.bak-<ts>``, а читатель получает значение по умолчанию и признак ошибки;
* файлы с секретами создаются с режимом 0600.

Происхождение (PLAN §11, хвост D-048/5E): побайтовый перенос omarchy
``lib/omavpn_core/store.py`` в ядро (решение владельца 12.12.2026
«строить ядерный store + делегировать»). Семантика store (права 0600/0700,
fcntl-лок, fsync, штампованные бэкапы, ретраи) не абстрагируется Fs-портом
ядра — поэтому примитив живёт в ``platforms/`` (прецедент:
``FileSecretsStore`` с raw ``os.chmod`` в ``platforms/common.py``), а не в
``core/services/`` (дисциплина сервисов — только через порты). POSIX-first:
``fcntl``/``chmod`` под ``try``/``ImportError`` — на Windows блокировка
вырождается в no-op, права не меняются (вызывающий код работает).

omarchy ``store.py`` делегирует сюда (module-level re-export; потребители
config/history/state/transfer/migrate не меняются).
"""

from __future__ import annotations

import contextlib
import json
import os
import shutil
import tempfile
import time
from collections.abc import Iterator
from dataclasses import dataclass
from pathlib import Path
from typing import Any

try:  # POSIX; без fcntl блокировка вырождается в no-op (см. file_lock)
    import fcntl
except ImportError:  # pragma: no cover - Windows/нестандартная сборка
    fcntl = None

__all__ = [
    "JsonLoad",
    "atomic_write",
    "file_lock",
    "load_json",
    "save_json",
    "backup_file",
    "bump_rev",
]

_WRITE_ATTEMPTS = 3
_RETRY_DELAY = 0.05


@dataclass(frozen=True)
class JsonLoad:
    """Результат чтения JSON: данные плюс честный статус.

    ``data`` — прочитанный объект либо ``default``. ``missing`` — файла не было
    вовсе (это не ошибка). ``ok=False`` — файл был, но не читается или не JSON;
    тогда ``backup`` указывает на сохранённую копию, а ``error`` — на причину.
    """

    data: Any
    ok: bool = True
    missing: bool = False
    backup: Path | None = None
    error: str = ""


def _unique_backup_path(path: Path, stamp: str) -> Path:
    candidate = path.with_name(f"{path.name}.bak-{stamp}")
    counter = 1
    while candidate.exists():
        candidate = path.with_name(f"{path.name}.bak-{stamp}-{counter}")
        counter += 1
    return candidate


def _backup_with_same_content_exists(source: Path) -> bool:
    """Есть ли уже ``*.bak-*`` с тем же содержимым.

    Нужно, чтобы повторное чтение одного битого файла (например, миграцией и
    затем ``save_state``) не плодило копии с одинаковыми байтами.
    """
    try:
        original = source.read_bytes()
    except OSError:
        return False
    for candidate in source.parent.glob(f"{source.name}.bak-*"):
        try:
            if candidate.is_file() and candidate.read_bytes() == original:
                return True
        except OSError:
            continue
    return False


def backup_file(path: str | os.PathLike[str]) -> Path:
    """Скопировать файл в ``<имя>.bak-<ts>`` и вернуть имя копии.

    Копия не перезаписывает существующую: при совпадении секунды добавляется
    счётчик. Права копии — 0600, как у оригинала с секретами.
    """
    source = Path(path)
    stamp = time.strftime("%Y%m%d-%H%M%S")
    target = _unique_backup_path(source, stamp)
    shutil.copy2(source, target)
    try:
        os.chmod(target, 0o600)
    except OSError:
        pass
    return target


def atomic_write(
    path: str | os.PathLike[str],
    data: bytes | str,
    mode: int = 0o600,
) -> Path:
    """Записать байты/строку атомарно: tmp в том же каталоге, fsync, replace.

    Три попытки на случай кратковременного сбоя ФС; временный файл удаляется
    при любой ошибке, чтобы не оставлять мусор рядом с рабочим файлом.
    """
    target = Path(path)
    target.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    try:
        os.chmod(target.parent, 0o700)
    except OSError:
        pass
    payload = data.encode("utf-8") if isinstance(data, str) else bytes(data)

    last_error: OSError | None = None
    for attempt in range(_WRITE_ATTEMPTS):
        tmp_name: str | None = None
        try:
            fd, tmp_name = tempfile.mkstemp(
                prefix=f".{target.name}.", suffix=".tmp", dir=str(target.parent)
            )
            with os.fdopen(fd, "wb") as handle:
                handle.write(payload)
                handle.flush()
                os.fsync(handle.fileno())
            os.chmod(tmp_name, mode)
            os.replace(tmp_name, target)
            tmp_name = None
            # fsync каталога: имя файла должно пережить внезапное выключение.
            try:
                dir_fd = os.open(target.parent, os.O_RDONLY)
                try:
                    os.fsync(dir_fd)
                finally:
                    os.close(dir_fd)
            except OSError:
                pass
            return target
        except OSError as exc:
            last_error = exc
            if tmp_name is not None:
                try:
                    os.unlink(tmp_name)
                except OSError:
                    pass
            if attempt + 1 < _WRITE_ATTEMPTS:
                time.sleep(_RETRY_DELAY * (attempt + 1))
    assert last_error is not None
    raise last_error


@contextlib.contextmanager
def file_lock(path: str | os.PathLike[str]) -> Iterator[None]:
    """Эксклюзивный межпроцессный lock рядом с файлом.

    Блокировка живёт на отдельном ``<имя>.lock``, а не на самом JSON: рабочий
    файл пересоздаётся через ``os.replace``, и flock на старом inode перестал
    бы защищать новый. Замок нужен вокруг *чтения-изменения-записи*, а не
    только вокруг ``save_json``: иначе два процесса читают одну версию и
    второй молча затирает правку первого.

    Без ``fcntl`` (Windows) вырождается в no-op: вызывающий код продолжает
    работать, но межпроцессной гарантии нет. Каталог лока создаётся 0700.
    """
    if fcntl is None:  # pragma: no cover - Windows
        yield
        return
    target = Path(path)
    lock_path = target.with_name(f"{target.name}.lock")
    lock_path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
    try:
        os.chmod(lock_path.parent, 0o700)
    except OSError:
        pass
    fd = os.open(lock_path, os.O_RDWR | os.O_CREAT, 0o600)
    try:
        fcntl.flock(fd, fcntl.LOCK_EX)
        yield
    finally:
        try:
            fcntl.flock(fd, fcntl.LOCK_UN)
        except OSError:
            pass
        os.close(fd)


def _corrupt(source: Path, default: Any, error: str) -> JsonLoad:
    """Битый файл: копия ``*.bak-<ts>`` и обязательный ``ok=False``."""
    backup: Path | None = None
    message = error
    if not _backup_with_same_content_exists(source):
        try:
            backup = backup_file(source)
        except OSError as exc:  # бэкап не удался — файл всё равно цел
            message += f"; бэкап не удался: {exc}"
    else:
        message += "; копия уже есть"
    return JsonLoad(data=default, ok=False, backup=backup, error=message)


def load_json(
    path: str | os.PathLike[str],
    default: Any = None,
) -> JsonLoad:
    """Прочитать JSON, не падая на битом файле.

    Возвращает :class:`JsonLoad`; данные лежат в ``data``. Если файл испорчен
    (не UTF-8, битый JSON, не тот тип), рядом появляется ``*.bak-<ts>``, а
    исключение не бросается: вызывающий решает, что делать с умолчаниями и
    как сообщить об этом пользователю.
    """
    source = Path(path)
    try:
        raw = source.read_text(encoding="utf-8")
    except FileNotFoundError:
        return JsonLoad(data=default, ok=True, missing=True)
    except UnicodeDecodeError as exc:
        # UTF-16/UTF-32 или мусор в байтах: это такая же порча файла, как
        # сломанный JSON, и лечится тем же бэкапом.
        return _corrupt(source, default, f"не UTF-8: {exc}")
    except OSError as exc:
        return JsonLoad(data=default, ok=False, error=f"не читается: {exc}")
    try:
        parsed = json.loads(raw)
    except (ValueError, UnicodeDecodeError) as exc:
        return _corrupt(source, default, f"битый JSON: {exc}")
    return JsonLoad(data=parsed, ok=True)


def save_json(
    path: str | os.PathLike[str],
    obj: Any,
    mode: int = 0o600,
) -> Path:
    """Сохранить объект атомарно: UTF-8, отступ 2, завершающий перевод строки."""
    payload = json.dumps(obj, ensure_ascii=False, indent=2, sort_keys=False) + "\n"
    return atomic_write(path, payload, mode=mode)


def bump_rev(state: dict) -> int:
    """Инкрементировать ``rev`` снапшота и вернуть новое значение.

    Мусор в ``rev`` (строка, отрицательное число) не должен ронять запись —
    считаем его нулём.
    """
    current = state.get("rev", 0)
    try:
        rev = int(current)
    except (TypeError, ValueError):
        rev = 0
    if rev < 0:
        rev = 0
    state["rev"] = rev + 1
    return state["rev"]
