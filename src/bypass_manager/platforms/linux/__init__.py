"""Адаптеры Linux из bypass-omarchy 4.1.2 (PLAN.md §7, фаза 5, подшаг 5B).

Протоколы ``platforms/base.py`` на linux-механиках: systemctl-сервисы
(``SystemdServices``), zapret2+стратегия (``Zapret2DpiBypass``), sing-box
по pid-файлу (``SingBoxTun``), no-op системный прокси (``NoopSystemProxy``),
элевация pkexec/sudo (``PkexecElevation``), опрос шлюза (``GatewayPollingWatch``),
процессы /proc (``LinuxProcesses``), установка по манифесту
(``ManifestComponentInstaller``). Кроссплатформенная база портов —
``platforms.common`` (подшаг 5A).

Швы адаптеров (``runner``/``popen``/``terminate``/``environ``/``reload_fn``/
``gateway_fn``) — точки подмены для контрактных тестов: реальные systemctl/
sing-box/pkexec тесты не зовут. Интеграция с приложением (омархи-агент,
shell-часть установки) — шаги внедрения фазы 5.
"""

from bypass_manager.platforms.linux.installer import ManifestComponentInstaller
from bypass_manager.platforms.linux.services import (
    SingBoxTun,
    SystemdServices,
    Zapret2DpiBypass,
)
from bypass_manager.platforms.linux.system import (
    GatewayPollingWatch,
    LinuxProcesses,
    NoopSystemProxy,
    PkexecElevation,
)

__all__ = [
    "GatewayPollingWatch",
    "LinuxProcesses",
    "ManifestComponentInstaller",
    "NoopSystemProxy",
    "PkexecElevation",
    "SingBoxTun",
    "SystemdServices",
    "Zapret2DpiBypass",
]
