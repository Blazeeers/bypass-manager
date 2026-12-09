"""Установка компонента через порты: загрузка → sha256 → staging → атомарная
публикация (PLAN.md §5.4, §5.5, фаза 1).

Границы (docs/decisions.md, D-014): файловая публикация ОДНОГО ассета.
Распаковка архивов (xray zip, sing-box tar.gz) и переключение комплекта
(бинарник + гео-базы через junction/symlink) — забота платформенных
адаптеров (фаза 5). Ядро гарантирует: sha256 сверяется ДО публикации,
обрыв записи не оставляет полуправого файла, параллельные запуски
сериализованы локом, прежний файл сохраняется бэкапом, занятый файл —
честный отказ без убийства процессов.
"""

from __future__ import annotations

from pathlib import Path

from bypass_manager.core.domain.manifest import (
    asset_url,
    is_safe_file_name,
    verify_sha256,
)
from bypass_manager.core.services.ports import Fs, Http, Locks

from .errors import ManifestError

#: Сообщение для компонентов, которые ядровым загрузчиком не ставятся
#: (форма windows/linux-подсловарей): установка платформенная (фаза 5).
#: С шага B ядро ставит формы ``assets`` и ``file`` (zapret, zapret2,
#: refilter — D-018); платформенная форма остаётся для будущего.
_PLATFORM_FORM_MESSAGE = "установка платформенная — ядро ставит только файлы релизов"

#: Суффикс временного файла публикации. Стaging живёт В ТОМ ЖЕ каталоге,
#: что и цель: rename атомарен только в пределах одной ФС (§5.4).
_PART_SUFFIX = ".part"

#: Потолок размера ассета: дефолт порта Http (512 КБ) рассчитан на
#: подписки, а архивы компонентов — десятки мегабайт.
MAX_ASSET_BYTES = 256 * 1024 * 1024


class ComponentInstaller:
    """Ставит один компонент манифеста через порты Http/Fs/Locks."""

    def __init__(self, manifest: dict, *, http: Http, fs: Fs,
                 locks: Locks) -> None:
        self._manifest = manifest
        self._http = http
        self._fs = fs
        self._locks = locks

    def install(self, name: str, platform_key: str, target: Path) -> dict:
        """Скачать ассет компонента и атомарно опубликовать в
        ``target/<file>``; успех — ``{"ok": True, ...}``, любая неудача —
        ManifestError с русским текстом причины, прежний файл цел.
        """
        component = (self._manifest.get("components") or {}).get(name)
        if component is None:
            raise ManifestError(
                f"компонент «{name}» не найден в манифесте")
        if "assets" in component:
            asset = (component.get("assets") or {}).get(platform_key)
            if asset is None:
                raise ManifestError(
                    f"компонент «{name}»: нет ассета для "
                    f"«{platform_key}»")
            # Имя файла и хеш проверяем ДО сети и до построения URL:
            # подменённый манифест не должен уводить запись за пределы
            # целевого каталога, а голый ValueError из asset_url —
            # просочиться наружу вместо ManifestError с контекстом.
            file_name = str(asset.get("file") or "").strip()
            expected = str(asset.get("sha256") or "").strip()
            url_source = asset
        elif "file" in component:
            # Одиночный файл релиза (шаг B: refilter, zapret2).
            file_name = str(component.get("file") or "").strip()
            expected = str(component.get("sha256") or "").strip()
            url_source = {"file": file_name}
        else:
            raise ManifestError(
                f"компонент «{name}»: {_PLATFORM_FORM_MESSAGE}")
        pinned = str(component.get("pinned") or "").strip()
        if not pinned or pinned == "TODO":
            raise ManifestError(
                f"компонент «{name}» недоступен: версия не закреплена "
                f"в манифесте (§5.2)")
        if not is_safe_file_name(file_name):
            raise ManifestError(
                f"компонент «{name}»: небезопасное имя файла "
                f"«{file_name}» в манифесте — нужно простое имя без пути")
        if not expected or expected == "TODO":
            raise ManifestError(
                f"компонент «{name}» недоступен: sha256 не сверен "
                f"(чек-лист §5.2.1)")
        url = asset_url(component, url_source)

        lock_key = f"manifest:{name}"
        if not self._locks.acquire(lock_key):
            raise ManifestError(
                f"обновление «{name}» уже выполняется другим процессом")
        try:
            return self._download_publish(name, pinned, file_name,
                                          expected, url, target)
        finally:
            self._locks.release(lock_key)

    def _download_publish(self, name: str, pinned: str, file_name: str,
                          expected: str, url: str, target: Path) -> dict:
        staging = target / (file_name + _PART_SUFFIX)
        final = target / file_name
        try:
            code, data = self._http.get(url, timeout=120.0,
                                        max_bytes=MAX_ASSET_BYTES)
        except OSError as exc:
            raise ManifestError(f"не удалось скачать {url}: {exc}") from exc
        if code != 200:
            raise ManifestError(f"{url} вернул HTTP {code}")
        if not verify_sha256(data, expected):
            # Хеш сверяется ДО публикации (§5.5.3): чужой/битый файл
            # на диск цели не попадает вообще.
            raise ManifestError(
                f"sha256 не совпал для «{file_name}» — файл не установлен")
        try:
            self._fs.mkdir(target, parents=True)
            self._fs.write_bytes(staging, data)
            backed_up = False
            if self._fs.exists(final):
                # Прежний рабочий комплект сохраняем до замены (§5.4.4).
                self._fs.backup(final, limit=3)
                backed_up = True
            self._fs.rename(staging, final)
        except OSError as exc:
            # Занятый файл или нет прав (Windows, §5.4.5): отказ с причиной;
            # процесс не убиваем, staging убираем, старый файл цел.
            try:
                self._fs.remove(staging)
            except OSError:
                pass
            raise ManifestError(
                f"не удалось установить «{file_name}»: {exc}") from exc
        return {
            "ok": True,
            "component": name,
            "pinned": pinned,
            "file": str(final),
            "bytes": len(data),
            "backup": backed_up,
        }
