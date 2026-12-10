"""TUN-адаптер Windows (PLAN.md §7, фаза 5, подшаг 5C).

Источник паттерна — вендоренный bypass-tray ``tun.py``: state-файл с pid,
``_process_alive`` (в tray — psutil), остановка tun2socks — psutil, затем
``taskkill /f /pid`` запасным путём (``tun.py:621``). Адаптер зеркалит
механику: state-файл ``{"pid", "started"}``, жизнь процесса швом
``alive_fn`` (дефолт: nt — ``tasklist`` по pid, POSIX — ``/proc``),
остановка швом ``terminate`` (дефолт: nt — ``taskkill /f /pid``, POSIX —
SIGTERM: тестопригодность на Linux). Адаптер wintun/маршруты/DNS
(``tun.py``: ``_adapter_exists``/``_set_address``/``_add_route``/``_set_dns``)
— оркестрация приложения, здесь не дублируется (подключение на внедрении).
"""

from __future__ import annotations

import json
import os
import signal
import subprocess
import time
from collections.abc import Callable, Sequence
from pathlib import Path
from typing import Any

from bypass_manager.platforms.windows.services import (
    _decode,
    _default_runner,
)

#: Таймаут служебных команд (tasklist/taskkill) в секундах.
PROCESS_TIMEOUT = 15.0


def _default_alive(pid: int, runner: Callable[[list, float], Any]) -> bool:
    """Живость процесса: POSIX — ``/proc``; nt — ``tasklist`` по pid."""
    if pid <= 0:
        return False
    if os.name == "nt":
        try:
            done = runner(["tasklist", "/FI", f"PID eq {pid}", "/NH"],
                          PROCESS_TIMEOUT)
        except (OSError, subprocess.SubprocessError, ValueError):
            return False
        out = _decode(getattr(done, "stdout", None))
        return str(pid) in out and "No tasks" not in out
    return Path(f"/proc/{pid}").exists()


class Tun2SocksTun:
    """Протокол ``Tun``: tun2socks+wintun по state-файловому образцу tray.

    ``start`` — запуск ``run_argv`` (полная командная строка с
    tun2socks.exe — дело приложения; ``bin_dir``-разрешение tray) и запись
    state-файла; живой pid — идемпотентный успех. ``stop`` — сигнал живому
    pid швом ``terminate``; «уже не работает» — успех. ``status`` — жизнь
    процесса по state-файлу. Генерация конфига, wintun-адаптер, маршруты и
    DNS — оркестрация приложения (``tun.py``), адаптер их не дублирует.
    """

    def __init__(self, *, state_path: Path,
                 run_argv: Sequence[str] | None = None,
                 popen: Callable[[list], Any] | None = None,
                 terminate: Callable[[int], None] | None = None,
                 alive_fn: Callable[[int], bool] | None = None,
                 runner: Callable[[list, float], Any] | None = None,
                 reload_fn: Callable[[], None] | None = None) -> None:
        self._state_path = Path(state_path)
        self._run_argv = list(run_argv) if run_argv is not None else None
        self._popen = popen or subprocess.Popen
        self._runner = runner or _default_runner
        self._terminate = terminate
        self._alive_fn = alive_fn
        self._reload = reload_fn

    def _alive(self, pid: int) -> bool:
        if self._alive_fn is not None:
            return bool(self._alive_fn(pid))
        return _default_alive(pid, self._runner)

    def _default_terminate(self, pid: int) -> None:
        if self._terminate is not None:
            self._terminate(pid)
            return
        if os.name == "nt":
            done = self._runner(["taskkill", "/f", "/pid", str(pid)],
                                PROCESS_TIMEOUT)
            if getattr(done, "returncode", 1) != 0:
                raise OSError(f"taskkill /f /pid {pid} не сработал")
            return
        os.kill(pid, signal.SIGTERM)

    def _read_state(self) -> dict:
        try:
            data = json.loads(self._state_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return {}
        return data if isinstance(data, dict) else {}

    def _pid(self) -> int | None:
        try:
            pid = int(self._read_state().get("pid") or 0)
        except (TypeError, ValueError):
            return None
        return pid if pid > 0 else None

    def start(self) -> bool:
        """Запустить tun2socks; живой pid из state — идемпотентный успех."""
        pid = self._pid()
        if pid is not None and self._alive(pid):
            return True
        if self._run_argv is None:
            return False  # командная строка не задана: звать нечего
        try:
            process = self._popen(self._run_argv)
        except (OSError, ValueError):
            return False
        new_pid = int(getattr(process, "pid", 0) or 0)
        if new_pid > 0:
            try:
                self._state_path.parent.mkdir(parents=True, exist_ok=True)
                self._state_path.write_text(
                    json.dumps({"pid": new_pid, "started": time.time()}),
                    encoding="utf-8")
            except OSError:
                pass  # процесс запущен; state не записан — статус без pid
        return True

    def stop(self) -> bool:
        """Остановить tun2socks: сигнал живому pid; «уже не работает» — успех."""
        pid = self._pid()
        if pid is None:
            return True
        if self._alive(pid):
            try:
                self._default_terminate(pid)
            except (OSError, subprocess.SubprocessError):
                return False
        try:
            self._state_path.unlink(missing_ok=True)
        except OSError:
            pass
        return True

    def status(self) -> dict:
        """Состояние туннеля: жизнь процесса по state-файлу."""
        pid = self._pid()
        alive = pid is not None and self._alive(pid)
        return {"running": bool(alive),
                "pid": pid if alive else None,
                "state": str(self._state_path)}

    def refresh_anti_loop(self) -> None:
        """Обновить анти-цикл после смены маршрутов.

        Пересборка маршрутов/DNS — дело приложения (``tun.py``); адаптер
        зовёт инъектированный ``reload_fn``, если задан, иначе no-op.
        """
        if self._reload is not None:
            self._reload()
