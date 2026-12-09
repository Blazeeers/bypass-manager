"""Сборка агента: шина событий, задачи, API и цикл supervisor в одном процессе.

``bin/omavpn-agent`` создаёт :class:`AgentServer` и держит процесс до сигнала.
Тестам удобнее собрать :class:`~omavpn_core.api.JsonRpcServer` с ``Api``
напрямую, но и ``AgentServer`` можно поднять в потоке.
"""

from __future__ import annotations

import os
from pathlib import Path

from .api import Api, JsonRpcServer, default_socket_path
from .events import EventBus
from .jobs import JobManager
from .supervisor import DEFAULT_REFRESH, Supervisor

__all__ = ["AgentServer"]


class AgentServer:
    """Один агент: ``supervisor`` пишет state, ``api`` отвечает на сокете."""

    def __init__(
        self,
        root: str | os.PathLike[str] | None = None,
        *,
        socket_path: str | os.PathLike[str] | None = None,
        refresh: float = DEFAULT_REFRESH,
        status_enabled: bool = True,
        health_enabled: bool = True,
        traffic_enabled: bool = True,
        dry_run: bool = True,
        actions: dict | None = None,
    ) -> None:
        self.root = root
        self.bus = EventBus()
        self.jobs = JobManager(self.bus)
        self.supervisor = Supervisor(
            root,
            bus=self.bus,
            jobs=self.jobs,
            refresh=refresh,
            status_enabled=status_enabled,
            health_enabled=health_enabled,
            traffic_enabled=traffic_enabled,
            dry_run=dry_run,
            actions=actions,
        )
        self.api = Api(root, bus=self.bus, jobs=self.jobs, supervisor=self.supervisor)
        self.socket_path = (
            Path(socket_path) if socket_path is not None else default_socket_path(root)
        )
        self.rpc = JsonRpcServer(self.api, self.socket_path)

    # --- жизненный цикл ---------------------------------------------------
    def start(self) -> "AgentServer":
        """Поднять сокет и цикл. При ошибке сокета цикл не запускается."""
        # Сокет — замок от второго экземпляра, и его надо занять раньше
        # первого тика supervisor: тот сразу пишет общий state.json. Иначе
        # второй агент успевает перезаписать снимок до отказа «уже слушает».
        self.rpc.start()
        try:
            self.supervisor.start()
        except Exception:
            self.rpc.stop()
            raise
        return self

    def stop(self) -> None:
        """Аккуратное завершение: сначала сокет (клиенты), затем цикл."""
        self.rpc.stop()
        self.supervisor.stop()
        self.bus.close()

    def serve_forever(self) -> None:
        """Блокироваться до остановки сервера из другого потока/сигнала."""
        if not self.rpc.running:
            self.start()
        self.rpc.serve_forever()

    @property
    def running(self) -> bool:
        return self.rpc.running
