"""Адаптеры Windows из bypass-tray v2.0.3.1 (PLAN.md §7, фаза 5, подшаг 5C).

Протоколы ``platforms/base.py`` на windows-механиках: ``sc.exe``-сервисы
(``WindowsServices``), zapret-служба winws2+WinDivert со стратегией
(``WinwsDpiBypass``), tun2socks+wintun по state-файлу (``Tun2SocksTun``),
системный прокси HKCU с бэкапом чужих настроек (``RegistrySystemProxy``),
UAC-элевация ShellExecuteW runas + batch-режим (``UacElevation``),
процессы tasklist/PowerShell/taskkill (``WindowsProcesses``). ОС-независимые
адаптеры протоколов (``GatewayPollingWatch``/``ManifestComponentInstaller``)
живут в ``platforms.common`` (5C) и реэкспортируются здесь.

Швы адаптеров (``runner``/``elevate_fn``/``is_admin_fn``/``popen``/
``terminate``/``alive_fn``/``winreg_module``/``shell_execute_fn``/
``refresh_fn``) — точки подмены для контрактных тестов: реальные sc.exe/UAC/
winreg тесты не зовут (контрактные тесты с фейковой платформой, PLAN §9).
Реальная платформа — CI windows (прецедент issue #2). Протокол ``Shell``
(pystray-жизненный цикл приложения) — отложен до интеграции, как и
Quickshell на Linux (D-042): маппинг на UI-архитектуру приложения — дело
внедрения, не изъятия.
"""

from bypass_manager.platforms.common import (
    GatewayPollingWatch,
    ManifestComponentInstaller,
)
from bypass_manager.platforms.windows.elevation import UacElevation
from bypass_manager.platforms.windows.processes import WindowsProcesses
from bypass_manager.platforms.windows.proxy import RegistrySystemProxy
from bypass_manager.platforms.windows.services import (
    WindowsServices,
    WinwsDpiBypass,
)
from bypass_manager.platforms.windows.tun import Tun2SocksTun

__all__ = [
    "GatewayPollingWatch",
    "ManifestComponentInstaller",
    "RegistrySystemProxy",
    "Tun2SocksTun",
    "UacElevation",
    "WindowsProcesses",
    "WindowsServices",
    "WinwsDpiBypass",
]
