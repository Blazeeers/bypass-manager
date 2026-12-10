"""Элевация Windows (PLAN.md §7, фаза 5, подшаг 5C).

Достоверное изъятие tray ``actions.py``: ``_shell_execute`` (``ShellExecuteW``
с ``"runas"`` — единый UAC-запрос), ``_elevate`` (успех — код > 32; код 5
SE_ERR_ACCESSDENIED бывает транзиентным — повторы ``attempts=3``,
``delay=0.8``), ``_elevate_batch`` (временный .bat с командами: ShellExecuteW
с длинной ``cmd /c "…&…"`` иногда возвращает 5 и ничего не делает, элевация
самого .bat надёжнее; файл НЕ удаляется сразу — ShellExecute асинхронный,
старые .bat вычищаются при следующем вызове, ``BATCH_STALE_SECONDS=120``).

Шов ``shell_execute_fn(args, cwd) -> int`` — подмена для контрактных тестов;
дефолт — ``ctypes.windll.shell32.ShellExecuteW`` (только Windows; на других
ОС честно ``False`` — UAC понятие Windows, на Linux есть ``PkexecElevation``).
"""

from __future__ import annotations

import os
import subprocess
import tempfile
import time
from collections.abc import Callable, Sequence
from pathlib import Path

#: Код «принято» ShellExecuteW: больше 32 — успех (tray ``_elevate``).
SHELL_SUCCESS_CODE = 32
#: Сколько живёт временный .bat, пока его не заберёт elevated-процесс (tray).
BATCH_STALE_SECONDS = 120.0
#: Префикс временных .bat (в tray — ``bypass-tray-elev-``).
BATCH_PREFIX = "bypass-manager-elev-"


class UacElevation:
    """Элевация действием: UAC-запуск (``runas``) напрямую или через .bat.

    ``commands`` — карта действие → argv. Вызывающий обязан проверить
    фактическое состояние после успеха: команда могла отработать даже при
    «неудачном» коде (докстринг tray ``_elevate``).
    """

    def __init__(self, commands: dict[str, Sequence[str]] | None = None, *,
                 shell_execute_fn: Callable[[list, str | None], int] | None = None,
                 batch_dir: Path | None = None,
                 attempts: int = 3, delay: float = 0.8,
                 sleep_fn: Callable[[float], None] | None = None) -> None:
        self._commands = {str(key): [str(item) for item in value]
                          for key, value in (commands or {}).items()}
        self._shell_execute = shell_execute_fn or self._default_shell_execute
        self._batch_dir = Path(batch_dir) if batch_dir is not None else None
        self._attempts = max(1, int(attempts))
        self._delay = max(0.0, float(delay))
        self._sleep = sleep_fn or time.sleep

    def _default_shell_execute(self, args: list, cwd: str | None) -> int:
        """``ShellExecuteW(None, "runas", exe, params, cwd, 1)`` (tray)."""
        if os.name != "nt":
            return 0  # честно: UAC — понятие Windows
        import ctypes
        params = subprocess.list2cmdline(args[1:])
        try:
            return int(ctypes.windll.shell32.ShellExecuteW(
                None, "runas", args[0], params, cwd, 1))
        except Exception:  # noqa: BLE001 — windll недоступен: отказ
            return 0

    def elevate(self, action: str) -> bool:
        """True — пользователь подтвердил UAC и запуск принят."""
        command = self._commands.get(str(action or ""))
        if not command:
            return False
        return self.elevate_command(command)

    def elevate_command(self, argv: Sequence[str]) -> bool:
        """UAC-запуск с повтором (tray ``_elevate``): успех — код > 32."""
        if not argv:
            return False
        last = 0
        for attempt in range(self._attempts):
            try:
                last = int(self._shell_execute([str(a) for a in argv], None))
            except Exception:  # noqa: BLE001 — сбой ShellExecute: отказ
                last = 0
            if last > SHELL_SUCCESS_CODE:
                return True
            if attempt < self._attempts - 1:
                self._sleep(self._delay)
        return False

    def elevate_batch(self, lines: Sequence[str]) -> bool:
        """Элевация временного .bat со списком команд (tray ``_elevate_batch``).

        Файл не удаляется сразу (ShellExecute асинхронный); старые .bat
        вычищаются при следующем вызове.
        """
        path: Path | None = None
        try:
            directory = self._batch_dir or Path(tempfile.gettempdir())
            self._cleanup_stale_batches(directory)
            directory.mkdir(parents=True, exist_ok=True)
            handle_fd, name = tempfile.mkstemp(
                prefix=BATCH_PREFIX, suffix=".bat", dir=str(directory))
            path = Path(name)
            with os.fdopen(handle_fd, "w", encoding="utf-8",
                           newline="") as stream:
                stream.write("@echo off\r\n")
                for line in lines:
                    stream.write(str(line).replace("\r", " ")
                                 .replace("\n", " ") + "\r\n")
            return self.elevate_command([str(path)])
        except (OSError, ValueError):
            if path is not None:
                try:
                    path.unlink(missing_ok=True)
                except OSError:
                    pass
            return False

    def _cleanup_stale_batches(self, directory: Path) -> None:
        """Удаляет старые ``bypass-manager-elev-*.bat``; ошибки игнорируются
        (паттерн tray ``_cleanup_stale_batches``)."""
        now = time.time()
        try:
            files = list(directory.glob(f"{BATCH_PREFIX}*.bat"))
        except OSError:
            return
        for path in files:
            try:
                if now - path.stat().st_mtime <= BATCH_STALE_SECONDS:
                    continue
                path.unlink()
            except OSError:
                pass
