"""Сервисные адаптеры Windows (PLAN.md §7, фаза 5, подшаг 5C).

Источники паттернов — вендоренный bypass-tray v2.0.3.1 ``actions.py``:
вызовы ``sc.exe`` и OEM-декодирование вывода (``_run_capture``/``_decode`` —
cp866 на русской Windows, урок cp1252), состояния службы (``service_state``:
RUNNING/STOPPED/PENDING), элевация UAC (``_elevate``/``_elevate_batch`` —
механизм в ``elevation.py``).

Швы (``runner``/``elevate_fn``/``is_admin_fn``) — точки подмены контрактных
тестов: реальные sc.exe/UAC тесты не зовут. Реальная платформа — CI windows.
"""

from __future__ import annotations

import os
import subprocess
from collections.abc import Callable, Sequence
from typing import Any

#: Флаг «без окна консоли» (копия tray actions.py; на POSIX допустим только 0
#: — creationflags вне Windows subprocess отклоняет).
CREATE_NO_WINDOW = 0x08000000 if os.name == "nt" else 0

#: Таймаут sc.exe: это команда, а не служба (паттерн tray ``_run_capture``).
SERVICE_TIMEOUT = 30.0
#: Таймаут установочной команды (паттерн 5B: AUR-сборка может быть долгой).
INSTALL_TIMEOUT = 900.0


def _decode(raw: bytes | None) -> str:
    """Декодирует вывод консольных программ (копия tray ``actions._decode``).

    ``sc.exe``/``tasklist`` печатают в OEM-кодировке консоли (cp866 на
    русской Windows), поэтому ``text=True`` падает с UnicodeDecodeError.
    Свойство оригинала побайтово сохранено: cp866 — полная однобайтовая
    кодовая страница, цепочка utf-8 → cp866 → cp1251 → replace практически
    никогда не доходит до хвоста (мусор декодируется как cp866, не падая).
    """
    if not raw:
        return ""
    for encoding in ("utf-8", "cp866", "cp1251"):
        try:
            return raw.decode(encoding)
        except UnicodeDecodeError:
            continue
    return raw.decode("utf-8", errors="replace")


def _default_runner(args: Sequence[str], timeout: float):
    """Точка запуска ``sc.exe`` (копия tray ``_run_capture``): capture без
    text (декодирование — ``_decode``), ``CREATE_NO_WINDOW``, ошибки — на
    вызывающем."""
    return subprocess.run(
        [str(item) for item in args],
        capture_output=True,
        timeout=max(0.1, float(timeout)),
        close_fds=True,
        creationflags=CREATE_NO_WINDOW,
    )


def _service_arg(name: Any) -> str:
    """Дешёвая защита аргумента службы: без пробелов, управляющих символов
    и ведущего дефиса — аргумент не попадёт в командную строку."""
    text = str(name or "").strip()
    if not text or text.startswith("-"):
        raise ValueError("имя службы пустое или начинается с дефиса")
    if any(ch.isspace() or ord(ch) < 32 or ord(ch) == 127 for ch in text):
        raise ValueError("имя службы не должно содержать пробелов и "
                         "управляющих символов")
    return text


class WindowsServices:
    """Протокол ``Services`` на ``sc.exe``: копия паттерна tray ``actions``.

    ``query`` — четыре состояния tray ``service_state`` (running/stopped/
    pending/absent); ``state`` — протокольное отображение (pending/absent →
    unknown). ``start``/``stop``/``restart`` — ``sc.exe`` через шов
    ``runner``; политика элевации (``is_admin_fn`` → напрямую, иначе
    ``elevate_fn``) — дело приложения: адаптер даёт механизм, оркестрация
    tray ``control_service`` (драйверы WinDivert, повторы, ожидание состояния)
    подключится на внедрении.
    """

    def __init__(self, *,
                 runner: Callable[[list, float], Any] | None = None,
                 elevate_fn: Callable[[list], bool] | None = None,
                 is_admin_fn: Callable[[], bool] | None = None,
                 timeout: float = SERVICE_TIMEOUT) -> None:
        self._runner = runner or _default_runner
        self._elevate_fn = elevate_fn
        self._is_admin_fn = is_admin_fn
        self._timeout = timeout

    def query(self, name: str) -> str:
        """Состояние службы: running/stopped/pending/absent (tray-паттерн)."""
        try:
            unit = _service_arg(name)
        except ValueError:
            return "absent"
        try:
            done = self._runner(["sc.exe", "query", unit], self._timeout)
        except (OSError, subprocess.SubprocessError, ValueError):
            return "absent"
        out = _decode(getattr(done, "stdout", None))
        if "RUNNING" in out:
            return "running"
        if "STOPPED" in out:
            return "stopped"
        if "PENDING" in out:
            return "pending"
        return "absent"

    def state(self, name: str) -> str:
        """Протокольное состояние: running/stopped/unknown."""
        queried = self.query(name)
        if queried == "running":
            return "running"
        if queried == "stopped":
            return "stopped"
        return "unknown"  # pending/absent — протокол знает три состояния

    def start(self, name: str) -> bool:
        return self._control("start", name)

    def stop(self, name: str) -> bool:
        return self._control("stop", name)

    def restart(self, name: str) -> bool:
        return self._control("restart", name)

    def _control(self, op: str, name: str) -> bool:
        try:
            unit = _service_arg(name)
        except ValueError:
            return False
        command = ["sc.exe", op, unit]
        if self._is_admin_fn is not None and self._is_admin_fn():
            return self._direct(command)
        if self._elevate_fn is not None:
            return bool(self._elevate_fn(command))
        return self._direct(command)

    def _direct(self, command: list) -> bool:
        try:
            done = self._runner(command, self._timeout)
        except (OSError, subprocess.SubprocessError, ValueError):
            return False
        return bool(getattr(done, "returncode", 1) == 0)


class WinwsDpiBypass:
    """Протокол ``DpiBypass``: служба zapret (winws2+WinDivert) + стратегия.

    tray: zapret — служба ``sc.exe`` (``status.ZAPRET_SERVICE = "zapret"``),
    стратегия — командная строка winws в ``general*.bat`` (``strategy.py``:
    извлечение/автоподбор — оркестрация приложения). Адаптер даёт механику:
    запуск/остановка службы + стратегия через швы ``strategy_reader``/
    ``strategy_writer``; установка — дело ``components.py``/приложения:
    по умолчанию честный отказ, шов ``install_command`` подключает команду.
    """

    DEFAULT_SERVICE = "zapret"

    def __init__(self, *, services: Any | None = None,
                 service_name: str = DEFAULT_SERVICE,
                 strategy_reader: Callable[[], str] | None = None,
                 strategy_writer: Callable[[str], bool] | None = None,
                 install_command: Sequence[str] | None = None,
                 install_timeout: float = INSTALL_TIMEOUT,
                 runner: Callable[[list, float], Any] | None = None) -> None:
        self._services = services or WindowsServices()
        self._service_name = service_name
        self._strategy_reader = strategy_reader
        self._strategy_writer = strategy_writer
        self._install_command = list(install_command) \
            if install_command else None
        self._install_timeout = install_timeout
        self._runner = runner or _default_runner

    def install(self) -> tuple[bool, str]:
        """Установить zapret. По умолчанию — честный отказ (установка
        платформенная: ``components.py``/installer приложения)."""
        if self._install_command is None:
            return (False, "установка zapret — дело приложения "
                           "(components/installer): адаптер даёт механику")
        try:
            done = self._runner(self._install_command, self._install_timeout)
        except (OSError, subprocess.SubprocessError, ValueError) as exc:
            return (False, f"{type(exc).__name__}: {exc}")
        if getattr(done, "returncode", 1) == 0:
            return (True, "установка zapret выполнена")
        out = _decode(getattr(done, "stderr", None)) \
            or _decode(getattr(done, "stdout", None))
        lines = out.strip().splitlines()
        detail = lines[0][:200] if lines \
            else f"код {getattr(done, 'returncode', 1)}"
        return (False, f"установка zapret не удалась: {detail}")

    def start(self, strategy: str) -> bool:
        """Запустить службу; непустая стратегия сначала сохраняется швом.

        Пустая стратегия — «запустить без смены стратегии». Формат строки
        winws длинный (командная строка из ``general*.bat``) — валидация
        дело шва ``strategy_writer`` (хранилище приложения). Шов не задан
        или записать не удалось — честный ``False`` (тихий запуск без
        стратегии хуже отказа).
        """
        text = str(strategy or "").strip()
        if text:
            if self._strategy_writer is None \
                    or not self._strategy_writer(text):
                return False
        return bool(self._services.start(self._service_name))

    def stop(self) -> bool:
        return bool(self._services.stop(self._service_name))

    def strategy(self) -> str:
        """Текущая стратегия швом ``strategy_reader`` или пустая строка."""
        if self._strategy_reader is None:
            return ""
        try:
            return str(self._strategy_reader() or "")
        except Exception:  # noqa: BLE001 — источник недоступен: «нет стратегии»
            return ""
