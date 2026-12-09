"""Память стратегии zapret по сети (Ф4b): только чтение.

Модуль отвечает на вопрос «какая стратегия zapret уже подобрана для этой
сети», не выполняя ни одной команды. Источник — файлы root-таймера
``zapret-autotune``: ``/var/lib/zapret-autotune/<key>.strategy`` (0444, читаются
пользователем). Ключ сети повторяет запасной вариант ``net_key()`` из
``bin/omavpn-guard``/``bin/bypass-status``: ``net-<iface>-<mac|шлюз>``, где MAC
берётся из ARP для шлюза (на Wi-Fi так же, как у guard), иначе — MAC самого
интерфейса. Если вызывающий уже знает ключ (его отдаёт zapret в статусе, там
может быть ``wifi-<ssid>``), он передаёт его в :func:`snapshot` как ``key=``.

Изоляция: при заданном ``OMAVPN_ROOT`` (или ``root=``) рабочая папка стратегий —
``<root>/zapret-autotune``; иначе — ``/var/lib/zapret-autotune``. Ничего не
создаётся и не пишется: отсутствие файла, каталога или прав — обычный результат
``source="none"``, а не исключение.
"""

from __future__ import annotations

import os
import time
from pathlib import Path
from typing import Any

from . import paths

__all__ = [
    "AUTOTUNE_DIR",
    "autotune_dir",
    "wan_iface",
    "net_key",
    "strategy_for",
    "snapshot",
]

#: Системный каталог стратегий (в песочнице заменяется на ``<root>/zapret-autotune``).
AUTOTUNE_DIR = Path("/var/lib/zapret-autotune")

#: Интерфейсы, которые не считаем внешними.
_TUNNEL_PREFIXES = ("tun", "tap", "tailscale", "omavpn", "vpn", "wg")
#: Символы, допустимые в имени файла стратегии (как ``tr -c 'A-Za-z0-9._-'``).
_SAFE_CHARS = frozenset(
    "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789._-"
)
#: Где лежат сведения об интерфейсах и маршрутах в Linux.
SYSFS_NET = Path("/sys/class/net")
PROC_ROUTE = Path("/proc/net/route")
PROC_ARP = Path("/proc/net/arp")


def autotune_dir(root: str | os.PathLike[str] | None = None) -> Path:
    """Каталог стратегий: ``<root>/zapret-autotune`` в песочнице, иначе системный."""
    if root is not None or os.environ.get("OMAVPN_ROOT", "").strip():
        return paths.root(root) / "zapret-autotune"
    return AUTOTUNE_DIR


def _read_text(path: Path) -> str:
    """Прочитать маленький файл; любая ошибка — пустая строка."""
    try:
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def _sanitize(value: str) -> str:
    return "".join(ch if ch in _SAFE_CHARS else "_" for ch in value)


def _is_tunnel(iface: str) -> bool:
    name = iface.lower()
    return any(name.startswith(prefix) for prefix in _TUNNEL_PREFIXES)


def _is_wireless(iface: str, sysfs: Path) -> bool:
    """Wi-Fi определяем по префиксу имени или каталогу ``wireless`` в sysfs."""
    return iface.startswith(("wl", "wlan")) or (sysfs / iface / "wireless").exists()


def _hex_to_ip(value: str) -> str:
    """``0101A8C0`` → ``192.168.1.1`` (порядок байт в ``/proc/net/route``)."""
    text = value.strip()
    if len(text) != 8:
        return ""
    try:
        octets = [int(text[index : index + 2], 16) for index in (6, 4, 2, 0)]
    except ValueError:
        return ""
    if not any(octets):
        return ""
    return ".".join(str(part) for part in octets)


def _default_route(
    route_file: str | os.PathLike[str] = PROC_ROUTE,
) -> tuple[str, str]:
    """Первый внешний маршрут по умолчанию: ``(iface, gateway)``."""
    for line in _read_text(Path(route_file)).splitlines():
        fields = line.split()
        if len(fields) < 3 or fields[1] != "00000000":
            continue
        iface = fields[0]
        if _is_tunnel(iface):
            continue
        return iface, _hex_to_ip(fields[2])
    return "", ""


def _arp_mac(
    ip: str,
    arp_file: str | os.PathLike[str] = PROC_ARP,
) -> str:
    """MAC из ``/proc/net/arp`` для IP (тем же способом, что guard)."""
    if not ip:
        return ""
    for line in _read_text(Path(arp_file)).splitlines():
        fields = line.split()
        if len(fields) >= 4 and fields[0] == ip:
            mac = fields[3].strip().lower()
            if len(mac) == 17 and mac.count(":") == 5:
                return mac
    return ""


def _iface_mac(iface: str, sysfs: str | os.PathLike[str] = SYSFS_NET) -> str:
    if not iface:
        return ""
    mac = _read_text(Path(sysfs) / iface / "address").strip().lower()
    return mac if len(mac) == 17 and mac.count(":") == 5 else ""


def wan_iface(
    *,
    sysfs: str | os.PathLike[str] = SYSFS_NET,
    route_file: str | os.PathLike[str] = PROC_ROUTE,
) -> str:
    """Внешний интерфейс: из маршрута по умолчанию, иначе первый Wi-Fi."""
    iface, _ = _default_route(route_file)
    if iface:
        return iface
    base = Path(sysfs)
    try:
        names = sorted(entry.name for entry in base.iterdir())
    except OSError:
        return ""
    for name in names:
        if name == "lo" or _is_tunnel(name):
            continue
        if _is_wireless(name, base):
            return name
    return ""


def net_key(
    iface: str | None = None,
    *,
    sysfs: str | os.PathLike[str] = SYSFS_NET,
    route_file: str | os.PathLike[str] = PROC_ROUTE,
    arp_file: str | os.PathLike[str] = PROC_ARP,
) -> str:
    """Ключ сети в том же виде, что ``net_key()`` guard (``net-iface-mac``).

    Если MAC шлюза узнать не удалось, берём MAC самого интерфейса, затем сам
    шлюз. Пустой интерфейс — пустой ключ: выдумывать сеть нельзя.
    """
    selected = iface if iface is not None else wan_iface(sysfs=sysfs, route_file=route_file)
    if not selected:
        return ""
    _, gateway = _default_route(route_file)
    mac = _arp_mac(gateway, arp_file) if gateway else ""
    if not mac:
        mac = _iface_mac(selected, sysfs)
    if not mac:
        mac = gateway
    return _sanitize(f"net-{selected}-{mac or 'unknown'}")


def _strategy_info(
    key: str,
    *,
    root: str | os.PathLike[str] | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Прочитать ``<key>.strategy`` и вернуть стратегию, источник и возраст."""
    result: dict[str, Any] = {
        "strategy": "",
        "source": "none",
        "age": None,
        "path": None,
        "error": "",
    }
    if not key:
        return result
    path = autotune_dir(root) / f"{key}.strategy"
    result["path"] = str(path)
    try:
        stat = path.stat()
    except FileNotFoundError:
        result["error"] = "not_found"
        return result
    except OSError as exc:
        result["error"] = f"{type(exc).__name__}: {exc}"
        return result
    text = _read_text(path)
    parts = text.split()
    strategy = parts[0] if parts else ""
    moment = time.time() if now is None else float(now)
    result["strategy"] = strategy
    result["source"] = "autotune" if strategy else "none"
    result["age"] = max(0, int(moment - stat.st_mtime))
    if not strategy:
        result["error"] = "empty"
    return result


def strategy_for(
    key: str,
    *,
    root: str | os.PathLike[str] | None = None,
) -> str:
    """Стратегия для ключа или ``""``, если файла нет/не читается."""
    return _strategy_info(key, root=root)["strategy"]


def snapshot(
    root: str | os.PathLike[str] | None = None,
    *,
    iface: str | None = None,
    key: str | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Снимок памяти сети: ``{key, iface, strategy, source, age}``.

    ``key`` можно передать готовым (например, из ``state.zapret.net_key``);
    иначе он вычисляется из интерфейса. Функция никогда не бросает исключений
    из-за отсутствия файла или прав.
    """
    selected_iface = iface if iface is not None else wan_iface()
    selected_key = key if key is not None else net_key(selected_iface or None)
    info = _strategy_info(selected_key, root=root, now=now)
    return {
        "key": selected_key,
        "iface": selected_iface,
        "strategy": info["strategy"],
        "source": info["source"],
        "age": info["age"],
    }
