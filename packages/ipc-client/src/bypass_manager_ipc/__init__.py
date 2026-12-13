"""Самостоятельный клиент IPC v1 демона bypass-manager.

Пакет не импортирует ядро ``bypass_manager``: он держит собственную копию
констант протокола (``protocol``) и работает с демоном по JSON-RPC 2.0.

Пример::

    from bypass_manager_ipc import IpcClient

    client = IpcClient("~/.local/share/bypass-manager/default")
    client.connect()
    snapshot = client.call("state.get")
    client.close()
"""

from __future__ import annotations

from . import protocol
from .client import IpcClient
from .errors import CoreOfflineError, IpcClientError
from .transport import ClientConnection, read_endpoint

__all__ = [
    "IpcClient",
    "IpcClientError",
    "CoreOfflineError",
    "ClientConnection",
    "read_endpoint",
    "protocol",
]

__version__ = "0.1.0"
