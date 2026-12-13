"""Системный прокси Windows (PLAN.md §7, фаза 5, подшаг 5C).

Достоверное изъятие tray ``xray.set_system_proxy``: реестр HKCU Internet
Settings (права администратора не нужны); ``own = "host:port"``; бэкап
пишется ОДИН РАЗ и только для чужих настроек (файл ``backup_path`` — в tray
``proxy_backup.json`` рядом с конфигом; существующий не перезаписываем —
иначе повторный «включить» запомнил бы уже наш прокси); ``disable`` —
«не наш» прокси не трогаем, бэкап возвращаем, если пользовательских
настроек с тех пор не касались; ``ProxyOverride`` (список обхода строится
из маршрутов — политика приложения) — адаптер принимает параметр
``override``; уведомление Windows об изменении — шов ``refresh_fn``
(tray ``_refresh_wininet``: ``InternetSetOptionW`` SETTINGS_CHANGED+REFRESH).

``winreg`` — ленивый импорт (модуль только Windows, паттерн tray); шов
``winreg_module`` — подмена для контрактных тестов на любой ОС.
"""

from __future__ import annotations

import json
from collections.abc import Callable
from pathlib import Path
from typing import Any

#: Ветка реестра Internet Settings (копия tray ``_INTERNET_SETTINGS``).
KEY_PATH = r"Software\Microsoft\Windows\CurrentVersion\Internet Settings"
#: Порт по умолчанию (копия tray ``xray.DEFAULT_PORT``).
DEFAULT_PORT = 10818

_KEYS = ("ProxyEnable", "ProxyServer", "ProxyOverride")


class RegistrySystemProxy:
    """Протокол ``SystemProxy`` на реестре HKCU (семантика tray ``xray.py``).

    ``enable(host, port)`` — свой прокси ``"host:port"``: бэкап чужих
    значений (один раз), ``ProxyEnable=1``, ``ProxyServer=own``,
    ``ProxyOverride`` — если передан. ``disable()`` — чужой прокси не
    трогаем; свой — возвращаем бэкап (если пользовательских настроек с тех
    пор не касались) или просто выключаем. ``is_ours()`` — включён ли
    НАШ прокси (чужие настройки не считаем своими). Ошибки реестра —
    честный ``False``.
    """

    def __init__(self, *, host: str = "127.0.0.1",
                 port: int = DEFAULT_PORT,
                 backup_path: Path | None = None,
                 key_path: str = KEY_PATH,
                 winreg_module: Any | None = None,
                 refresh_fn: Callable[[], None] | None = None) -> None:
        self._host = host
        self._port = int(port)
        self._backup_path = Path(backup_path) if backup_path is not None \
            else None
        self._key_path = key_path
        self._winreg_module = winreg_module
        self._refresh = refresh_fn
        self._last_own: str | None = None
        self._memory_backup: dict | None = None

    # ------------------------------------------------------------------ швы

    def _winreg(self) -> Any:
        if self._winreg_module is not None:
            return self._winreg_module
        import winreg  # только Windows; ленивый импорт — паттерн tray
        return winreg

    def _refresh_wininet(self) -> None:
        if self._refresh is None:
            return
        try:
            self._refresh()
        except Exception:  # noqa: BLE001 — уведомление Windows best effort
            pass

    # ----------------------------------------------------------------- own

    def _own(self, host: str | None = None, port: int | None = None) -> str:
        host_part = host or self._host
        port_part = self._port if port is None else int(port)
        return f"{host_part}:{port_part}"

    # -------------------------------------------------------------- бэкапы

    def _load_backup(self) -> dict | None:
        if self._backup_path is None:
            return self._memory_backup
        try:
            data = json.loads(self._backup_path.read_text(encoding="utf-8"))
        except (OSError, ValueError):
            return None
        return data if isinstance(data, dict) else None

    def _store_backup(self, values: dict) -> None:
        if self._backup_path is None:
            self._memory_backup = dict(values)
            return
        try:
            self._backup_path.parent.mkdir(parents=True, exist_ok=True)
            self._backup_path.write_text(
                json.dumps(values, ensure_ascii=False), encoding="utf-8")
        except (OSError, ValueError):
            pass  # бэкап не записан — включение всё равно выполним (честно)

    def _drop_backup(self) -> None:
        self._memory_backup = None
        if self._backup_path is not None:
            try:
                self._backup_path.unlink(missing_ok=True)
            except OSError:
                pass

    # ------------------------------------------------------- реестр: чтение

    def _read_values(self, key: Any) -> dict:
        """Текущие ProxyEnable/ProxyServer/ProxyOverride (tray
        ``_read_proxy_values``); отсутствующие значения — ``None``."""
        winreg = self._winreg()
        values: dict = {}
        for name in _KEYS:
            try:
                values[name] = winreg.QueryValueEx(key, name)[0]
            except OSError:
                values[name] = None
        return values

    def _write_values(self, key: Any, values: dict) -> None:
        """Пишет значения (tray ``_write_proxy_values``); ``None`` —
        отсутствовавшие значения удаляются."""
        winreg = self._winreg()
        kinds = {"ProxyEnable": winreg.REG_DWORD, "ProxyServer": winreg.REG_SZ,
                 "ProxyOverride": winreg.REG_SZ}
        for name, value in values.items():
            if name not in kinds:
                continue
            if value is None:
                try:
                    winreg.DeleteValue(key, name)
                except OSError:
                    pass
            else:
                winreg.SetValueEx(key, name, 0, kinds[name], value)

    def _server(self, key: Any) -> str:
        try:
            current, _kind = self._winreg().QueryValueEx(key, "ProxyServer")
        except OSError:
            return ""
        return str(current or "").strip()

    def _check_manual_change(self, key: Any) -> None:
        """Аудит c2dbaa8, F08: ручная смена завершает период владения.

        Если текущий сервер не наш и не тот, что записан в бэкапе, —
        пользователь вручную сменил прокси: прежний период владения закончен,
        бэкап устарел (помнит сервер до смены). Сбрасываем его, чтобы
        следующее включение запомнило актуальный внешний прокси, а не
        устаревшую копию (иначе откат вернул бы прежний corpA и потерял
        последнюю внешнюю настройку corpB).
        """
        backup = self._load_backup()
        if backup is None:
            return
        own = self._last_own or self._own()
        server = self._server(key)
        saved_server = str(backup.get("ProxyServer") or "").strip()
        if server and server != own and server != saved_server:
            self._drop_backup()
            self._last_own = None

    # ------------------------------------------------------------ протокол

    def enable(self, host: str, port: int, *,
               override: str | None = None) -> bool:
        """Включить системный прокси ``host:port`` (только HKCU)."""
        own = self._own(host, port)
        try:
            winreg = self._winreg()
            with winreg.CreateKeyEx(
                    winreg.HKEY_CURRENT_USER, self._key_path, 0,
                    winreg.KEY_SET_VALUE | winreg.KEY_QUERY_VALUE) as key:
                # Аудит c2dbaa8, F08: ручная смена прокси завершает прежний
                # период владения — устаревший бэкап сбрасывается, и новое
                # включение запоминает актуальный внешний прокси.
                self._check_manual_change(key)
                if self._server(key) != own and self._load_backup() is None:
                    self._store_backup(self._read_values(key))
                winreg.SetValueEx(key, "ProxyEnable", 0, winreg.REG_DWORD, 1)
                winreg.SetValueEx(key, "ProxyServer", 0, winreg.REG_SZ, own)
                if override is not None:
                    winreg.SetValueEx(key, "ProxyOverride", 0,
                                      winreg.REG_SZ, str(override))
        except OSError:
            return False
        self._last_own = own
        self._refresh_wininet()
        return True

    def disable(self) -> bool:
        """Выключить: чужой прокси не трогаем; свой — бэкап или выключение."""
        try:
            winreg = self._winreg()
            with winreg.CreateKeyEx(
                    winreg.HKEY_CURRENT_USER, self._key_path, 0,
                    winreg.KEY_SET_VALUE | winreg.KEY_QUERY_VALUE) as key:
                # Аудит c2dbaa8, F08: ручная смена завершает период владения —
                # устаревший бэкап сбрасывается, чужой прокси не трогаем.
                self._check_manual_change(key)
                own = self._last_own or self._own()
                if self._server(key) != own:
                    return True  # не наш прокси (или его нет) — не трогаем
                backup = self._load_backup()
                saved_server = str((backup or {}).get("ProxyServer") or "") \
                    .strip()
                if backup is not None and saved_server != own:
                    self._write_values(key, backup)
                    self._drop_backup()
                else:
                    self._drop_backup()
                    winreg.SetValueEx(key, "ProxyEnable", 0,
                                      winreg.REG_DWORD, 0)
                    try:
                        winreg.DeleteValue(key, "ProxyServer")
                    except OSError:
                        pass
        except OSError:
            return False
        self._last_own = None
        self._refresh_wininet()
        return True

    def is_ours(self) -> bool:
        """Установлен ли прокси НАМИ (чужие настройки не трогаем)."""
        own = self._last_own or self._own()
        try:
            winreg = self._winreg()
            with winreg.OpenKey(winreg.HKEY_CURRENT_USER, self._key_path,
                                0, winreg.KEY_QUERY_VALUE) as key:
                enabled = int(self._read_values(key).get("ProxyEnable") or 0)
                server = self._server(key)
        except OSError:
            return False
        return enabled == 1 and server == own
