"""Платформенные протоколы адаптеров (PLAN.md §7).

Первый этап — только сигнатуры и докстринги. Список выведен из
инвентаризации побочных эффектов (docs/inventory/side-effects.md):
протоколы не задаются сверху вниз. Ядро вызывает ТОЛЬКО эти протоколы и
порты (``core.services.ports``); тесты ядра подсовывают фейковые адаптеры.

Отличие от v1: протокол ``Tray`` заменён на ``Shell`` — на Linux нет
трея, там бар (Quickshell) через события агента (правка issue #1, P1).
"""

from __future__ import annotations

from pathlib import Path
from typing import Protocol, runtime_checkable


@runtime_checkable
class Services(Protocol):
    """Служебные процессы обхода: sc.exe (Windows) / systemctl (Linux)."""

    def start(self, name: str) -> bool:
        """Запустить службу/юнит; True — запущена."""
        ...

    def stop(self, name: str) -> bool:
        ...

    def restart(self, name: str) -> bool:
        ...

    def state(self, name: str) -> str:
        """Состояние: ``running``/``stopped``/``unknown``."""
        ...


@runtime_checkable
class DpiBypass(Protocol):
    """Обход DPI: winws2+WinDivert-служба / zapret2-юнит + nfqueue-скрипты."""

    def install(self) -> tuple[bool, str]:
        """Установить: (True/False, сообщение); детали платформенные."""
        ...

    def start(self, strategy: str) -> bool:
        ...

    def stop(self) -> bool:
        ...

    def strategy(self) -> str:
        """Текущая стратегия или пустая строка."""
        ...


@runtime_checkable
class Tun(Protocol):
    """TUN: tun2socks+wintun (Windows) / sing-box (Linux)."""

    def start(self) -> bool:
        ...

    def stop(self) -> bool:
        ...

    def status(self) -> dict:
        """Состояние туннеля (детали — в CONTRACT.md фазы 5)."""
        ...

    def refresh_anti_loop(self) -> None:
        """Обновить анти-цикл после смены маршрутов."""
        ...


@runtime_checkable
class SystemProxy(Protocol):
    """Системный прокси: реестр HKCU (Windows) / no-op (Linux).

    На Linux глобального прокси нет: адаптер возвращает «не применимо»,
    ядро не падает.
    """

    def enable(self, host: str, port: int) -> bool:
        ...

    def disable(self) -> bool:
        ...

    def is_ours(self) -> bool:
        """Установлен ли прокси НАМИ (чужие настройки не трогаем)."""
        ...


@runtime_checkable
class Elevation(Protocol):
    """Элевация: UAC (Windows) / pkexec+sudo с одним запросом (Linux)."""

    def elevate(self, action: str) -> bool:
        """True — пользователь подтвердил и действие выполнено."""
        ...


@runtime_checkable
class Shell(Protocol):
    """Оболочка пользователя: трей (Windows pystray) / бар (Linux Quickshell)."""

    def show(self) -> None:
        ...

    def hide(self) -> None:
        ...

    def update_icon(self, icon_key: str) -> None:
        """Сменить иконку по ключу состояния (детали — CONTRACT.md)."""
        ...

    def update_menu(self, menu: list[dict]) -> None:
        """Обновить меню/панель списком пунктов."""
        ...


@runtime_checkable
class NetworkWatch(Protocol):
    """Наблюдение за сетью: опрос шлюза (Windows) / NM-dispatcher (Linux)."""

    def on_change(self, callback) -> None:
        """Подписаться на изменения сети."""
        ...


@runtime_checkable
class Processes(Protocol):
    """Процессы платформы: запуск/остановка системных инструментов.

    Убийство — только по точному пути exe; taskkill/sc stop допустимы
    только внутри платформенного адаптера.
    """

    def kill_exact_path(self, path: Path) -> bool:
        ...

    def list_by_name(self, name: str) -> list[int]:
        ...


@runtime_checkable
class Installer(Protocol):
    """Установка компонентов поверх core.services.manifest (фаза 1)."""

    def install_component(self, name: str) -> tuple[bool, str]:
        ...

    def remove_component(self, name: str) -> bool:
        ...
