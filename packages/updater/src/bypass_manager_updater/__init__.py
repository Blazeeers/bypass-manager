"""Самостоятельный обновлятор bypass-manager: транзакционное обновление.

Пакет не импортирует ядро ``bypass_manager``: он запускается при отсутствующем
или повреждённом каталоге действующего ядра и координируется с демоном через
IPC (``core.prepare_update``/``commit_update``/``abort_update``).

Цикл установки (план §5): ``checking → staging → draining → backed_up →
switching → verifying → committed``; сбой после ``draining`` — откат
(``rolling_back → rolled_back``).
"""

from __future__ import annotations

from .coordinator import DaemonCoordinator, IpcDaemonCoordinator, NullCoordinator
from .phases import PHASES
from .policy import UpdatePolicy
from .releases import Release, ReleaseSource, SimulatedReleaseSource
from .updater import Transaction, UpdateError, Updater

#: Версия API обновлятора (согласуется в ``updater.hello``).
UPDATER_API_VERSION = 1

__all__ = [
    "Updater",
    "UpdateError",
    "UpdatePolicy",
    "Release",
    "ReleaseSource",
    "SimulatedReleaseSource",
    "DaemonCoordinator",
    "IpcDaemonCoordinator",
    "NullCoordinator",
    "Transaction",
    "PHASES",
    "UPDATER_API_VERSION",
]

__version__ = "0.1.0"
