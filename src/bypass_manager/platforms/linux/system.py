"""Системные адаптеры Linux (PLAN.md §7/§16, фаза 5, подшаг 5B).

* ``NoopSystemProxy`` — на Linux нет глобального прокси: адаптер честно
  возвращает «не применимо», ядро не падает (PLAN §7);
* ``PkexecElevation`` — элевация одним запросом (pkexec/sudo). Политика
  omarchy «pkexec не зовём из автоциклов — человек жмёт кнопку» сохраняется
  на вызывающей стороне (fsm/auto-loop не зовёт); адаптер даёт механизм;
* ``GatewayPollingWatch`` — наблюдение за сетью опросом шлюза (PLAN §7:
  «опрос шлюза / NM-dispatcher»; NM-хуки omarchy ставит shell-часть —
  python-механизм здесь опрос);
* ``LinuxProcesses`` — протокол ``Processes`` на /proc-механике
  ``common.SubprocessProcess`` (урок bypass-omarchy 4.0.12: убийство
  только по точному пути exe).
"""

from __future__ import annotations

import subprocess
import threading
from collections.abc import Callable, Sequence
from typing import Any

from bypass_manager.platforms.common import SocketNet, SubprocessProcess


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


class GatewayPollingWatch:
    """Наблюдение за сетью: daemon-поток опрашивает шлюз и зовёт callback.

    ``on_change(callback)`` подписывает и запускает поток (идемпотентно);
    первый опрос считает текущим состоянием и тоже передаётся подписчику,
    дальше — только изменения. Ошибка ``gateway_fn`` пропуск тика (поток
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


class LinuxProcesses(SubprocessProcess):
    """Протокол ``Processes`` на Linux: /proc-механика из ``common``.

    ``kill_exact_path`` — только точный путь exe (``/proc/<pid>/exe``,
    ветка «(deleted)»), SIGTERM; ``list_by_name`` — ``/proc/<pid>/comm``.
    Урок bypass-omarchy 4.0.12 (убийство по имени задевает чужие процессы)
    вшит в базовую реализацию; нативные переопределения — по мере внедрения.
    """
