"""Процессы Windows (PLAN.md §7, фаза 5, подшаг 5C).

``WindowsProcesses`` — протокол ``Processes`` на ветках nt базовой
``common.SubprocessProcess``: ``kill_exact_path`` — PowerShell
``Get-CimInstance Win32_Process`` по точному ``ExecutablePath`` +
``Stop-Process`` (убийство по имени не допустимо — урок bypass-omarchy
4.0.12); ``list_by_name`` — ``tasklist`` CSV.

Дополнительно вне протокола — ``kill_pid``: паттерн tray ``tun.py``
(остановка tun2socks — поиск pid, затем ``taskkill /f /pid`` как путь
остановки; в tray запасной — psutil, затем taskkill).
"""

from __future__ import annotations

import subprocess
from collections.abc import Callable
from typing import Any

from bypass_manager.platforms.common import SubprocessProcess
from bypass_manager.platforms.windows.services import _default_runner


class WindowsProcesses(SubprocessProcess):
    """Протокол ``Processes`` на Windows: PowerShell/tasklist-механика."""

    def kill_pid(self, pid: int, *,
                 runner: Callable[[list, float], Any] | None = None) -> bool:
        """Остановить процесс по уже найденному pid: ``taskkill /f /pid``.

        pid должен быть найден поиском по точному пути/имени вызывающим —
        «слепое» убийство по одному имени здесь не предоставляется
        (урок 4.0.12).
        """
        if pid <= 0:
            return False
        run = runner or _default_runner
        try:
            done = run(["taskkill", "/f", "/pid", str(int(pid))], 15.0)
        except (OSError, subprocess.SubprocessError, ValueError):
            return False
        return bool(getattr(done, "returncode", 1) == 0)
