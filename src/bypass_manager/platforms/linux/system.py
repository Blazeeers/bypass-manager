"""Системные адаптеры Linux (PLAN.md §7/§16, фаза 5, подшаг 5B).

* ``NoopSystemProxy`` — на Linux нет глобального прокси: адаптер честно
  возвращает «не применимо», ядро не падает (PLAN §7);
* ``PkexecElevation`` — элевация одним запросом (pkexec/sudo). Политика
  omarchy «pkexec не зовём из автоциклов — человек жмёт кнопку» сохраняется
  на вызывающей стороне (fsm/auto-loop не зовёт); адаптер даёт механизм;
* ``GatewayPollingWatch`` — перенесён в ``platforms.common`` (5C: механизм
  ОС-независим); здесь re-export для совместимости импортов;
* ``LinuxProcesses`` — протокол ``Processes`` на /proc-механике
  ``common.SubprocessProcess`` (урок bypass-omarchy 4.0.12: убийство
  только по точному пути exe).
"""

from __future__ import annotations

import subprocess
from collections.abc import Callable, Sequence
from typing import Any

from bypass_manager.platforms.common import (
    SubprocessProcess,
)


def _run_command(command: Sequence[str], timeout: float):
    """Точка запуска служебной команды (pkexec/sudo) — шов для тестов."""
    return subprocess.run(
        [str(item) for item in command],
        capture_output=True, text=True, timeout=max(0.1, float(timeout)),
    )


class NoopSystemProxy:
    """Системный прокси на Linux — не применимо (PLAN §7/§16).

    ``False`` здесь означает «не применимо / не установлено», а не «ошибка»:
    глобального прокси у Linux-сесси нет, ядру достаточно честного отказа.
    """

    def enable(self, host: str, port: int) -> bool:
        return False

    def disable(self) -> bool:
        return False

    def is_ours(self) -> bool:
        return False


class PkexecElevation:
    """Элевация действием: ``pkexec <cmd>`` (единый запрос) или ``sudo -n``.

    ``commands`` — карта действие → argv (прикладной слой подключает свои
    команды при внедрении). Неизвестное действие — ``False`` без вызова.
    ``sudo_mode=True`` — ``sudo -n`` (неинтерактивно: без кэша — отказ).
    """

    def __init__(self, commands: dict[str, Sequence[str]] | None = None, *,
                 sudo_mode: bool = False, timeout: float = 120.0,
                 runner: Callable[[list, float], Any] | None = None) -> None:
        self._commands = {str(key): list(value)
                          for key, value in (commands or {}).items()}
        self._sudo_mode = sudo_mode
        self._timeout = timeout
        self._runner = runner or _run_command

    def elevate(self, action: str) -> bool:
        """True — пользователь подтвердил и действие выполнено."""
        command = self._commands.get(str(action or ""))
        if not command:
            return False
        prefix = ["sudo", "-n"] if self._sudo_mode else ["pkexec"]
        argv = prefix + [str(item) for item in command]
        try:
            done = self._runner(argv, self._timeout)
        except (OSError, subprocess.SubprocessError, ValueError):
            return False
        return bool(done.returncode == 0)


class LinuxProcesses(SubprocessProcess):
    """Протокол ``Processes`` на Linux: /proc-механика из ``common``.

    ``kill_exact_path`` — только точный путь exe (``/proc/<pid>/exe``,
    ветка «(deleted)»), SIGTERM; ``list_by_name`` — ``/proc/<pid>/comm``.
    Урок bypass-omarchy 4.0.12 (убийство по имени задевает чужие процессы)
    вшит в базовую реализацию; нативные переопределения — по мере внедрения.
    """
