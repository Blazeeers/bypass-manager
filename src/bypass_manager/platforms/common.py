"""Кроссплатформенные реализации портов ядра (PLAN.md §7, фаза 5, подшаг 5A).

Правила слоёв (tests/test_import_rules.py): ``core`` чист, ``platforms/
base.py`` — только сигнатуры; прямой I/O в ``platforms`` разрешён. Здесь —
реализации портов (``core.services.ports``), не зависящие от
платформенных механизмов ОС: их приложения подставляют в сервисы ядра
(или платформенные адаптеры ``platforms.linux``/``platforms.windows``
переопределяют отдельные методы нативными механизмами).

База LocalFs/LockFileLocks/UrllibHttp — ``bypass-tray manager.py`` (фаза 1,
шаг A, D-017): код обкатан сьютoм tray; здесь обобщён (User-Agent —
параметр конструктора). Дедупликация с manager.py — на шаге внедрения
(сьют tray зелёный после каждого шага).

Windows-ветки (шлюз, kill/list по имени) верифицируются мок-тестами
конструкции команд и разбора вывода; реальная платформа — CI windows
(прецедент issue #2). POSIX-ветки (``/proc``, сигналы) исполнимы и
проверяемы на Linux напрямую.
"""

from __future__ import annotations

import contextlib
import csv
import io
import json
import logging
import os
import re
import shutil
import signal
import socket
import subprocess
import tempfile
import threading
import time
import urllib.error
import urllib.request
from collections.abc import Callable
from pathlib import Path
from typing import Any

from bypass_manager.core.domain.manifest import is_safe_file_name
from bypass_manager.core.services.manifest import ManifestError
from bypass_manager.core.services.manifest.installer import ComponentInstaller
from bypass_manager.core.services.ports import Fs, Http, Locks

#: Имя каталога лок-файлов по умолчанию (стабильно для пользователя).
LOCK_DIR_NAME = "bypass-manager-locks"
#: Лок-файл старше этого времени считается брошенным мёртвым процессом.
LOCK_STALE_SECONDS = 300.0
#: User-Agent загрузок по умолчанию (приложения передают свой).
DEFAULT_USER_AGENT = "bypass-manager"
#: Таймаут служебных команд (шлюз, tasklist, PowerShell) в секундах.
_SERVICE_CMD_TIMEOUT = 10.0
_WIN_CMD_TIMEOUT = 30.0


class SystemClock:
    """Порт Clock: системное время и паузы (ядро не зовёт time напрямую)."""

    def now(self) -> float:
        return time.time()

    def sleep(self, seconds: float) -> None:
        time.sleep(seconds)


class LocalFs:
    """Порт Fs на pathlib. Атомарная запись — временный файл + ``os.replace``
    (на Windows ``Path.rename`` существующую цель НЕ заменяет — WinError 183,
    урок CI 09.12.2026)."""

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
        # Аудит c2dbaa8, F03: уникальное временное имя (mkstemp) — суффикс
        # с одним PID не спасал два потока, пишущих одну цель, и один
        # вызов падал с FileNotFoundError. Аудит c2dbaa8, F02: mkstemp
        # создаёт файл закрытым с режимом 0600 до первой записи; исходные
        # (более строгие) права существующего файла сохраняются.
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


class AppPaths:
    """Порт Paths: каталоги данных/состояния/кэшей.

    Конструктор принимает явные каталоги (приложение решает само — tray
    portable: ``bin``/``data`` рядом с exe). Фабрики — конвенции PLAN §11:
    ``from_xdg`` (Linux: XDG-переменные + песочница через env-корень,
    семантика omarchy ``paths.py``) и ``from_appdata`` (Windows: %APPDATA%).
    Каталоги не создаются: создание — дело ``Fs.mkdir`` при первом использовании.
    """

    def __init__(self, data_dir: Path | str, state_dir: Path | str | None = None,
                 cache_dir: Path | str | None = None) -> None:
        self._data = Path(data_dir)
        self._state = Path(state_dir) if state_dir is not None \
            else self._data / "state"
        self._cache = Path(cache_dir) if cache_dir is not None \
            else self._data / "cache"

    def data_dir(self) -> Path:
        return self._data

    def state_dir(self) -> Path:
        return self._state

    def cache_dir(self) -> Path:
        return self._cache

    @classmethod
    def from_xdg(cls, app_name: str, *, root_env: str | None = None,
                 environ: dict[str, str] | None = None) -> AppPaths:
        """XDG-конвенция Linux; ``root_env`` задан и установлен — все
        каталоги строго под песочницей (иначе тест с XDG-* мог бы записать
        в рабочий конфиг — семантика omarchy ``paths.py``)."""
        env = os.environ if environ is None else environ
        root_value = env.get(root_env, "").strip() if root_env else ""
        if root_value:
            root = Path(root_value).expanduser()
            return cls(root / ".config" / app_name,
                       root / ".local" / "state" / app_name,
                       root / ".cache" / app_name)

        def _home() -> Path:
            # HOME из того же окружения, что и остальные переменные
            # (параметр ``environ`` автономен: тест не зависит от процесса)
            value = env.get("HOME", "").strip()
            return Path(value).expanduser() if value else Path.home()

        def _xdg(var: str, home_suffix: Path) -> Path:
            value = env.get(var, "").strip()
            base = Path(value).expanduser() if value \
                else _home() / home_suffix
            return base / app_name

        return cls(_xdg("XDG_CONFIG_HOME", Path(".config")),
                   _xdg("XDG_STATE_HOME", Path(".local") / "state"),
                   _xdg("XDG_CACHE_HOME", Path(".cache")))

    @classmethod
    def from_appdata(cls, app_name: str,
                     environ: dict[str, str] | None = None) -> AppPaths:
        """Windows-конвенция: %APPDATA%/<app> (state/cache — внутри)."""
        env = os.environ if environ is None else environ
        appdata = env.get("APPDATA", "").strip()
        if appdata:
            base = Path(appdata)
        else:
            home = env.get("HOME", "").strip()
            base = (Path(home) if home else Path.home()) \
                / "AppData" / "Roaming"
        root = base / app_name
        return cls(root, root / "state", root / "cache")


class LockFileLocks:
    """Порт Locks: системная блокировка лок-файла (аудит c2dbaa8, F04).

    Блокировка держится на ОТКРЫТОМ файловом дескрипторе системной
    блокировкой (``fcntl.flock`` на POSIX, ``msvcrt.locking`` на Windows):
    ядро снимает её при смерти процесса, поэтому нет «брошенных» лок-файлов
    мёртвых процессов, а долгий держатель не «стареет» (раньше лок-файл
    старше ``LOCK_STALE_SECONDS`` отбирался у живого владельца — долгая
    установка теряла блокировку). ``release`` закрывает только свой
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


class UrllibHttp:
    """Порт Http на urllib: HTTPError → ``(code, пустое тело)``.

    Сетевые ошибки (URLError и производные — потомки OSError) подымаются
    наверх: ядровой обвязке они видны как «сеть недоступна». User-Agent —
    параметр (приложения передают свой: tray — ``bypass-tray``).
    """

    def __init__(self, user_agent: str = DEFAULT_USER_AGENT) -> None:
        self._user_agent = user_agent

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        request = urllib.request.Request(
            url, headers={"User-Agent": self._user_agent})
        try:
            with urllib.request.urlopen(request, timeout=timeout) as response:
                data = response.read(max_bytes + 1)
                # issue #3 ревью, H02: фактический статус — 204/206 не
                # подменяем на 200 (иначе ожидание 204 ложно отклоняется,
                # а ожидание 200 ложно выполняется).
                code = response.status
        except urllib.error.HTTPError as exc:
            # issue #3 ревью, H02: тело ошибки не теряем — иначе проверка
            # ``contains`` для ожидаемого кода ошибки невозможна.
            try:
                body = exc.read(max_bytes + 1)
            except OSError:
                body = b""
            return exc.code, body[:max_bytes]
        if len(data) > max_bytes:
            raise OSError(f"ответ больше {max_bytes} байт: {url}")
        return code, data


class SocketNet:
    """Порт Net: TCP-пробы сокетом + шлюз по умолчанию служебной командой.

    ``tcp_probe`` — чистый socket (кроссплатформенно); ``default_gateway`` —
    разбор вывода ``ip -4 route``/``route -n`` (POSIX) или ``route print``
    (Windows); при любой ошибке — ``None`` (ядро не падает).
    """

    def tcp_probe(self, host: str, port: int, *,
                  timeout: float = 5.0) -> int:
        started = time.monotonic()
        try:
            with socket.create_connection((host, port), timeout=timeout):
                pass
        except OSError:
            return -1
        return max(0, int((time.monotonic() - started) * 1000))

    def default_gateway(self) -> str | None:
        try:
            if os.name == "nt":
                return self._win_gateway()
            return self._posix_gateway()
        except (OSError, ValueError, subprocess.SubprocessError):
            return None

    @staticmethod
    def _run(cmd: list[str]) -> str:
        completed = subprocess.run(cmd, capture_output=True, text=True,
                                   timeout=_SERVICE_CMD_TIMEOUT)
        if completed.returncode != 0:
            raise ValueError(f"команда {cmd[0]} вернула "
                             f"{completed.returncode}")
        return completed.stdout

    def _posix_gateway(self) -> str | None:
        # основная команда: ip (iproute2); при отказе — фолбэк route -n
        # (net-tools): любая ошибка одной не отменяет проверку другой
        try:
            tokens = self._run(["ip", "-4", "route", "show",
                                "default"]).split()
            for index, token in enumerate(tokens):
                if token == "via" and index + 1 < len(tokens):
                    return tokens[index + 1]
        except (OSError, ValueError, subprocess.SubprocessError):
            pass
        try:
            for line in self._run(["route", "-n"]).splitlines():
                parts = line.split()
                if len(parts) >= 2 and parts[0] == "0.0.0.0" \
                        and "UG" in line:
                    return parts[1]
        except (OSError, ValueError, subprocess.SubprocessError):
            pass
        return None

    def _win_gateway(self) -> str | None:
        for line in self._run(["route", "print", "0.0.0.0"]).splitlines():
            parts = line.split()
            if len(parts) >= 3 and parts[0] == "0.0.0.0" \
                    and parts[1] == "0.0.0.0":
                return parts[2]
        return None


class SubprocessProcess:
    """Порт Process: запуск/остановка через subprocess.

    ``kill_exact_path`` — ТОЛЬКО по точному пути исполняемого файла
    (урок bypass-omarchy 4.0.12: убийство по имени задевает чужие
    процессы): POSIX — сверка ``/proc/<pid>/exe`` + SIGTERM; Windows —
    PowerShell Get-CimInstance по точному ExecutablePath + Stop-Process.
    Платформенные адаптеры могут переопределить нативными механизмами.
    """

    def run(self, argv: list[str], *,
            timeout: float | None = None) -> tuple[int, str, str]:
        """Синхронный запуск: (код, stdout, stderr). По таймауту —
        ``subprocess.TimeoutExpired`` (решение о реакции — на вызывающем)."""
        completed = subprocess.run(argv, capture_output=True, text=True,
                                   timeout=timeout)
        return completed.returncode, completed.stdout, completed.stderr

    def start(self, argv: list[str]) -> int:
        """Фоновый запуск, возврат PID."""
        return subprocess.Popen(argv).pid

    def kill_exact_path(self, path: Path) -> bool:
        """Убить процессы с ТОЧНЫМ путём exe; True — убит хотя бы один."""
        if os.name == "nt":
            return self._win_kill_exact_path(path)
        return self._posix_kill_exact_path(path)

    def list_by_name(self, name: str) -> list[int]:
        """PID процессов с именем ``name`` (без убийства)."""
        if os.name == "nt":
            return self._win_list_by_name(name)
        return self._posix_list_by_name(name)

    @staticmethod
    def _posix_kill_exact_path(path: Path) -> bool:
        target = str(Path(path).resolve())
        killed = False
        for entry in Path("/proc").iterdir():
            if not entry.name.isdigit():
                continue
            try:
                exe = os.readlink(entry / "exe")
            except OSError:
                continue
            if exe != target and exe != target + " (deleted)":
                continue
            try:
                os.kill(int(entry.name), signal.SIGTERM)
                killed = True
            except OSError:
                pass
        return killed

    @staticmethod
    def _posix_list_by_name(name: str) -> list[int]:
        # comm — basename исполняемого файла, обрезан ядром до 15 символов
        base = Path(str(name)).name
        pids: list[int] = []
        for entry in Path("/proc").iterdir():
            if not entry.name.isdigit():
                continue
            try:
                comm = (entry / "comm").read_text().strip()
            except OSError:
                continue
            if comm and (comm == base or comm == str(name)):
                pids.append(int(entry.name))
        return pids

    @staticmethod
    def _win_kill_exact_path(path: Path) -> bool:
        target = str(Path(path))
        base = Path(target).name
        script = (
            "Get-CimInstance Win32_Process -Filter \"Name='{}'\" | "
            "Where-Object {{ $_.ExecutablePath -eq '{}' }} | "
            "ForEach-Object {{ Stop-Process -Id $_.ProcessId -Force; "
            "$_.ProcessId }}"
        ).format(base.replace("'", "''"), target.replace("'", "''"))
        completed = subprocess.run(
            ["powershell", "-NoProfile", "-Command", script],
            capture_output=True, text=True, timeout=_WIN_CMD_TIMEOUT)
        return bool(completed.stdout.strip())

    @staticmethod
    def _win_list_by_name(name: str) -> list[int]:
        completed = subprocess.run(
            ["tasklist", "/FI", f"IMAGENAME eq {name}", "/FO", "CSV", "/NH"],
            capture_output=True, text=True, timeout=_WIN_CMD_TIMEOUT)
        pids: list[int] = []
        for row in csv.reader(io.StringIO(completed.stdout)):
            if len(row) >= 2 and row[1].strip().isdigit():
                pids.append(int(row[1].strip()))
        return pids


class LoggingNotify:
    """Порт Notify в журнал: ядро не рисует UI, приложение маршрутизирует
    уведомления в свой канал (трей/бар)."""

    def __init__(self, logger_name: str = "bypass_manager.notify") -> None:
        self._log = logging.getLogger(logger_name)

    def info(self, text: str) -> None:
        self._log.info(text)

    def warn(self, text: str) -> None:
        self._log.warning(text)


@contextlib.contextmanager
def _os_file_lock(fd: int):
    """Исключительная блокировка дескриптора файла между процессами (F03).

    Windows — ``msvcrt.locking`` (байтовый диапазон, повтор до 10 с), POSIX —
    ``fcntl.flock``. Блокировка снимается в ``finally``.
    """
    if os.name == "nt":
        import msvcrt
        msvcrt.locking(fd, msvcrt.LK_LOCK, 1)
        try:
            yield
        finally:
            try:
                msvcrt.locking(fd, msvcrt.LK_UNLCK, 1)
            except OSError:
                pass
    else:
        import fcntl
        fcntl.flock(fd, fcntl.LOCK_EX)
        try:
            yield
        finally:
            fcntl.flock(fd, fcntl.LOCK_UN)


class FileSecretsStore:
    """Порт SecretsStore: JSON-файл через Fs-порт. Значения ядро не логирует;
    на POSIX файл хранится с режимом 0600. Битый файл — честная ошибка
    (молча сбрасывать секреты нельзя)."""

    # Аудит d5d0ed4, F03 (повторный аудит 57cf174): блокировка цикла
    # чтения-изменения-замены — на УРОВНЕ ПУТИ, а не экземпляра. Два
    # экземпляра на одном файле имели разные ``threading.Lock`` и затирали
    # запись друг друга (оставался один ключ при двух успешных put); на
    # Windows параллельная замена давала ещё и PermissionError.
    # Аудит 80dec1f, F03: ``threading.Lock`` покрывает только потоки одного
    # процесса. Два НЕЗАВИСИМЫХ процесса читали файл до записи и оба put
    # завершались успехом, сохраняя один ключ. Цикл защищён также
    # межпроцессной блокировкой пути (``<файл>.lock``): msvcrt на Windows,
    # flock на POSIX — на весь чтение-изменение-запись.
    _path_locks: dict[str, threading.Lock] = {}
    _locks_guard = threading.Lock()

    @classmethod
    def _lock_for(cls, path: Path) -> threading.Lock:
        key = str(Path(path).resolve())
        with cls._locks_guard:
            lock = cls._path_locks.get(key)
            if lock is None:
                lock = threading.Lock()
                cls._path_locks[key] = lock
            return lock

    def __init__(self, fs: Any, path: Path) -> None:
        self._fs = fs
        self._path = Path(path)
        self._lock = self._lock_for(self._path)

    @contextlib.contextmanager
    def _cross_process_lock(self):
        """Исключительная блокировка пути на весь цикл чтения-записи (F03).

        Отдельный файл-блокировка ``<файл>.lock`` — основной файл заменяется
        целиком, поэтому блокировать его дескриптор ненадёжно. Если каталог
        только что создан и блокировку взять нельзя, цикл остаётся под
        внутрипроцессной блокировкой (деградация без сбоя записи).
        """
        lock_path = self._path.with_name(self._path.name + ".lock")
        fd: int | None = None
        try:
            lock_path.parent.mkdir(parents=True, exist_ok=True)
            fd = os.open(str(lock_path), os.O_RDWR | os.O_CREAT, 0o600)
        except OSError:
            fd = None
        if fd is None:
            yield
            return
        try:
            with _os_file_lock(fd):
                yield
        finally:
            os.close(fd)

    def _load(self) -> dict[str, str]:
        if not self._fs.exists(self._path):
            return {}
        try:
            data = json.loads(self._fs.read_text(self._path))
        except ValueError as exc:
            raise ValueError(f"файл секретов повреждён: {self._path}") \
                from exc
        if not isinstance(data, dict):
            raise ValueError(f"файл секретов повреждён: {self._path}")
        return {str(key): str(value) for key, value in data.items()}

    def put(self, key: str, value: str) -> None:
        with self._lock, self._cross_process_lock():
            data = self._load()
            data[str(key)] = str(value)
            self._fs.write_text(self._path,
                                json.dumps(data, ensure_ascii=False,
                                           sort_keys=True) + "\n")
            if os.name != "nt":
                try:
                    os.chmod(self._path, 0o600)
                except OSError:
                    pass

    def get(self, key: str) -> str | None:
        with self._lock, self._cross_process_lock():
            return self._load().get(str(key))


# ---- ОС-независимые адаптеры протоколов (перенесены из platforms/linux, 5C) -
#
# Механизмы без платформенной специфики: опрос шлюза (SocketNet.default_gateway
# диспетчеризуется по ОС) и установка компонентов по манифесту (ComponentInstaller
# фаза 1). Платформенные обёртки/наследники — в ``platforms.linux``/``windows``.


class GatewayPollingWatch:
    """Протокол ``NetworkWatch``: опрос шлюза daemon-потоком.

    ``on_change(callback)`` подписывает и запускает поток (идемпотентно);
    первый опрос считает текущим состоянием и тоже передаётся подписчику,
    дальше — только изменения. Ошибка ``gateway_fn`` пропускает тик (поток
    жив), ошибка callback глотается (поток наблюдателя не убивает баг
    подписчика). ``stop()`` — вне протокола: остановка потока.
    """

    def __init__(self, *, gateway_fn: Callable[[], str | None] | None = None,
                 interval: float = 5.0) -> None:
        self._gateway_fn = gateway_fn or SocketNet().default_gateway
        self._interval = max(0.01, float(interval))
        self._callback: Callable[[str | None], None] | None = None
        self._thread: threading.Thread | None = None
        self._stop_event = threading.Event()
        self._lock = threading.Lock()

    def on_change(self, callback: Callable[[str | None], None]) -> None:
        with self._lock:
            self._callback = callback
            if self._thread is not None and self._thread.is_alive():
                return
            self._stop_event.clear()
            self._thread = threading.Thread(
                target=self._loop, name="bm-net-watch", daemon=True)
            self._thread.start()

    def stop(self) -> None:
        self._stop_event.set()
        thread = self._thread
        if thread is not None and thread.is_alive():
            thread.join(timeout=self._interval + 1.0)

    def _loop(self) -> None:
        last: Any = object()  # сентинел: первый тик всегда «изменение»
        while not self._stop_event.wait(self._interval):
            try:
                current = self._gateway_fn()
            except Exception:  # noqa: BLE001 — тик пропускаем, поток жив
                continue
            if current == last:
                continue
            last = current
            callback = self._callback
            if callback is None:
                continue
            try:
                callback(current)
            except Exception:  # noqa: BLE001 — баг подписчика не убивает поток
                pass


class ManifestComponentInstaller:
    """Протокол ``Installer``: установка/удаление файлов релизов манифеста.

    ``install_component`` — ``ComponentInstaller`` фаза 1 (загрузка → sha256 ДО
    публикации → staging → атомарный rename → бэкап, лок-сериализация):
    адаптер только переводит ``ManifestError`` в честный ``(False, причина)``
    протокола. ``remove_component`` — честное удаление опубликованного файла
    по имени из манифеста (``is_safe_file_name`` ДО удаления — подменённый
    манифест не уведёт удаление за пределы целевого каталога).
    Пакетные/системные компоненты — дело shell-части приложений.
    """

    def __init__(self, manifest: dict, *, http: Http, fs: Fs,
                 locks: Locks, target_dir: Path,
                 platform_key: str) -> None:
        self._manifest = manifest
        self._fs = fs
        self._target = Path(target_dir)
        self._platform_key = platform_key
        self._installer = ComponentInstaller(
            manifest, http=http, fs=fs, locks=locks)

    def install_component(self, name: str) -> tuple[bool, str]:
        """Установить компонент; ``(True, путь)`` или ``(False, причина)``."""
        try:
            result = self._installer.install(name, self._platform_key,
                                             self._target)
        except ManifestError as exc:
            return (False, str(exc))
        return (True, str(result.get("file") or ""))

    def remove_component(self, name: str) -> bool:
        """Удалить опубликованный файл компонента.

        True — файл удалён или отсутствовал (цель достигнута); False —
        компонент/имя файла неразрешимы или удаление не удалось.
        """
        file_name = self._file_name(name)
        if file_name is None:
            return False
        try:
            self._fs.remove(self._target / file_name, missing_ok=True)
        except OSError:
            return False
        return True

    def _file_name(self, name: str) -> str | None:
        """Имя файла компонента из манифеста; небезопасное — None."""
        component = (self._manifest.get("components") or {}).get(name)
        if not isinstance(component, dict):
            return None
        if "file" in component:
            file_name = str(component.get("file") or "").strip()
        elif "assets" in component:
            asset = (component.get("assets") or {}).get(self._platform_key)
            if not isinstance(asset, dict):
                return None
            file_name = str(asset.get("file") or "").strip()
        else:
            return None
        if not file_name or not is_safe_file_name(file_name):
            return None
        return file_name
