"""Установка компонентов Linux поверх ``core.services.manifest`` (5B).

``install_component`` — ``ComponentInstaller`` фаза 1 (загрузка → sha256 ДО
публикации → staging → атомарный rename → бэкап, лок-сериализация): адаптер
только переводит ``ManifestError`` в честный ``(False, причина)`` протокола.

``remove_component`` — честное удаление опубликованного файла ассета из
манифеста (имя сверяется ``is_safe_file_name`` ДО удаления — подменённый
манифест не уведёт удаление за пределы целевого каталога; тот же урок, что
у установки). Пакетные/системные компоненты (zapret2 из AUR, sing-box) —
shell-часть omarchy: адаптер их не трогает.
"""

from __future__ import annotations

from pathlib import Path

from bypass_manager.core.domain.manifest import is_safe_file_name
from bypass_manager.core.services.manifest import ManifestError
from bypass_manager.core.services.manifest.installer import ComponentInstaller
from bypass_manager.core.services.ports import Fs, Http, Locks


class ManifestComponentInstaller:
    """Протокол ``Installer``: установка/удаление файлов релизов манифеста."""

    def __init__(self, manifest: dict, *, http: Http, fs: Fs,
                 locks: Locks, target_dir: Path,
                 platform_key: str) -> None:
        self._manifest = manifest
        self._fs = fs
        self._target = Path(target_dir)
        self._platform_key = platform_key
        self._installer = ComponentInstaller(
            manifest, http=http, fs=fs, locks=locks)

    def install_component(self, name: str) -> tuple[bool, str]:
        """Установить компонент; ``(True, путь)`` или ``(False, причина)``."""
        try:
            result = self._installer.install(name, self._platform_key,
                                             self._target)
        except ManifestError as exc:
            return (False, str(exc))
        return (True, str(result.get("file") or ""))

    def remove_component(self, name: str) -> bool:
        """Удалить опубликованный файл компонента.

        True — файл удалён или отсутствовал (цель достигнута); False —
        компонент/имя файла неразрешимы или удаление не удалось.
        """
        file_name = self._file_name(name)
        if file_name is None:
            return False
        try:
            self._fs.remove(self._target / file_name, missing_ok=True)
        except OSError:
            return False
        return True

    def _file_name(self, name: str) -> str | None:
        """Имя файла компонента из манифеста; небезопасное — None."""
        component = (self._manifest.get("components") or {}).get(name)
        if not isinstance(component, dict):
            return None
        if "file" in component:
            file_name = str(component.get("file") or "").strip()
        elif "assets" in component:
            asset = (component.get("assets") or {}).get(self._platform_key)
            if not isinstance(asset, dict):
                return None
            file_name = str(asset.get("file") or "").strip()
        else:
            return None
        if not file_name or not is_safe_file_name(file_name):
            return None
        return file_name
