"""Интеграция bypass-manager в bypass-tray (фаза 1, шаг A).

Загрузки компонентов идут через общее ядро ``bypass_manager``: pinned-манифест,
sha256-сверка до публикации, сериализация локом. Модуль даёт настоящие порты
(Http — urllib, Fs — pathlib, Locks — лок-файл) и точку входа
``fetch_verified_asset()``. Другие модули tray вызывают её ленивым
импортом (см. ``xray._download_core``) — приложение не ломается, если
ядро не установлено.

Транспорт оставлен на urllib сознательно: моки ``urlopen`` в существующих
тестах tray продолжают работать (docs/decisions.md, D-017).
"""

from __future__ import annotations

import os
import platform
import re
import shutil
import struct
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request
from pathlib import Path

from bypass_manager.core.domain.manifest import detect_platform
from bypass_manager.core.services.manifest import (
    ComponentInstaller,
    ManifestError,
    default_manifest_path,
    load_manifest,
)

#: User-Agent всех загрузок приложения.
USER_AGENT = "bypass-tray"
#: Переопределение пути к манифесту (для тестов и нестандартных сборок).
MANIFEST_ENV = "BYPASS_MANAGER_MANIFEST"
#: Каталог лок-файлов: стабильный на пользователя, не зависит от workdir.
LOCK_DIR_NAME = "bypass-manager-locks"
#: Лок-файл старше этого времени считается брошенным мёртвым процессом.
LOCK_STALE_SECONDS = 300.0


class UrllibHttp:
    """Порт Http на urllib: HTTPError → ``(code, пустое тело)``.

    Сетевые ошибки (URLError и производные — потомки OSError) подымаются
    наверх: ядровой обвязке они видны как «сеть недоступна».
    """

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        request = urllib.request.Request(
            url, headers={"User-Agent": USER_AGENT})
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                data = response.read(max_bytes + 1)
                # issue #3 ревью, H02: фактический статус (204/206 не
                # подменяем на 200) — синхронно с ядровым портом Http.
                code = response.status
        except urllib.error.HTTPError as exc:
            # issue #3 ревью, H02: тело ошибки не теряем (ограничиваем размер).
            try:
                body = exc.read(max_bytes + 1)
            except OSError:
                body = b""
            return exc.code, body[:max_bytes]
        if len(data) > max_bytes:
            raise OSError(
                f"ответ больше {max_bytes} байт: {url}")
        return code, data


class LocalFs:
    """Порт Fs на pathlib. Атомарная запись — временный файл + ``os.replace``
    (на Windows ``Path.rename`` существующую цель НЕ заменяет — WinError 183)."""

    def read_text(self, path: Path) -> str:
        return path.read_text(encoding="utf-8")

    def read_bytes(self, path: Path) -> bytes:
        return path.read_bytes()

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        self._write(path, text.encode("utf-8"), atomic)

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        self._write(path, data, atomic)

    def _write(self, path: Path, data: bytes, atomic: bool) -> None:
        path.parent.mkdir(parents=True, exist_ok=True)
        if not atomic:
            path.write_bytes(data)
            return
        # Аудит d5d0ed4, F02: mkstemp создаёт файл закрытым (0600 на POSIX)
        # и с уникальным именем; исходные (более строгие) права существующей
        # цели сохраняются, иначе запись секрета при umask 022 давала 0644.
        fd, temp_name = tempfile.mkstemp(dir=str(path.parent),
                                         prefix=path.name + ".tmp-",
                                         suffix=".part")
        temp = Path(temp_name)
        try:
            with os.fdopen(fd, "wb") as handle:
                handle.write(data)
            if os.name == "posix":
                try:
                    mode = os.stat(path).st_mode & 0o777
                except OSError:
                    mode = 0o600
                os.chmod(temp, mode)
            os.replace(temp, path)
        finally:
            try:
                temp.unlink(missing_ok=True)
            except OSError:
                pass

    def exists(self, path: Path) -> bool:
        return path.exists()

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        try:
            path.unlink()
        except FileNotFoundError:
            if not missing_ok:
                raise

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        path.mkdir(parents=parents, exist_ok=True)

    def rename(self, src: Path, dst: Path) -> None:
        os.replace(src, dst)

    def listdir(self, path: Path) -> list[Path]:
        return sorted(path.iterdir())

    def backup(self, path: Path, *, limit: int = 3) -> None:
        """Копии ``<файл>.bak1`` (свежайшая) … ``<файл>.bak<limit>``."""
        if not path.is_file():
            return
        for index in range(limit, 1, -1):
            older = path.with_name(f"{path.name}.bak{index - 1}")
            newer = path.with_name(f"{path.name}.bak{index}")
            if older.is_file():
                os.replace(older, newer)
        shutil.copy2(path, path.with_name(f"{path.name}.bak1"))


class LockFileLocks:
    """Порт Locks: системная блокировка лок-файла (аудит d5d0ed4, F04).

    Блокировка держится на ОТКРЫТОМ файловом дескрипторе системной
    блокировкой (``fcntl.flock`` на POSIX, ``msvcrt.locking`` на Windows):
    ядро снимает её при смерти процесса, поэтому чужую блокировку нельзя
    «отобрать по возрасту» (старый лок-файл старше ``LOCK_STALE_SECONDS``
    мог забрать лок живого владельца). ``release`` закрывает только свой
    дескриптор — чужую блокировку освободить нельзя.
    """

    def __init__(self, lock_dir: Path | None = None) -> None:
        self._dir = lock_dir or (
            Path(tempfile.gettempdir()) / LOCK_DIR_NAME)
        # key -> открытый дескриптор с системной блокировкой.
        self._handles: dict[str, int] = {}
        self._lock = threading.Lock()

    def _path(self, key: str) -> Path:
        safe = re.sub(r"[^A-Za-z0-9._-]+", "_", key)
        return self._dir / f"{safe}.lock"

    @staticmethod
    def _lock_exclusive(fd: int) -> None:
        if os.name == "nt":
            import msvcrt
            os.lseek(fd, 0, os.SEEK_SET)
            msvcrt.locking(fd, msvcrt.LK_NBLCK, 1)
        else:
            import fcntl
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)

    @staticmethod
    def _unlock(fd: int) -> None:
        if os.name == "nt":
            import msvcrt
            os.lseek(fd, 0, os.SEEK_SET)
            msvcrt.locking(fd, msvcrt.LK_UNLCK, 1)
        else:
            import fcntl
            fcntl.flock(fd, fcntl.LOCK_UN)

    def acquire(self, key: str, timeout: float = 10.0) -> bool:
        path = self._path(key)
        deadline = time.monotonic() + max(float(timeout), 0.0)
        try:
            self._dir.mkdir(parents=True, exist_ok=True)
        except OSError:
            return False
        while True:
            try:
                fd = os.open(path, os.O_CREAT | os.O_RDWR, 0o600)
            except OSError:
                return False
            try:
                self._lock_exclusive(fd)
            except OSError:
                # Лок занят другим владельцем (в т.ч. этим экземпляром) —
                # ждём до дедлайна.
                os.close(fd)
                if time.monotonic() >= deadline:
                    return False
                time.sleep(0.05)
                continue
            try:
                os.ftruncate(fd, 0)
                os.write(fd, f"{os.getpid()}\n".encode("utf-8"))
            except OSError:
                pass  # PID — для диагностики; блокировка уже есть
            with self._lock:
                self._handles[key] = fd
            return True

    def release(self, key: str) -> None:
        with self._lock:
            fd = self._handles.pop(key, None)
        if fd is None:
            return  # не наш лок — чужой не трогаем
        try:
            self._unlock(fd)
        except OSError:
            pass
        try:
            os.close(fd)
        except OSError:
            pass


def find_manifest_path() -> Path:
    """Манифест: переменная окружения → сборка PyInstaller → поиск вверх.

    В исходном дереве монорепо поиск от ``__file__`` находит корневой
    ``manifest/components.json``; в собранном приложении манифест кладётся
    в bundle (``sys._MEIPASS``) — см. packaging (шаг C фазы 1).
    """
    env = os.environ.get(MANIFEST_ENV, "").strip()
    if env:
        return Path(env)
    frozen = getattr(sys, "_MEIPASS", None)
    if frozen:
        candidate = Path(frozen) / "manifest" / "components.json"
        if candidate.is_file():
            return candidate
    # Аудит d5d0ed4, Q03: в монорепо манифест — часть пакета ядра
    # (src/bypass_manager/manifest/); frozen-ветка выше не меняется —
    # спека кладёт его в bundle по-прежнему в «manifest/».
    for parent in Path(__file__).resolve().parents:
        candidate = (parent / "src" / "bypass_manager"
                     / "manifest" / "components.json")
        if candidate.is_file():
            return candidate
    # Аудит d5d0ed4, N06: в раздельной установке (колесо tray распаковано
    # вне монорепо) поиск по дереву пуст — резерв: резолвер пакета ядра
    # (манифест входит в поставку wheel ядра, Q03).
    try:
        candidate = default_manifest_path()
    except Exception:  # noqa: BLE001 — ядро недоступно: манифест не найден
        candidate = None
    if candidate is not None and Path(candidate).is_file():
        return Path(candidate)
    raise ManifestError(
        "src/bypass_manager/manifest/components.json не найден — укажите "
        f"путь в переменной {MANIFEST_ENV}")


def current_platform_key() -> str | None:
    """Ключ «os/arch» для манифеста: sys.platform + машина + разрядность.

    Неизвестная связка — None: ядро честно откажется ставить (PLAN §5.5.1).
    """
    exe64 = struct.calcsize("P") == 8
    return detect_platform(sys.platform, platform.machine(), exe64=exe64)


def pinned_version(component: str,
                   manifest_path: Path | None = None) -> str:
    """Версия, закреплённая в манифесте (для отчёта результатов и UI).

    ManifestError — компонент отсутствует или версия не закреплена (§5.2).
    """
    path = manifest_path or find_manifest_path()
    manifest = load_manifest(LocalFs(), path)
    comp = (manifest.get("components") or {}).get(component)
    if comp is None:
        raise ManifestError(f"компонент «{component}» не найден в манифесте")
    pinned = str(comp.get("pinned") or "").strip()
    if not pinned or pinned == "TODO":
        raise ManifestError(
            f"у компонента «{component}» нет закреплённой версии (§5.2)")
    return pinned


def fetch_verified_asset(component: str, dest: Path, *,
                         http: UrllibHttp | None = None,
                         fs: LocalFs | None = None,
                         locks: LockFileLocks | None = None,
                         manifest_path: Path | None = None,
                         platform_key: str | None = None) -> Path:
    """Скачать ассет компонента с проверкой sha256; путь к опубликованному
    файлу — в ``dest`` (имя из манифеста).

    ``ManifestError`` — любая причина (нет закреплённой версии, не совпал
    хеш, лок занят, платформа не поддерживается); вызывающий решает, как
    показать. Порты подставляются в тестах; в бою — настоящие выше.
    """
    path = manifest_path or find_manifest_path()
    manifest = load_manifest(fs or LocalFs(), path)
    key = platform_key or current_platform_key()
    if key is None:
        raise ManifestError(
            f"платформа {sys.platform}/{platform.machine()} не поддерживается "
            f"манифестом")
    installer = ComponentInstaller(
        manifest,
        http=http or UrllibHttp(),
        fs=fs or LocalFs(),
        locks=locks or LockFileLocks(),
    )
    result = installer.install(component, key, dest)
    return Path(result["file"])
