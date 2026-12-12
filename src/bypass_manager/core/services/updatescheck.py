"""Проверка обновлений компонентов/программ (5D.4, хвост D-034).

Решения — домен (``updates.py`` 4E: ``parse_release``/``strip_v``/
``is_newer``/``is_outdated``/``package_compare``); оркестрация — сервис:
загрузка релиза швом Http (URL-шаблон GitHub API — копия omarchy
``updater._GITHUB_LATEST``), кэш швом Fs (правила omarchy: период
``DEFAULT_HOURS`` 24 ч по умолчанию, сбойная проверка кэшируется короче —
``PARTIAL_TTL`` 600 с, «чтобы панель не сутки показывала „нет связи"
после одного таймаута»), ``partial``-флаг агрегата (часть источников не
проверилась — I/O). Сценарий PLAN §9 «частичный сбой GitHub» воспроизводится
фейковым Http-портом.

Что НЕ входит (задокументированные отложения): установка (скачивание/
распаковка/UAC/self_update) — платформенные адаптеры и внедрение (D-014:
распаковка архивов и комплект — адаптеры фазы 5; tray ``update_all`` и
install-половины приложений — прикладная оркестрация поверх
``ComponentInstaller``).
"""

from __future__ import annotations

import json
from collections.abc import Mapping
from pathlib import Path
from typing import Any

from bypass_manager.core.domain import updates as core_updates
from bypass_manager.core.services.ports import Clock, Fs, Http

#: URL-шаблон GitHub API (копия omarchy ``updater._GITHUB_LATEST``).
GITHUB_LATEST = "https://api.github.com/repos/{repo}/releases/latest"
#: Период проверки, часы (omarchy ``_DEFAULT_HOURS``).
DEFAULT_HOURS = 24.0
#: TTL сбойной проверки, секунды (omarchy ``PARTIAL_TTL``).
PARTIAL_TTL = 600.0
#: Имя файла кэша в каталоге состояния (omarchy ``updates.json``).
CACHE_FILENAME = "updates.json"
#: Таймаут/лимит загрузки релиза: JSON-small, не архив.
FETCH_TIMEOUT = 15.0
FETCH_MAX_BYTES = 1024 * 1024

#: Причины неудачной проверки (для ``outdated=None``).
REASON_FETCH = "не удалось загрузить релиз"
REASON_NO_ASSET = "релиз без подходящего архива (прерванная публикация)"
REASON_NO_RELEASE = "нет подходящего релиза (черновик/пререлиз)"


class UpdatesChecker:
    """Проверка «что устарело» поверх портов Http/Fs + шва Clock.

    ``check(repo, installed, kind)`` — один источник; ``kind``:
    ``"package"`` — пакетное сравнение (доменный ``is_outdated``:
    epoch/version/pkgrel — омарчи-механика pacman/AUR), ``"app"`` —
    версия программы (доменный ``is_newer`` — tray-кортежи) + проверка
    архива по точному имени (доменный ``parse_release`` — сценарий
    «прерванная публикация»: релиз без ``obhody-<version>.zip`` —
    честный ``outdated=None`` с причиной).
    """

    def __init__(self, *, http: Http, fs: Fs, clock: Clock,
                 cache_dir: Path | str, hours: float = DEFAULT_HOURS) -> None:
        self._http = http
        self._fs = fs
        self._clock = clock
        self._path = Path(cache_dir) / CACHE_FILENAME
        self._hours = max(0.0, float(hours))

    # -------------------------------------------------------------- загрузка

    def fetch_latest(self, repo: str) -> dict | None:
        """Сырой релиз GitHub API или ``None`` при любом сбое (частичный
        сбой GitHub — сценарий PLAN §9: HTTP-ошибка/битый JSON/нет тега)."""
        url = GITHUB_LATEST.format(repo=str(repo))
        try:
            code, body = self._http.get(url, timeout=FETCH_TIMEOUT,
                                        max_bytes=FETCH_MAX_BYTES)
        except OSError:
            return None
        if code != 200:
            return None
        try:
            data = json.loads(body)
        except ValueError:
            return None
        return data if isinstance(data, dict) else None

    # ----------------------------------------------------------------- кэш

    def _read_cache(self) -> dict | None:
        try:
            raw = self._fs.read_text(self._path)
        except (OSError, ValueError):
            return None
        try:
            data = json.loads(raw)
        except ValueError:
            return None  # битый кэш — честная перезагрузка, а не падение
        return data if isinstance(data, dict) else None

    def _write_cache(self, cache: dict) -> None:
        # best-effort: сбой кэша не роняет проверку (результат уже есть)
        try:
            self._fs.write_text(self._path,
                                json.dumps(cache, ensure_ascii=False,
                                           indent=2))
        except (OSError, ValueError):
            pass

    # --------------------------------------------------------------- проверка

    def check(self, repo: str, installed: str, *, kind: str = "package",
              force: bool = False) -> dict:
        """Проверка одного источника с кэшем (правила omarchy).

        Результат: ``{"outdated", "tag", "version", "reason", "cached"}``.
        ``outdated``: True/False — решение домена; ``None`` — проверить не
        вышло (``reason`` — причина). Кэш: свежая запись не перечитывается
        (период ``hours`` ч; сбойная — ``PARTIAL_TTL`` с); ``force=True`` —
        перечитать.
        """
        now = float(self._clock.now())
        # Решение зависит от installed и kind (issue #3 ревью, H05): ключ
        # кэша обязан их включать, иначе смена установленной версии (или
        # kind) возвращала бы из кэша решение, вычисленное для прежних
        # аргументов, — «обновлено/откат» в пределах TTL считались бы неверно.
        cache_key = f"{repo}\x1f{installed}\x1f{kind}"
        cache = self._read_cache() or {}
        entry = cache.get(cache_key)
        if isinstance(entry, dict) and not force:
            result = entry.get("result")
            if isinstance(result, dict):
                ttl = PARTIAL_TTL if result.get("outdated") is None \
                    else self._hours * 3600.0
                try:
                    at = float(entry.get("at") or 0.0)
                except (TypeError, ValueError):
                    at = 0.0
                if now - at < ttl:
                    return {**result, "cached": True}
        result = self._check_fresh(str(repo), installed, kind)
        cache[cache_key] = {"at": now, "result": result}
        self._write_cache(cache)
        return {**result, "cached": False}

    def _check_fresh(self, repo: str, installed: str, kind: str) -> dict:
        raw = self.fetch_latest(repo)
        if raw is None:
            return {"outdated": None, "tag": "", "version": "",
                    "reason": REASON_FETCH}
        if raw.get("draft") or raw.get("prerelease"):
            return {"outdated": None, "tag": "", "version": "",
                    "reason": REASON_NO_RELEASE}
        tag = str(raw.get("tag_name") or "").strip()
        version = core_updates.strip_v(tag)
        if not tag:
            return {"outdated": None, "tag": "", "version": "",
                    "reason": REASON_NO_RELEASE}
        if kind == "app":
            release = core_updates.parse_release(raw)
            if release is None:
                # прерванная публикация: тега нет или архив не по точному имени
                return {"outdated": None, "tag": tag, "version": version,
                        "reason": REASON_NO_ASSET if version else
                        REASON_NO_RELEASE}
            version = release["version"]
            return {"outdated": core_updates.is_newer(installed, version),
                    "tag": release["tag"], "version": version, "reason": ""}
        return {"outdated": core_updates.is_outdated(installed, version),
                "tag": tag, "version": version, "reason": ""}

    def check_all(self, sources: Mapping[str, Mapping[str, Any]]) -> dict:
        """Агрегат по источникам: ``{"results", "partial", "checked_at"}``.

        ``sources`` — ``{имя: {"repo", "installed", "kind"?}}``; ``partial``
        — хотя бы один источник не проверился (``outdated=None``) — флаг
        «частичный сбой GitHub» для панели.
        """
        results: dict[str, dict] = {}
        for name, source in (sources or {}).items():
            source = source if isinstance(source, Mapping) else {}
            # issue #3 ревью, H06: сбой одного источника (повреждённые
            # метаданные и т.п.) не должен обрывать агрегат — источник
            # помечается непроверенным (outdated=None с причиной), остальные
            # проверяются дальше и partial формируется честно.
            try:
                results[str(name)] = self.check(
                    str(source.get("repo") or name),
                    str(source.get("installed") or ""),
                    kind=str(source.get("kind") or "package"),
                    force=bool(source.get("force", False)),
                )
            except Exception as exc:  # noqa: BLE001 — изоляция источника
                results[str(name)] = {
                    "outdated": None, "tag": "", "version": "",
                    "reason": f"сбой проверки источника: "
                              f"{type(exc).__name__}",
                }
        partial = any(result.get("outdated") is None
                      for result in results.values())
        return {"results": results, "partial": partial,
                "checked_at": float(self._clock.now())}
