"""Обновления компонентов и программы (Ф7).

Проверка отвечает на вопрос «что устарело», установка — «поставить и не
сломать». Обе половины работают через инъектируемые callbacks: в тестах сеть,
скачивание, установка и проверка запуска подменяются фейками, поэтому ни один
тест не ходит в сеть и не трогает систему.

Правила (план п.9, G5):

* кэш проверки — ``<state>/updates.json``, период — ``settings.update_check_hours``
  (по умолчанию 24 ч). Сбойная проверка кэшируется короче, чтобы панель не
  сутки показывала «нет связи» после одного таймаута;
* **неизвестная установленная версия не считается устаревшей** (G5): пустая
  версия — это «неизвестно», а не «старая». Иначе панель вечно предлагала бы
  обновить компонент, поставленный вручную;
* установка: скачать → сверить SHA256 (если дайджест известен) → бэкап
  текущего каталога → установить → проверить запуск ``verify``; любой сбой
  после бэкапа откатывается к прежней версии.

Модуль ничего не делает при импорте. Реальные ``downloader``/``installer``/
``verify`` срабатывают только при явном вызове и только в рабочем окружении.
"""

from __future__ import annotations

import copy
import hashlib
import json
import os
import platform
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.request
import zipfile
from contextlib import contextmanager
from pathlib import Path
from typing import Any, Callable, Iterator
from urllib.parse import urlsplit

try:  # POSIX; без fcntl обновление работает без защиты от параллельного запуска
    import fcntl
except ImportError:  # pragma: no cover - Windows/нестандартная сборка
    fcntl = None

from . import __version__ as APP_VERSION
from . import config, paths, store, zapret2

__all__ = [
    "COMPONENTS",
    "PROGRAM",
    "UpdateError",
    "installed_versions",
    "program_version",
    "cache_path",
    "cached",
    "empty_updates",
    "check",
    "update_component",
    "update_all",
]

#: Компоненты, которые виджет умеет проверять и ставить. Ключи — контракт API.
#: zapret переведён на zapret2 (bol-van/zapret2, ядро nfqws2): zapret1 (v72.x)
#: фактически EOL, «дальше развивается только zapret2» (см. релиз v72.3).
#: Источник релизов Telegram-моста. Один и тот же репозиторий используют
#: установщик (``tgwsproxy/install.sh``) и панель (``bin/bypass-status``).
#: Раньше здесь стоял ``Blazeeers/TgWsProxy``: GitHub API отвечал 404, и
#: проверка обновлений молча считала компонент актуальным.
TGWS_REPO = "Flowseal/tg-ws-proxy"

COMPONENTS: dict[str, dict[str, str]] = {
    "zapret": {"label": "Zapret2", "repo": "bol-van/zapret2"},
    "tgws": {"label": "tg-ws-proxy", "repo": TGWS_REPO},
    "xray-core": {"label": "Xray-core", "repo": "XTLS/Xray-core"},
}

#: Сама программа (плагин + пакет) — отдельный блок в ответе проверки.
PROGRAM = {
    "label": "omavpn",
    "repo": "Blazeeers/bypass-omarchy",
}

#: Агент не обновляет tg-ws-proxy сам. Установщик компонента пишет в
#: ``$HOME/.local/bin/tg-ws-proxy`` (tgwsproxy/install.sh, drop-in юнита), а
#: прежний updater ставил в ``share/bin`` и проверял там же — «успех» при
#: нетронутом рабочем бинаре. Надёжного контракта всех целей/версии/rollback
#: нет, поэтому безопаснее явный manual-отказ до загрузки артефакта.
TGWS_MANUAL_REASON = (
    "обновление tg-ws-proxy из агента отключено: путь установки компонента "
    "($HOME/.local/bin/tg-ws-proxy) не совпадает с прежним местом записи "
    "агента; обновляйте через bypass-status/install.sh вручную"
)

_GITHUB_LATEST = "https://api.github.com/repos/{repo}/releases/latest"
_ZAPRET2_REPO = "bol-van/zapret2"
_ZAPRET2_LATEST = _GITHUB_LATEST.format(repo=_ZAPRET2_REPO)
_ZAPRET2_VERSION = r"[0-9]{1,8}(?:\.[0-9]{1,8}){1,3}"
_ZAPRET2_TAG = rf"v{_ZAPRET2_VERSION}"
_ZAPRET2_ASSET_URL = re.compile(
    rf"https://github\.com/{_ZAPRET2_REPO}/releases/download/"
    rf"(?P<tag>{_ZAPRET2_TAG})/zapret2-(?P=tag)\.tar\.gz"
)
# Сумма бюджетов сети: 12 + 90 с. Даже две локальные проверки (до 18 с
# каждая) оставляют запас до дедлайна wizard.dpi_prepare (180 с).
_ZAPRET2_JSON_TIMEOUT = 12.0
_ZAPRET2_ARCHIVE_TIMEOUT = 90.0
_ZAPRET2_JSON_MAX_BYTES = 1024 * 1024
_ZAPRET2_MAX_REDIRECTS = 3
_USER_AGENT = "omavpn-agent"
_DEFAULT_HOURS = 24
#: Сбой проверки (GitHub не ответил) держим в кэше 10 минут, а не сутки.
PARTIAL_TTL = 600
_DOWNLOAD_TIMEOUT = 60
#: Верхний предел артефакта: компоненты весят единицы-десятки МБ, 200 МБ —
#: заведомо больше любого законного релиза. Защита от бесконечного/чужого
#: ответа, который иначе заполнит диск.
_DOWNLOAD_MAX_BYTES = 200 * 1024 * 1024
_DOWNLOAD_CHUNK = 64 * 1024
_INSTALL_TIMEOUT = 900
_VERIFY_TIMEOUT = 30


class UpdateError(RuntimeError):
    """Установка не удалась; текст пригоден для отчёта пользователю."""


# --------------------------------------------------------------------------- #
# Версии
# --------------------------------------------------------------------------- #


def _version_key(text: str) -> tuple[int, ...] | None:
    """Числовая версия кортежем; ``None`` — если это не версия.

    ``v``, регистр и хвостовые нули не важны: ``xray version`` печатает
    «26.3.27», тег релиза — «v26.3.27», версия из манифеста — «1.11.2.0».
    Ядра печатают версию не с начала строки («Xray 26.3.27 (…»,
    «sing-box version 1.14.1»), поэтому при неудаче разбора с начала
    ищем первое похожее на версию число в любом месте строки.
    """
    value = str(text or "").strip()
    if value[:1] in ("v", "V"):
        value = value[1:]
    parts: list[int] = []
    for chunk in value.split("."):
        digits = ""
        for char in chunk:
            if not char.isdigit():
                break
            digits += char
        if not digits:
            break
        parts.append(int(digits))
    if not parts:
        # «Xray 26.3.27 (test)»: разбор с начала упирается в слово — берём
        # первую версию из строки (минимум одна точка, чтобы не поймать «64»).
        match = re.search(r"\d+(?:\.\d+)+", value)
        if match is None:
            return None
        parts = [int(piece) for piece in match.group(0).split(".")]
    while len(parts) > 1 and parts[-1] == 0:
        parts.pop()
    return tuple(parts)


def _is_outdated(installed: str, latest: str) -> bool:
    """Установленная версия старше последней (G5: пустая — не устарела).

    Сначала пакетное сравнение (``epoch``/``version``/``pkgrel``): без него
    ``1.0.8-1`` и ``1.0.8-2`` выглядели равными, и обновление zapret из
    свежей проверки скрывалось. Если версии не пакетные, работает прежний
    разбор через :func:`_version_key`; неразборчивая версия — «неизвестно»,
    а не «старая».
    """
    have_raw = str(installed or "").strip()
    want_raw = str(latest or "").strip()
    if not have_raw or not want_raw:
        return False
    comparison = _package_compare(have_raw, want_raw)
    if comparison is not None:
        return comparison < 0
    have = _version_key(have_raw)
    want = _version_key(want_raw)
    if have is None or want is None:
        # Неразборчивая установленная версия — «неизвестно», а не «старая».
        return False
    return have < want


def program_version() -> str:
    """Версия пакета: ``__version__`` из :mod:`omavpn_core`."""
    return str(APP_VERSION or "")


def _versions_file(path: Path) -> dict[str, str]:
    """Прочитать ``{"zapret": "1.2", ...}``; битый/чужой файл — пусто."""
    loaded = store.load_json(path, default=None)
    if not isinstance(loaded.data, dict):
        return {}
    out: dict[str, str] = {}
    for key, value in loaded.data.items():
        if isinstance(value, (str, int, float)) and not isinstance(value, bool):
            text = str(value).strip()
            if text:
                out[str(key)] = text
    return out


def installed_versions(
    root: str | os.PathLike[str] | None = None,
) -> dict[str, str]:
    """Установленные версии компонентов — терпимо, без запуска процессов.

    Источники по убыванию приоритета: ``<state>/versions.json``,
    ``<share>/omavpn/versions.json`` и блок ``installed`` в ``state.json``.
    Отсутствующий/битый файл не ошибка: версия просто неизвестна.
    """
    result = {name: "" for name in COMPONENTS}
    share = paths.root(root) / ".local" / "share" / "omavpn"
    sources: list[dict[str, str]] = [
        _versions_file(paths.state_dir(root) / "versions.json"),
        _versions_file(share / "versions.json"),
    ]
    snapshot = store.load_json(paths.state_path(root), default=None)
    if isinstance(snapshot.data, dict):
        known = snapshot.data.get("installed")
        if isinstance(known, dict):
            sources.append(
                {
                    str(key): str(value)
                    for key, value in known.items()
                    if isinstance(value, (str, int, float)) and not isinstance(value, bool)
                }
            )
    aliases = {"tgwsproxy": "tgws", "xray": "xray-core"}
    for source in sources:
        for key, value in source.items():
            name = aliases.get(key, key)
            if name in result and not result[name] and str(value).strip():
                result[name] = str(value).strip()
    return result


# --------------------------------------------------------------------------- #
# Проверка и кэш
# --------------------------------------------------------------------------- #


def cache_path(root: str | os.PathLike[str] | None = None) -> Path:
    """``<state>/updates.json`` — кэш последней проверки."""
    return paths.state_dir(root) / "updates.json"


def _cli_cache_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Кэш CLI/таймера ``<cache>/updater.json`` (bin/omavpn-updater).

    Таймер ``omavpn-autoupdate`` запускает CLI, а CLI пишет свой кэш в cache,
    не в state. Панель читала state и не видела найденное обновление.
    """
    return paths.cache_dir(root) / "updater.json"


#: Ключи CLI-кэша → ключи контракта API/панели.
_CLI_COMPONENTS = {
    "zapret": "zapret",
    "tgwsproxy": "tgws",
    "xray": "xray-core",
}


def _from_cli_cache(data: Any) -> dict[str, Any] | None:
    """Перевести кэш CLI в форму контракта ``updates.*``.

    Формат CLI не меняем (его пишет отдельный исполняемый файл), читаем оба
    ключа: ``update`` → ``outdated``. ``widget`` — это программа (плагин).
    """
    if not isinstance(data, dict):
        return None
    updates = data.get("updates")
    if not isinstance(updates, dict):
        return None
    components: dict[str, dict[str, Any]] = {}
    outdated: list[str] = []
    for cli_name, name in _CLI_COMPONENTS.items():
        item = updates.get(cli_name)
        if not isinstance(item, dict):
            continue
        installed = str(item.get("installed") or "").strip()
        latest = str(item.get("latest") or "").strip()
        stale = bool(item.get("update")) and bool(installed) and bool(latest)
        entry: dict[str, Any] = {
            "installed": installed,
            "latest": latest,
            "outdated": stale,
            # Старый ключ панели/старых сборок: оба поля означают одно и то же.
            "update": stale,
        }
        if item.get("error"):
            entry["error"] = str(item["error"])
        components[name] = entry
        if stale:
            outdated.append(name)
    widget = updates.get("widget")
    widget = widget if isinstance(widget, dict) else {}
    installed = str(widget.get("installed") or "").strip()
    latest = str(widget.get("latest") or "").strip()
    program = {
        "installed": installed,
        "latest": latest,
        "outdated": bool(widget.get("update")) and bool(installed) and bool(latest),
    }
    program["update"] = program["outdated"]
    if widget.get("error"):
        program["error"] = str(widget["error"])
    result = {
        "checked": data.get("checked", 0),
        "outdated": outdated,
        "components": components,
        "program": program,
        "error": "",
        "cached": True,
        "source": "cli-cache",
    }
    if data.get("partial"):
        result["partial"] = True
    return result



def empty_updates() -> dict[str, Any]:
    """Ответ «ещё не проверялось» в форме контракта."""
    return {
        "checked": 0,
        "outdated": [],
        "components": {name: {"installed": "", "latest": "", "outdated": False} for name in COMPONENTS},
        "program": {"installed": program_version(), "latest": "", "outdated": False},
        "error": "",
        "cached": False,
    }


def _read_cache(
    root: str | os.PathLike[str] | None = None,
    *,
    allow_cli: bool = False,
) -> dict[str, Any] | None:
    loaded = store.load_json(cache_path(root), default=None)
    data = loaded.data if isinstance(loaded.data, dict) else None
    if data is not None and isinstance(data.get("components"), dict):
        return data
    if allow_cli:
        # Канонического кэша нет/он битый — читаем кэш CLI-таймера. Для check()
        # это не годится (в нём нет url/sha256), поэтому fallback только для
        # чтения панелью/API.
        cli = store.load_json(_cli_cache_path(root), default=None)
        return _from_cli_cache(cli.data)
    return None


def _strip_v(text: Any) -> str:
    """Версия без ведущего ``v``: «v4.0.11» и «4.0.11» — одно и то же."""
    value = str(text or "").strip()
    if value[:1] in ("v", "V"):
        value = value[1:].strip()
    return value


#: Ключи ``versions.json`` → имена компонентов контракта API.
_VERSION_ALIASES = {"xray": "xray-core", "tgwsproxy": "tgws"}


#: Строгая версия пакета: ``[epoch:]version[-pkgrel]`` (pacman/AUR, zapret2).
_PACKAGE_RE = re.compile(r"^(?:(\d+):)?(\d+(?:\.\d+)*)(?:-(\d+))?$")


def _package_key(text: str) -> tuple[int, tuple[int, ...], int] | None:
    """Ключ версии пакета: ``(epoch, кортеж чисел, pkgrel)`` или ``None``.

    ``_version_key`` намеренно не трогаем: он обрезает хвост после первого
    нецифрового символа вдобавок к одной точке, поэтому ``1.0.8-1`` и
    ``1.0.8-2`` для него равны. Для сверки установленного с latest нужна
    именно пакетная ревизия: без неё панель скрывала обновление zapret.
    """
    value = _strip_v(text)
    match = _PACKAGE_RE.fullmatch(value)
    if match is None:
        return None
    epoch = int(match.group(1) or 0)
    parts = tuple(int(piece) for piece in match.group(2).split("."))
    pkgrel = int(match.group(3) or 0)
    return epoch, parts, pkgrel


#: Явная эпоха пакета (``1:1.0.8-1``): без неё у тега релиза эпохи нет.
_EPOCH_PREFIX = re.compile(r"^\d+:")


def _package_compare(installed: str, latest: str) -> int | None:
    """Сравнить пакетные версии: ``-1/0/1``; ``None`` — не пакетные.

    ``epoch`` сравнивается, только когда он явно указан у обеих сторон:
    тег релиза (``v1.0.8``) эпохи не несёт, и упаковочная эпоха
    установленного пакета (``1:1.0.7-1``) не должна скрывать обновление
    upstream. Кортеж чисел выравнивается нулями (``4.0 == 4.0.0``), затем
    сравнивается ``pkgrel`` (``1.0.8-1 < 1.0.8-2``).
    """
    have = _package_key(installed)
    want = _package_key(latest)
    if have is None or want is None:
        return None
    epoch_have, version_have, rel_have = have
    epoch_want, version_want, rel_want = want
    have_epoch = _EPOCH_PREFIX.match(_strip_v(installed)) is not None
    want_epoch = _EPOCH_PREFIX.match(_strip_v(latest)) is not None
    if not (have_epoch and want_epoch):
        # Одна сторона без эпохи — сравниваем только версию и ревизию.
        epoch_have = epoch_want = 0
    if epoch_have != epoch_want:
        return -1 if epoch_have < epoch_want else 1
    length = max(len(version_have), len(version_want))
    padded_have = version_have + (0,) * (length - len(version_have))
    padded_want = version_want + (0,) * (length - len(version_want))
    if padded_have != padded_want:
        return -1 if padded_have < padded_want else 1
    if rel_have != rel_want:
        return -1 if rel_have < rel_want else 1
    return 0


def _installed_not_older(installed: str, latest: str) -> bool:
    """Обновление предлагать не нужно: установленное не старше ``latest``.

    Сравниваются пакетные версии: ``[epoch:]version[-pkgrel]`` (см.
    :func:`_package_compare`). ``1.0.8-1 < 1.0.8-2`` (обновление есть),
    ``1.0.8-2 >= 1.0.8``, ``1:1.0 < 2:1.0``, ``4.0.12 >= 4.0.11``,
    ``26.11.09 == 26.11.9``. Если хоть одна версия не разбирается, не гадаем —
    прежнее текстовое равенство после снятия ведущего ``v``.
    """
    comparison = _package_compare(installed, latest)
    if comparison is not None:
        return comparison >= 0
    return _strip_v(installed) == _strip_v(latest)


def _reconcile_installed(
    result: dict[str, Any],
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Сверить ``installed`` в кэше с ``<state>/versions.json``.

    Кэш проверки — снимок на момент :func:`check`: установка (панель или
    ``install.sh``) пишет ``versions.json``, но флаги ``outdated``/``update``
    остаются прежними, и панель показывает «доступно обновление» до ручной
    проверки. Здесь ``installed`` заменяется фактической версией, а если она
    не старше ``latest`` (числовое сравнение, ``4.0.12`` и ``26.11.09`` тоже
    считаются), компонент снимается с обновления — иначе панель предлагала бы
    откат на более старую версию. Для действительно старых версий ``latest``
    не выдумываем: флаги остаются как были, пока новая проверка не уточнит.
    """
    observed = _versions_file(paths.state_dir(root) / "versions.json")
    actual: dict[str, str] = {}
    for key, value in observed.items():
        name = _VERSION_ALIASES.get(key, key)
        text = str(value or "").strip()
        if text and name not in actual:
            actual[name] = text
    if not actual:
        return result

    outdated = [name for name in result.get("outdated") or [] if isinstance(name, str)]
    components = result.get("components")
    if not isinstance(components, dict):
        components = {}

    def sync(entry: Any, name: str) -> bool:
        """Обновить installed и, при совпадении, снять флаги. True — stale снят."""
        if not isinstance(entry, dict) or not actual.get(name):
            return False
        installed = actual[name]
        entry["installed"] = installed
        latest = str(entry.get("latest") or "")
        if latest and _installed_not_older(installed, latest):
            entry["outdated"] = False
            entry["update"] = False
            return True
        return False

    for name in COMPONENTS:
        if sync(components.get(name), name) and name in outdated:
            outdated = [item for item in outdated if item != name]
    program = result.get("program")
    # ``sync`` с именем program работает и без COMPONENTS: снимок пишет его
    # install.sh, панель показывает отдельным блоком.
    if sync(program, "program") and "program" in outdated:
        outdated = [item for item in outdated if item != "program"]
    result["outdated"] = outdated
    return result


def cached(root: str | os.PathLike[str] | None = None) -> dict[str, Any]:
    """Последняя проверка с диска без сети; клиентский кэш — как fallback.

    Панель должна видеть то, что нашёл таймер (CLI пишет в ``<cache>/updater.json``).
    Сначала читаем канонический ``<state>/updates.json``, затем переводим
    CLI-кэш в тот же контракт. Перед отдачей сверяемся с ``versions.json``:
    так кэш честен сразу после установки, кто бы её ни выполнил.
    """
    data = _read_cache(root, allow_cli=True)
    if data is None:
        return empty_updates()
    result = copy.deepcopy(data)
    result.setdefault("outdated", [])
    result.setdefault("error", "")
    result["cached"] = True
    return _reconcile_installed(result, root)


def _hours(value: Any) -> int:
    if isinstance(value, bool):
        return _DEFAULT_HOURS
    try:
        number = int(value)
    except (TypeError, ValueError):
        return _DEFAULT_HOURS
    return max(0, number)


def _zapret2_transfer(
    url: str, dest: Path, *, max_bytes: int, timeout: float, metadata: bool = False,
) -> None:
    """Проверить каждый редирект *до* запроса. Дедлайн общий на всю цепочку."""
    deadline = time.monotonic() + timeout
    for hop in range(_ZAPRET2_MAX_REDIRECTS + 1):
        if not url.isascii() or any(ord(c) <= 32 or ord(c) == 127 or c == "\\" for c in url):
            raise UpdateError("Недопустимый URL запроса zapret2")
        try:
            target = urlsplit(url)
        except ValueError:
            raise UpdateError("Недопустимый URL запроса zapret2") from None
        if metadata:
            allowed = target.netloc == "api.github.com"
        elif hop == 0:
            allowed = _ZAPRET2_ASSET_URL.fullmatch(url) is not None
        else:
            allowed = target.netloc == "release-assets.githubusercontent.com"
        if target.scheme != "https" or not allowed or target.fragment:
            raise UpdateError("Недоверенный адрес перенаправления GitHub для zapret2")
        remaining = deadline - time.monotonic()
        if remaining <= 0.001:
            raise UpdateError("Истёк срок загрузки zapret2")
        # curl уже нужен установщику. -q первым отключает пользовательский
        # curlrc; нет --location, URL следующего запроса проверяется здесь.
        argv = ["curl", "-q", "--silent", "--globoff", "--proto", "=https",
                "--max-time", f"{remaining:.3f}", "--max-filesize", str(max_bytes),
                "--user-agent", _USER_AGENT, "--output", str(dest),
                "--write-out", "%{http_code}\n%{redirect_url}", "--url", url]
        if metadata:
            argv.extend(["--header", "Accept: application/vnd.github+json"])
        try:
            res = subprocess.run(argv, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                                 timeout=remaining, text=True, encoding="utf-8", errors="replace")
        except subprocess.TimeoutExpired:
            raise UpdateError("Истёк срок загрузки zapret2") from None
        except OSError:
            raise UpdateError("Не удалось запустить curl для проверки zapret2") from None
        if time.monotonic() >= deadline or res.returncode == 28:
            raise UpdateError("Истёк срок загрузки zapret2")
        if res.returncode == 63 or (dest.exists() and dest.stat().st_size > max_bytes):
            raise UpdateError("Ответ GitHub для zapret2 превышает лимит размера")
        if res.returncode:
            raise UpdateError("Не удалось получить ответ GitHub для zapret2")
        code, _, redirect = res.stdout.partition("\n")
        if code == "200":
            return
        if code not in {"301", "302", "303", "307", "308"} or not redirect:
            code = code if re.fullmatch(r"[0-9]{3}", code) else "неизвестен"
            raise UpdateError(f"GitHub не вернул файл zapret2 (HTTP {code})")
        if hop == _ZAPRET2_MAX_REDIRECTS:
            raise UpdateError("Слишком много перенаправлений GitHub для zapret2")
        url = redirect


def _fetch_json(url: str) -> Any:
    """Реальный запрос к GitHub API. Вызывается только при явной проверке."""
    if url == _ZAPRET2_LATEST:
        with tempfile.TemporaryDirectory(prefix="omavpn-zapret2-release-") as directory:
            dest = Path(directory) / "release.json"
            _zapret2_transfer(url, dest, max_bytes=_ZAPRET2_JSON_MAX_BYTES,
                              timeout=_ZAPRET2_JSON_TIMEOUT, metadata=True)
            with dest.open("rb") as handle:
                data = handle.read(_ZAPRET2_JSON_MAX_BYTES + 1)
            if len(data) > _ZAPRET2_JSON_MAX_BYTES:
                raise UpdateError("Ответ GitHub для zapret2 превышает лимит размера")
            return json.loads(data)
    request = urllib.request.Request(
        url,
        headers={"Accept": "application/vnd.github+json", "User-Agent": _USER_AGENT},
    )
    with urllib.request.urlopen(request, timeout=20) as response:
        return json.loads(response.read())


def _release_info(repo: str, fetch: Callable[[str], Any]) -> dict[str, str]:
    """Последний релиз: ``tag/url/sha256/error``; сбой — в ``error``, не исключение."""
    try:
        data = fetch(_GITHUB_LATEST.format(repo=repo))
    except Exception as exc:  # noqa: BLE001 - проверка не должна падать
        return {"tag": "", "url": "", "sha256": "", "error": f"{type(exc).__name__}: {exc}"}
    if not isinstance(data, dict):
        return {"tag": "", "url": "", "sha256": "", "error": "GitHub вернул не объект JSON"}
    tag = str(data.get("tag_name") or "").strip()
    if not tag:
        return {"tag": "", "url": "", "sha256": "", "error": "GitHub вернул пустой тег"}
    url, digest = _pick_asset(data.get("assets"))
    return {"tag": tag, "url": url, "sha256": digest, "error": ""}


def zapret2_release() -> dict[str, str]:
    """Свежий официальный Linux-архив; не использовать эвристики и кэш updater."""
    repo = _ZAPRET2_REPO
    try:
        release = _fetch_json(_ZAPRET2_LATEST)
    except UpdateError:
        raise
    except Exception as exc:  # noqa: BLE001
        raise UpdateError("GitHub не ответил на проверку релиза zapret2") from exc
    if (not isinstance(release, dict) or release.get("draft") is not False
            or release.get("prerelease") is not False):
        raise UpdateError("GitHub не вернул стабильный релиз zapret2")
    tag = release.get("tag_name")
    if not isinstance(tag, str) or not re.fullmatch(_ZAPRET2_TAG, tag):
        raise UpdateError("Неожиданный тег релиза zapret2")
    page = f"https://github.com/{repo}/releases/tag/{tag}"
    name = f"zapret2-{tag}.tar.gz"
    url = f"https://github.com/{repo}/releases/download/{tag}/{name}"
    assets = release.get("assets")
    if not isinstance(assets, list):
        raise UpdateError("GitHub не вернул файлы релиза zapret2")
    matches = [a for a in assets if isinstance(a, dict) and a.get("name") == name]
    if (len(matches) != 1 or matches[0].get("browser_download_url") != url
            or matches[0].get("state") != "uploaded"):
        raise UpdateError("Не найден официальный Linux-архив zapret2")
    digest = matches[0].get("digest")
    if not isinstance(digest, str) or not re.fullmatch(r"sha256:[0-9a-fA-F]{64}", digest):
        raise UpdateError("Нет проверяемого SHA-256 Linux-архива zapret2")
    return {"tag": tag, "name": name, "url": url, "page": page,
            "sha256": digest[7:].lower(), "source": repo}


def prepare_zapret2_archive(release: dict[str, str]) -> Path:
    """Скачать как обычный пользователь, сверить хеш. Не распаковывать и не запускать."""
    if os.geteuid() == 0:
        raise UpdateError("Подготовка архива запрещена от root")
    directory = Path(tempfile.mkdtemp(prefix="omavpn-zapret2-"))
    dest = directory / release["name"]
    try:
        _default_download(release["url"], dest)
        if _sha256_file(dest) != release["sha256"]:
            raise UpdateError("SHA-256 архива zapret2 не совпал; файл не сохранён")
    except Exception:
        shutil.rmtree(directory, ignore_errors=True)
        raise
    return dest


def zapret2_freshness(package_version: str, tag: str) -> str:
    """Сравнить upstream-часть версии pacman, не угадывая по VCS-суффиксам."""
    installed = re.fullmatch(
        rf"(?:[0-9]+:)?v?({_ZAPRET2_VERSION})(?:-[0-9]+(?:\.[0-9]+)*)?",
        package_version,
    )
    if not installed or not re.fullmatch(_ZAPRET2_TAG, tag):
        return "unknown"
    return "outdated" if _is_outdated(installed[1], tag) else "current"


#: Расширения/типы, которые считаем готовыми архивами для распаковки.
_ARCHIVE_TYPES = {
    "application/zip",
    "application/gzip",
    "application/x-gzip",
    "application/x-compressed-tar",
    "application/x-tar",
}
_ARCHIVE_EXT = (".zip", ".tar.gz", ".tgz", ".tar")


def _asset_name(asset: dict) -> str:
    return str(asset.get("name") or "").strip().lower()


def _is_archive(asset: dict) -> bool:
    content_type = str(asset.get("content_type") or "").strip().lower()
    name = _asset_name(asset)
    return content_type in _ARCHIVE_TYPES or name.endswith(_ARCHIVE_EXT)


#: Токен имени ассета → семейство архитектур. Имя делим по не-буквам/цифрам,
#: поэтому «Xray-linux-arm64-v8a» даёт токен ``arm64``, а не «64» внутри него.
_ARCH_TOKENS: dict[str, str] = {
    "x86_64": "x86_64",
    "amd64": "x86_64",
    "x64": "x86_64",
    "64": "x86_64",
    "64bit": "x86_64",
    "x86": "x86",
    "i386": "x86",
    "i486": "x86",
    "i586": "x86",
    "i686": "x86",
    "386": "x86",
    "32": "x86",
    "32bit": "x86",
    "arm64": "arm64",
    "aarch64": "arm64",
    "v8a": "arm64",
    "armv7": "arm32",
    "armv7l": "arm32",
    "armv6": "arm32",
    "armv6l": "arm32",
    "arm32": "arm32",
    "arm": "arm32",
    "mips": "mips",
    "mipsle": "mips",
    "mipsel": "mips",
    "mips64": "mips",
    "mips64le": "mips",
    "s390x": "s390x",
    "riscv64": "riscv",
    "rv64": "riscv",
    "loong64": "loong",
    "loongarch64": "loong",
    "ppc64": "ppc",
    "ppc64le": "ppc",
    "powerpc": "ppc",
}


def _asset_arch(name: str) -> str | None:
    """Архитектура из имени ассета; ``None`` — имени без арх-токена.

    Ассеты zapret2 (``zapret2-v1.0.8.tar.gz``) архитектурно-нейтральны —
    для них ``None``, и выбор остаётся прежним. Число после точки — кусок
    версии (``tool-1.0.64.zip``), а не архитектура.

    Составное имя нормализуется ДО токенизации: ``x86_64`` иначе делилось на
    ``x86`` и ``64``, и ``tool-linux-x86_64.zip`` определялся как 32-битный.
    """
    name = (name or "").lower()
    for composite in ("x86_64", "x86-64", "x86.64"):
        name = name.replace(composite, "amd64")
    for match in re.finditer(r"([^a-z0-9]*)([a-z0-9]+)", name):
        separator, token = match.group(1), match.group(2)
        if token.isdigit() and separator.endswith("."):
            continue
        if token in _ARCH_TOKENS:
            return _ARCH_TOKENS[token]
    return None


def _machine_arch() -> str:
    """Семейство архитектур текущей машины (для выбора ассета).

    Незнакомое имя — разумный дефолт ``x86_64``: так на обычном десктопе
    выбирается рабочая сборка, а не случайная.
    """
    machine = platform.machine().strip().lower()
    if machine in {"x86_64", "amd64", "x64"}:
        return "x86_64"
    if machine in {"aarch64", "arm64", "armv8", "armv8l"}:
        return "arm64"
    if machine in {"i386", "i486", "i586", "i686", "x86", "i86pc"}:
        return "x86"
    if machine.startswith("arm"):
        return "arm32"
    if machine.startswith(("mips", "s390x", "riscv", "ppc", "powerpc", "loong")):
        return _ARCH_TOKENS.get(machine.split("_")[0], "x86_64")
    return "x86_64"


def _pick_asset(assets: Any) -> tuple[str, str]:
    """Выбрать подходящий ассет релиза → ``(url, sha256)``.

    Берём именно архив под нашу платформу и архитектуру, а не
    ``sha256sum.txt`` и не сборки для других систем/арх: у Xray-core все
    архивы linux-*, и без учёта ``platform.machine()`` ничью решал порядок
    (выбирался ``Xray-linux-32.zip``). Ассет без арх-токена (zapret2)
    архитектурно-нейтрален и оценивается как раньше.
    """
    if not isinstance(assets, list):
        return "", ""
    target_arch = _machine_arch()
    best: dict | None = None
    best_score = -10**9
    for asset in assets:
        if not isinstance(asset, dict):
            continue
        if not str(asset.get("browser_download_url") or "").strip():
            continue
        name = _asset_name(asset)
        score = 0
        if _is_archive(asset):
            score += 10
        if "linux" in name:
            score += 5
        # Сборки под чужие ОС/платформы не берём вовсе: если Linux-ассета нет,
        # пустой результат лучше чужого архива, который не запустится.
        if any(tag in name for tag in (
            "windows", "macos", "darwin", "freebsd", "openbsd", "netbsd",
            "android", "openwrt", "embedded",
        )):
            continue
        arch = _asset_arch(name)
        if arch is not None and arch != target_arch:
            # Архив другой архитектуры не берём даже как последний вариант:
            # установленный «на всякий случай» i386 на x86-64 не запустится,
            # а отчёт скажет «обновлено».
            continue
        if arch is not None:
            score += 8
        if score > best_score:
            best_score = score
            best = asset
    if best is None:
        return "", ""
    url = str(best.get("browser_download_url") or "").strip()
    digest = ""
    raw_digest = str(best.get("digest") or "").strip().lower()
    if raw_digest.startswith("sha256:"):
        digest = raw_digest.split(":", 1)[1].strip()
    return url, digest


def check(
    now: float | None = None,
    *,
    root: str | os.PathLike[str] | None = None,
    settings: dict[str, Any] | None = None,
    fetch: Callable[[str], Any] | None = None,
    installed: dict[str, str] | None = None,
    force: bool = False,
) -> dict[str, Any]:
    """Сверить установленные версии с последними релизами.

    Кэш живёт ``settings.update_check_hours`` часов; ``force=True`` — мимо
    кэша. ``fetch(url)`` возвращает разобранный JSON релиза; в тестах — фейк.
    """
    moment = time.time() if now is None else float(now)
    settings = settings if isinstance(settings, dict) else config.load_settings(root).data
    hours = _hours(settings.get("update_check_hours", _DEFAULT_HOURS))
    cache = _read_cache(root)
    if not force and cache is not None and hours > 0:
        checked = cache.get("checked", 0)
        try:
            checked_ts = float(checked)
        except (TypeError, ValueError):
            checked_ts = 0.0
        ttl = hours * 3600.0
        if cache.get("error") or cache.get("partial"):
            # Сбой хотя бы одного запроса — не «всё актуально»: повторяем
            # попытку через 10 минут, а не держим неполный ответ сутки.
            ttl = min(ttl, PARTIAL_TTL)
        if checked_ts > 0 and 0 <= moment - checked_ts < ttl:
            result = copy.deepcopy(cache)
            result.setdefault("outdated", [])
            result.setdefault("program", {"installed": program_version(), "latest": "", "outdated": False})
            result.setdefault("error", "")
            result["cached"] = True
            return result

    fetcher = fetch or _fetch_json
    installed = installed if isinstance(installed, dict) else installed_versions(root)

    components: dict[str, dict[str, Any]] = {}
    outdated: list[str] = []
    failures: list[str] = []
    for name, meta in COMPONENTS.items():
        info = _release_info(meta["repo"], fetcher)
        have = str(installed.get(name) or "").strip()
        # G5: пустая/неизвестная версия не считается устаревшей.
        stale = bool(have) and _is_outdated(have, info["tag"])
        entry: dict[str, Any] = {
            "installed": have,
            "latest": info["tag"],
            "outdated": stale,
            # Совместимость: старые панели/снапшоты читают ключ update.
            "update": stale,
        }
        if info["url"]:
            entry["url"] = info["url"]
        if info["sha256"]:
            entry["sha256"] = info["sha256"]
        if info["error"]:
            entry["error"] = info["error"]
            failures.append(f"{name}: {info['error']}")
        components[name] = entry
        if stale:
            outdated.append(name)

    program_info = _release_info(PROGRAM["repo"], fetcher)
    have = program_version()
    program = {
        "installed": have,
        "latest": program_info["tag"],
        "outdated": bool(have) and _is_outdated(have, program_info["tag"]),
    }
    program["update"] = program["outdated"]
    if program_info["url"]:
        program["url"] = program_info["url"]
    if program_info["sha256"]:
        program["sha256"] = program_info["sha256"]
    if program_info["error"]:
        program["error"] = program_info["error"]
        failures.append(f"program: {program_info['error']}")

    error = ""
    if not any(item.get("latest") for item in components.values()) and not program_info["tag"]:
        error = "; ".join(failures[:2]) or "нет ответа GitHub"
    result = {
        "checked": moment,
        "outdated": outdated,
        "components": components,
        "program": program,
        "error": error,
        # Частичный отказ (ответил не каждый запрос) — отдельный признак:
        # error остаётся пустым, пока хотя бы один компонент проверен, но
        # кэшу нельзя верить сутки. Панель показывает причину по компоненту.
        "partial": bool(failures),
        "cached": False,
    }
    try:
        store.save_json(cache_path(root), result)
    except OSError:
        pass  # кэш — удобство, а не условие работы
    return result


# --------------------------------------------------------------------------- #
# Установка
# --------------------------------------------------------------------------- #


def _sha256_file(path: Path) -> str:
    digest = hashlib.sha256()
    with path.open("rb") as handle:
        for chunk in iter(lambda: handle.read(1024 * 1024), b""):
            digest.update(chunk)
    return digest.hexdigest()


def _share_dir(root: str | os.PathLike[str] | None) -> Path:
    return paths.root(root) / ".local" / "share" / "omavpn"


#: Root-owned копии ядра: тот же жёсткий путь, что в ``install.sh`` —
#: ``/usr/local/libexec/omavpn``. Переменную окружения ``OMAVPN_SYSTEM_BIN``
#: читают только ``bin/omavpn``, ``bin/bypass-status`` и этот модуль: так тесты
#: и песочница подменяют каталог, не трогая установку. ``install.sh`` env не
#: читает — при расхождении переменной с дефолтом root-копия окажется не там,
#: где её ищет агент.
_SYSTEM_BIN_DEFAULT = "/usr/local/libexec/omavpn"


def _system_bin() -> Path:
    return Path(os.environ.get("OMAVPN_SYSTEM_BIN", "").strip() or _SYSTEM_BIN_DEFAULT)


#: Что обязано лежать рядом с бинарником Xray: без гео-баз конфиг с
#: ``geosite:category-ru`` не проходит проверку. Ставим комплект целиком.
_XRAY_ASSETS = ("geosite.dat", "geoip.dat")
#: Ядро обновляется на диске, но работающий процесс остаётся прежним: VPN не
#: перезапускаем (это оборвало бы трафик без спроса), о чём и говорим честно.
XRAY_RESTART_NOTE = (
    "Установлено; работающий VPN использует прежнее ядро до перезапуска"
)


def _work_dir(root: str | os.PathLike[str] | None) -> Path:
    return paths.ensure_dir(paths.cache_dir(root) / "updates")


#: С версии 4.0.2 «zapret» — это zapret2 из AUR (пакет ``zapret2-bin``).
#: Распаковывать tarball upstream поверх ``/opt/zapret2`` нельзя: файлами
#: владеет пакет, а конфиг и юниты ведёт мигратор. Обновление — через
#: pacman/панель, поэтому установщик честно отказывается (manual), а не пишет
#: смесь версий. Без zapret2 прежний путь (share/omavpn/zapret) не меняется.
_ZAPRET2_MANUAL_REASON = (
    "zapret2 управляется пакетом: обновление через pacman/панель "
    "(распаковка релиза поверх /opt/zapret2 отключена)"
)


def _zapret2_dir(root: str | os.PathLike[str] | None = None) -> Path | None:
    """Каталог zapret2, если он есть.

    Путь берём из :func:`omavpn_core.zapret2.dir`: он учитывает
    ``ZAPRET2_DIR_OVERRIDE`` и песочницу, поэтому настоящий ``/opt`` не читается.
    """
    path = zapret2.dir(root)
    return path if path.exists() else None


def _zapret2_installed(root: str | os.PathLike[str] | None = None) -> bool:
    """Стоит ли zapret2 — без процессов: каталог, marker или state."""
    if _zapret2_dir(root) is not None:
        return True
    try:
        state = zapret2.status(root)
    except Exception:  # noqa: BLE001 — состояние не должно ломать обновление
        return False
    if state.get("phase") in zapret2.ACTIVE_PHASES + ("pending",):
        return True
    return zapret2.marker_path(root).is_file()


def _ok(value: Any) -> bool:
    """Результат callback: словарь с ``ok``, ``None`` (успех) или bool."""
    if isinstance(value, dict):
        return bool(value.get("ok", False))
    if value is None:
        return True
    return bool(value)


def _detail(value: Any) -> str:
    if isinstance(value, dict):
        return str(value.get("error") or value.get("reason") or value.get("message") or "")
    return ""


def _default_download(url: str, dest: Path) -> Path:
    dest.parent.mkdir(parents=True, exist_ok=True)

    def too_big(size: int) -> UpdateError:
        return UpdateError(
            f"артефакт больше лимита {_DOWNLOAD_MAX_BYTES // (1024 * 1024)} МБ "
            f"(получено {size} байт) — загрузка отменена"
        )

    try:
        if _ZAPRET2_ASSET_URL.fullmatch(url):
            _zapret2_transfer(url, dest, max_bytes=_DOWNLOAD_MAX_BYTES,
                              timeout=_ZAPRET2_ARCHIVE_TIMEOUT)
            return dest
        request = urllib.request.Request(url, headers={"User-Agent": _USER_AGENT})
        with urllib.request.urlopen(request, timeout=_DOWNLOAD_TIMEOUT) as response:
            declared = response.headers.get("Content-Length") if response.headers else None
            if declared is not None:
                try:
                    declared_size = int(declared)
                except (TypeError, ValueError):
                    declared_size = 0
                if declared_size > _DOWNLOAD_MAX_BYTES:
                    raise too_big(declared_size)
            written = 0
            with dest.open("wb") as handle:
                while True:
                    chunk = response.read(_DOWNLOAD_CHUNK)
                    if not chunk:
                        break
                    written += len(chunk)
                    if written > _DOWNLOAD_MAX_BYTES:
                        raise too_big(written)
                    handle.write(chunk)
    except Exception:
        # Частичный файл не должен оставаться: иначе следующий шаг примет
        # обрезанный артефакт за скачанный.
        try:
            dest.unlink()
        except OSError:
            pass
        raise
    return dest


def _safe_members_zip(archive: zipfile.ZipFile, dest: Path) -> None:
    root = dest.resolve()
    for member in archive.infolist():
        target = (dest / member.filename).resolve()
        if root not in target.parents and target != root:
            raise UpdateError(f"небезопасный путь в архиве: {member.filename}")
    archive.extractall(dest)


def _safe_extract_tar(archive: tarfile.TarFile, dest: Path) -> None:
    """Распаковать tar без выхода за каталог и без спецфайлов.

    Проверки пути мало: симлинк/жёсткая ссылка внутри архива может указывать
    наружу, а запись через неё проходит уже после проверки. Поэтому ссылки и
    устройства отклоняем целиком, а распаковку отдаём ``filter="data"``
    (Python 3.11.4+): он дополнительно чистит права и владельцев.
    """
    root = dest.resolve()
    for member in archive.getmembers():
        if member.issym() or member.islnk() or member.ischr() or member.isblk() \
                or member.isfifo():
            raise UpdateError(f"спецфайл в архиве: {member.name}")
        target = (dest / member.name).resolve()
        if root not in target.parents and target != root:
            raise UpdateError(f"небезопасный путь в архиве: {member.name}")
    if hasattr(tarfile, "data_filter"):
        archive.extractall(dest, filter="data")
    else:
        archive.extractall(dest)


def _update_lock_path(root: str | os.PathLike[str] | None) -> Path:
    """Единый замок API/CLI: ``<cache>/omavpn/update.lock``."""
    return paths.ensure_dir(paths.cache_dir(root)) / "update.lock"


@contextmanager
def _update_lock(
    root: str | os.PathLike[str] | None,
) -> Iterator[tuple[bool, str]]:
    """Неблокирующий общий замок на изменяющие прогоны обновления.

    Тот же файл, что и у CLI ``bin/omavpn-updater``: иначе API-обновление
    компонента и CLI-прогон делали бы бэкапы/замены одного ``share``
    параллельно. Один замок на все имена (а не ``update-<name>.lock``), чтобы
    ``updates.update_all`` и ``updates.update_component`` не могли идти
    одновременно. Вложенный захват запрещён: ``_outer_locked`` у
    :func:`update_component` означает, что вызывающий уже держит замок.
    """
    if fcntl is None:
        yield True, ""
        return
    try:
        lock_path = _update_lock_path(root)
        handle = lock_path.open("a+")
    except OSError as exc:
        yield False, f"замок обновления: {exc}"
        return
    acquired = False
    try:
        try:
            fcntl.flock(handle.fileno(), fcntl.LOCK_EX | fcntl.LOCK_NB)
            acquired = True
        except OSError:
            acquired = False
        yield acquired, "" if acquired else "busy"
    finally:
        if acquired:
            try:
                fcntl.flock(handle.fileno(), fcntl.LOCK_UN)
            except OSError:
                pass
        handle.close()


def _install_file(source: Path, target: Path, mode: int = 0o755) -> None:
    """Поставить файл атомарно: старый бинарь не пропадает до успешной копии."""
    target.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=f".{target.name}.", dir=str(target.parent))
    os.close(fd)
    try:
        shutil.copy2(source, tmp)
        try:
            os.chmod(tmp, mode)
        except OSError:
            pass
        os.replace(tmp, target)
    except OSError:
        try:
            os.unlink(tmp)
        except OSError:
            pass
        raise


def _default_installer(
    name: str,
    artifact: Path,
    root: str | os.PathLike[str] | None,
) -> dict[str, Any]:
    """Рабочий установщик: распаковывает артефакт релиза в ``share/omavpn``.

    Программа целиком обновляется официальным ``install.sh``: раскладывать
    исходники поверх рабочего дерева вручную опаснее, чем позвать установщик.
    """
    share = _share_dir(root)
    if name == "tgws":
        # Прямой вызов установщика тоже не должен молча писать в share/bin:
        # рабочий бинарь живёт в ~/.local/bin/tg-ws-proxy. Без проверенного
        # контракта — manual-отказ, а не вторая реализация обновления.
        raise UpdateError(TGWS_MANUAL_REASON)
    if name == "xray-core":
        # Полный комплект обязателен: бинарник без geosite/geoip валит проверку
        # конфига, а частичная установка (новый xray + старые базы) — смесь
        # версий. Поэтому сначала проверяем архив, цели не трогаем до этого.
        staging = Path(tempfile.mkdtemp(prefix="omavpn-xray-", dir=str(_work_dir(root))))
        wanted = ("xray", *_XRAY_ASSETS)
        try:
            with zipfile.ZipFile(artifact) as archive:
                _safe_members_zip(archive, staging)
            found: dict[str, Path] = {}
            for path in sorted(staging.rglob("*")):
                if path.is_file() and path.name in wanted and path.name not in found:
                    found[path.name] = path
            missing = [asset for asset in wanted if asset not in found]
            if missing:
                raise UpdateError(
                    "в архиве Xray нет полного комплекта: нет "
                    + ", ".join(missing)
                    + " — установка отменена"
                )
            target = share / "bin"
            _install_file(found["xray"], target / "xray", mode=0o755)
            for asset in _XRAY_ASSETS:
                _install_file(found[asset], target / asset, mode=0o644)
        finally:
            shutil.rmtree(staging, ignore_errors=True)
        return {"ok": True, "version": ""}
    if name == "zapret":
        if _zapret2_installed(root):
            # Прямой вызов установщика тоже не должен писать поверх пакетного
            # /opt/zapret2: это дало бы смесь версий и ложный «успех».
            return {"ok": False, "manual": True, "error": _ZAPRET2_MANUAL_REASON}
        target = share / "zapret"
        target.parent.mkdir(parents=True, exist_ok=True)
        staging = Path(tempfile.mkdtemp(prefix="omavpn-zapret-", dir=str(_work_dir(root))))
        final: Path | None = None
        try:
            if zipfile.is_zipfile(artifact):
                with zipfile.ZipFile(artifact) as archive:
                    _safe_members_zip(archive, staging)
            else:
                with tarfile.open(artifact) as archive:
                    _safe_extract_tar(archive, staging)
            # Собираем готовый каталог на том же fs, что target, и только потом
            # подменяем: сбой копирования не оставляет полупустой zapret.
            final = Path(tempfile.mkdtemp(prefix=".omavpn-zapret-final-",
                                          dir=str(target.parent)))
            shutil.copytree(staging, final, dirs_exist_ok=True, symlinks=True)
            # Обвязка проекта (install.sh) в upstream-архив не входит. Без
            # переноса замена каталога целиком стирала её, а проверка «каталог
            # есть» возвращала успех: на диске оставался zapret без
            # zapret2-migrate.sh.
            preserved = [
                name for name in _ZAPRET_PROJECT_FILES
                if (target / name).is_file() and not (target / name).is_symlink()
            ]
            for name in preserved:
                shutil.copy2(target / name, final / name)
            missing = [name for name in preserved if not (final / name).is_file()]
            if missing:
                raise UpdateError(
                    "обновление стёрло бы обвязку omavpn: нет " + ", ".join(missing)
                    + " — установка отменена"
                )
            try:
                os.chmod(final, staging.stat().st_mode & 0o777)
            except OSError:
                pass
            _swap_staged(final, target)
            final = None
            # Проверяем уже опубликованный каталог: ошибка здесь уходит в
            # штатный откат из бэкапа, а не остаётся «успехом».
            lost = [name for name in preserved if not (target / name).is_file()]
            if lost:
                raise UpdateError(
                    "после обновления пропала обвязка omavpn: " + ", ".join(lost)
                )
        finally:
            shutil.rmtree(staging, ignore_errors=True)
            if final is not None:
                shutil.rmtree(final, ignore_errors=True)
        return {"ok": True, "version": ""}
    if name == "program":
        return _run_project_installer(root)
    raise UpdateError(f"нет установщика для компонента {name!r}")


def _project_root() -> Path:
    """Корень репозитория omavpn (пакет лежит в ``<root>/lib/omavpn_core``)."""
    return Path(__file__).resolve().parents[2]


#: Родитель (этот модуль) уже держит ``update.lock`` и зовёт CLI-обновлятор
#: дочерним процессом: второй flock на том же файле не рекурсивен и вернул бы
#: busy, хотя второго писателя нет — пишет только установщик в терминале.
LOCK_HELD_ENV = "OMAVPN_UPDATE_LOCK_HELD"


def _updater_cli(root: str | os.PathLike[str] | None = None) -> Path | None:
    """CLI-обновлятор установленного экземпляра (``None`` — не найден)."""
    local = paths.root(root) / ".local" / "bin" / "omavpn-updater"
    if local.is_file() and os.access(local, os.X_OK):
        return local
    found = shutil.which("omavpn-updater")
    return Path(found) if found else None


def _json_object(text: str) -> dict[str, Any] | None:
    """JSON-объект из вывода: целиком, затем последняя строка с ``{``."""
    chunks = [text or ""]
    chunks += [line for line in reversed((text or "").splitlines())]
    for chunk in chunks:
        chunk = chunk.strip()
        if not chunk.startswith("{"):
            continue
        try:
            data = json.loads(chunk)
        except ValueError:
            continue
        if isinstance(data, dict):
            return data
    return None


def _program_from_installed_copy(
    root: str | os.PathLike[str] | None,
) -> dict[str, Any]:
    """Обновление программы из установленной раскладки — через CLI-обновлятор.

    Рядом с ``~/.local/lib/omavpn_core`` нет ни исходников, ни ``install.sh``,
    зато есть ``omavpn-updater``: он сам закрепляет тег и коммит, качает архив
    по SHA и открывает установщик в терминале. Агент повторять этот путь не
    должен — только позвать и разобрать его JSON.
    """
    cli = _updater_cli(root)
    if cli is None:
        # Честный ручной путь вместо выдуманного ``~/.local/install.sh``.
        return {
            "ok": False,
            "manual": True,
            "error": (
                "обновление программы из установленной копии недоступно: "
                "omavpn-updater не найден. Обнови вручную из свежего репозитория"
            ),
        }
    env = dict(os.environ)
    if root is not None:
        env["HOME"] = str(paths.root(root))
    env[LOCK_HELD_ENV] = "1"
    try:
        done = subprocess.run(
            [str(cli), "--update-json", "--only", "program"],
            capture_output=True,
            text=True,
            timeout=_INSTALL_TIMEOUT,
            env=env,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise UpdateError(f"{type(exc).__name__}: {exc}") from None
    payload = _json_object(done.stdout)
    if payload is None:
        tail = (done.stdout or done.stderr or "").strip()[-400:]
        raise UpdateError(tail or f"omavpn-updater: код {done.returncode}")
    message = str(payload.get("message") or "").strip()
    if not message:
        messages = payload.get("messages")
        if isinstance(messages, list):
            message = "; ".join(str(item) for item in messages if item)
    if not payload.get("ok"):
        reason = str(payload.get("error") or message).strip()
        raise UpdateError(reason or f"omavpn-updater: код {done.returncode}")
    return {
        "ok": True,
        "deferred": bool(payload.get("deferred")),
        "updated": bool(payload.get("updated")),
        "version": str(payload.get("version") or ""),
        "message": message,
    }


def _run_project_installer(root: str | os.PathLike[str] | None) -> dict[str, Any]:
    script = _project_root() / "install.sh"
    if not script.is_file():
        # Из установленного пакета (~/.local/lib/omavpn_core) исходников и
        # install.sh рядом нет. Произвольный сценарий вместо него не запускаем:
        # зовём штатный CLI-обновлятор, который работает по закреплённому
        # коммиту. Нет и его — прежний manual-отказ, но без выдуманного пути.
        return _program_from_installed_copy(root)
    env = dict(os.environ)
    if root is not None:
        env["HOME"] = str(paths.root(root))
    try:
        done = subprocess.run(
            ["bash", str(script)],
            capture_output=True,
            text=True,
            timeout=_INSTALL_TIMEOUT,
            env=env,
        )
    except (OSError, subprocess.SubprocessError) as exc:
        raise UpdateError(f"{type(exc).__name__}: {exc}") from None
    if done.returncode != 0:
        tail = (done.stderr or done.stdout or "").strip()[-400:]
        raise UpdateError(tail or f"install.sh: код {done.returncode}")
    return {"ok": True, "version": ""}


def _default_verify(
    name: str,
    root: str | os.PathLike[str] | None,
) -> bool:
    """Проверка запуска после установки: бинарь отвечает, пакет импортируется."""
    share = _share_dir(root)
    if name == "xray-core":
        # Проверяем именно рабочий путь (bin/omavpn предпочитает
        # пользовательскую копию): корневая копия рядом не участвует, её
        # наличие не делает проверку ложной.
        binary = share / "bin" / "xray"
        if not _binary_answers(binary, ["version"]):
            return False
        return all((share / "bin" / asset).is_file() for asset in _XRAY_ASSETS)
    if name == "tgws":
        # Проверять share/bin бессмысленно: рабочий путь другой. Агент этот
        # компонент не обновляет (TGWS_MANUAL_REASON), поэтому «успех» здесь
        # запрещён даже для прямого вызова verify.
        return False
    if name == "zapret":
        target = share / "zapret"
        if not target.is_dir():
            return False
        # У настоящей установки omavpn в каталоге лежит обвязка (zapret-env.sh
        # подключают все скрипты). Проверять один «каталог существует» — ровно
        # та ошибка, из-за которой пропавший мигратор считался успехом.
        if (share / "bin").is_dir():
            return (target / "zapret-env.sh").is_file()
        return True
    if name == "program":
        lib = str(Path(__file__).resolve().parents[1])
        env = dict(os.environ)
        env["PYTHONPATH"] = lib + (os.pathsep + env["PYTHONPATH"] if env.get("PYTHONPATH") else "")
        try:
            done = subprocess.run(
                [sys.executable, "-c", "import omavpn_core"],
                capture_output=True,
                timeout=_VERIFY_TIMEOUT,
                env=env,
            )
        except (OSError, subprocess.SubprocessError):
            return False
        return done.returncode == 0
    return False


def _binary_answers(binary: Path, args: list[str]) -> bool:
    if not binary.is_file() or not os.access(binary, os.X_OK):
        return False
    try:
        done = subprocess.run(
            [str(binary), *args],
            capture_output=True,
            timeout=_VERIFY_TIMEOUT,
        )
    except (OSError, subprocess.SubprocessError):
        return False
    return done.returncode == 0


def _binary_version(binary: Path) -> str:
    """Версия из ``<бинарь> version``: первое число с точками.

    ``Xray 26.11.9 (…)`` → ``26.11.9``: в снимке версий должно лежать
    разбираемое число, иначе :func:`_is_outdated` видит «неизвестно» и
    компонент никогда не считается устаревшим. Пусто — бинарь не ответил.
    """
    if not binary.is_file() or not os.access(binary, os.X_OK):
        return ""
    try:
        done = subprocess.run(
            [str(binary), "version"],
            capture_output=True,
            text=True,
            timeout=_VERIFY_TIMEOUT,
        )
    except (OSError, subprocess.SubprocessError):
        return ""
    text = (done.stdout or "").strip() or (done.stderr or "").strip()
    first = next((line.strip() for line in text.splitlines() if line.strip()), "")
    match = re.search(r"\d+(?:\.\d+)+", first)
    return match.group(0) if match else ""


def _record_xray_version(
    version: str,
    root: str | os.PathLike[str] | None = None,
) -> None:
    """Записать фактическую версию Xray в снимок и кэши проверки.

    ``<state>/versions.json`` — источник :func:`installed_versions` и панели;
    ``<state>/updates.json`` — кэш проверки; ``<cache>/updater.json`` — кэш
    CLI-таймера (его панель читает, когда канонического кэша нет). Меняем
    только поле xray: адреса/хеши и строки других компонентов остаются как
    были. Кэшей, которых нет, не создаём — проверка обновлений сделает это
    сама. Сбой записи пробрасывается: вызывающий решает, как о нём сказать.
    """
    version = str(version or "").strip()
    if not version:
        return

    snapshot = paths.ensure_dir(paths.state_dir(root)) / "versions.json"
    versions = _versions_file(snapshot)
    legacy_key = "xray" in versions
    if versions.get("xray-core") != version or (
        legacy_key and versions.get("xray") != version
    ):
        versions["xray-core"] = version
        if legacy_key:
            versions["xray"] = version
        store.save_json(snapshot, versions)

    cache = cache_path(root)
    data = store.load_json(cache, default=None).data
    if isinstance(data, dict) and isinstance(data.get("components"), dict):
        entry = data["components"].get("xray-core")
        if not isinstance(entry, dict):
            entry = {}
            data["components"]["xray-core"] = entry
        # Установили из этого кэша — пересчитываем актуальность тем же
        # компаратором, что и проверка релизов. Раньше outdated снимался
        # безусловно: если тег и версия в сборке разошлись, панель скрывала
        # реальное расхождение.
        latest = str(entry.get("latest") or "")
        stale = _is_outdated(version, latest)
        entry["installed"] = version
        entry["outdated"] = stale
        entry["update"] = stale
        entry.pop("error", None)
        if not stale:
            data["outdated"] = [
                name for name in data.get("outdated") or [] if name != "xray-core"
            ]
        elif "xray-core" not in (data.get("outdated") or []):
            data["outdated"] = list(data.get("outdated") or []) + ["xray-core"]
        store.save_json(cache, data)

    cli_cache = _cli_cache_path(root)
    cli = store.load_json(cli_cache, default=None).data
    if isinstance(cli, dict) and isinstance(cli.get("updates"), dict):
        item = cli["updates"].get("xray")
        if isinstance(item, dict):
            item["installed"] = version
            item["update"] = _is_outdated(version, str(item.get("pinned") or ""))
            item.pop("error", None)
            store.save_json(cli_cache, cli)


def _component_targets(
    name: str,
    root: str | os.PathLike[str] | None,
) -> list[Path]:
    """Что именно мутирует установщик компонента — только эти пути.

    Никакого «всего share»: иначе откат одного компонента затирал бы чужие
    файлы и компоненты, которых установка не касалась.
    """
    home = paths.root(root)
    share = _share_dir(root)
    if name == "tgws":
        return [share / "bin" / "tg-ws-proxy"]
    if name == "xray-core":
        # Комплект: бинарник и обе гео-базы. Откат обязан вернуть каждый файл
        # к прежнему виду — или удалить его, если раньше его не было.
        return [
            share / "bin" / "xray",
            *(share / "bin" / asset for asset in _XRAY_ASSETS),
        ]
    if name == "zapret":
        return [share / "zapret"]
    if name == "program":
        # install.sh сам транзакционен для runtime; здесь — только те же
        # файлы, которые он меняет в рамках своей транзакции. Юнит/плагин не
        # трогаем: пользовательский юнит и QML живут отдельной жизнью.
        # CLI важны наравне с runtime: при сбое root-шага install.sh уже
        # перезаписал их из архива, и без бэкапа на диске осталась бы смесь
        # «новый CLI + старый пакет» вместо прежней установки.
        # Root-копия $SYS_BIN/omavpn сюда НЕ входит: она root-owned, апдейтер
        # её не меняет и откатить не может. bin/omavpn предпочитает именно её,
        # поэтому после отката человек обязан запустить ./install.sh (root он
        # запросит сам, только для своей части) — об этом говорит и текст
        # сообщения об откате.
        return [
            home / ".local" / "lib" / "omavpn_core",
            home / ".local" / "bin" / "omavpn",
            home / ".local" / "bin" / "omavpn-net-rebuild",
            home / ".local" / "bin" / "omavpn-agent",
            home / ".local" / "bin" / "omavpnctl",
            home / ".local" / "bin" / "bypass-status",
            home / ".local" / "bin" / "omavpn-updater",
            home / ".local" / "bin" / "omavpn-guard",
        ]
    raise UpdateError(f"нет набора целей для компонента {name!r}")


def _unique_sibling(path: Path, prefix: str) -> Path:
    """Свободное имя рядом с ``path`` (тот же fs)."""
    n = 1
    candidate = path.parent / f"{prefix}{os.getpid()}-{int(time.time())}"
    while os.path.lexists(candidate):
        candidate = path.parent / f"{prefix}{os.getpid()}-{int(time.time())}-{n}"
        n += 1
    return candidate


def _path_within(path: Path, base: Path) -> bool:
    """Лексическая проверка: цель не выходит за ``base`` (без symlink-resolve)."""
    root = os.path.abspath(str(base))
    target = os.path.abspath(str(path))
    return target == root or target.startswith(root + os.sep)


def _remove_path(path: Path) -> None:
    if os.path.islink(path) or os.path.isfile(path):
        os.unlink(path)
    elif os.path.isdir(path):
        shutil.rmtree(path)


#: Файлы обвязки omavpn в ``share/omavpn/zapret``. Их раскладывает install.sh;
#: upstream-архив их не содержит. Обновление компонента не должно их стирать,
#: иначе установщик сообщает успех, а мигратор и стратегия исчезают.
_ZAPRET_PROJECT_FILES = (
    "zapret-env.sh",
    "zapret-setup.sh",
    "zapret2-state.sh",
    "zapret2-migrate.sh",
    "zapret2-wan.sh",
    "zapret2-strategy.sh",
    "zapret2-strategy-install.sh",
)


def _swap_staged(staged: Path, target: Path) -> None:
    """Атомарно поставить ``staged`` на место ``target``, сохранив старый до успеха."""
    old: Path | None = None
    if os.path.lexists(target):
        old = _unique_sibling(target, ".omavpn-restore-old-")
        os.replace(target, old)
    try:
        os.replace(staged, target)
    except OSError:
        if old is not None:
            try:
                os.replace(old, target)
            except OSError:
                pass
        raise
    if old is not None:
        try:
            _remove_path(old)
        except OSError:
            # Новая цель уже на месте; старую копию уберём best-effort.
            pass


def _restore_file(source: Path, target: Path) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    fd, tmp = tempfile.mkstemp(prefix=f".{target.name}.restore-", dir=str(target.parent))
    os.close(fd)
    temp = Path(tmp)
    try:
        shutil.copy2(source, temp)
        try:
            os.chmod(temp, source.stat().st_mode & 0o777)
        except OSError:
            pass
        _swap_staged(temp, target)
    except OSError:
        try:
            os.unlink(temp)
        except OSError:
            pass
        raise


def _restore_dir(source: Path, target: Path) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    stage = Path(tempfile.mkdtemp(prefix=".omavpn-restore-", dir=str(target.parent)))
    try:
        shutil.copytree(source, stage, dirs_exist_ok=True, symlinks=True)
        try:
            os.chmod(stage, source.stat().st_mode & 0o777)
        except OSError:
            pass
        _swap_staged(stage, target)
    except (OSError, shutil.Error):
        shutil.rmtree(stage, ignore_errors=True)
        raise


def _restore_link(link: str, target: Path) -> None:
    target.parent.mkdir(parents=True, exist_ok=True)
    temp = _unique_sibling(target, ".omavpn-restore-link-")
    os.symlink(link, temp)
    try:
        _swap_staged(temp, target)
    except OSError:
        try:
            os.unlink(temp)
        except OSError:
            pass
        raise


def _default_backup(name: str, root: str | os.PathLike[str] | None) -> Path:
    """Узкий бэкап целей компонента; отсутствие цели — тоже состояние.

    Возвращается каталог с ``manifest.json`` всегда, даже если целей ещё нет:
    тогда откат знает, что новый файл надо удалить, а не «бэкапа не было».
    Неудачное копирование — исключение до установки; рабочие файлы не тронуты.
    """
    targets = _component_targets(name, root)
    base = _work_dir(root) / f"backup-{name}-{int(time.time())}-{os.getpid()}"
    n = 1
    while base.exists():
        base = _work_dir(root) / f"backup-{name}-{int(time.time())}-{os.getpid()}-{n}"
        n += 1
    files = base / "files"
    files.mkdir(parents=True, exist_ok=False)
    manifest: dict[str, Any] = {"name": name, "targets": []}
    try:
        for index, target in enumerate(targets):
            entry: dict[str, Any] = {
                "path": str(target),
                "index": index,
                "existed": False,
                "kind": "",
                "link": "",
            }
            if os.path.islink(target):
                entry.update(existed=True, kind="symlink",
                             link=os.readlink(target))
            elif os.path.isdir(target):
                entry.update(existed=True, kind="dir")
                shutil.copytree(target, files / str(index), symlinks=True)
            elif os.path.isfile(target):
                entry.update(existed=True, kind="file")
                shutil.copy2(target, files / str(index))
            elif os.path.lexists(target):
                raise UpdateError(
                    f"бэкап {target}: неподдерживаемый тип (не файл/каталог/симлинк)"
                )
            manifest["targets"].append(entry)
        (base / "manifest.json").write_text(
            json.dumps(manifest, ensure_ascii=False, indent=2) + "\n",
            encoding="utf-8",
        )
    except Exception:
        shutil.rmtree(base, ignore_errors=True)
        raise
    return base


def _default_restore(
    name: str,
    backup: Path | None,
    root: str | os.PathLike[str] | None,
) -> bool:
    """Вернуть только цели из manifest; backup при сбое не удаляется."""
    if backup is None:
        return False
    base = Path(backup)
    try:
        manifest = json.loads((base / "manifest.json").read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return False
    entries = manifest.get("targets") if isinstance(manifest, dict) else None
    if not isinstance(entries, list):
        return False
    root_path = paths.root(root)
    ok = True
    for entry in reversed(entries):
        try:
            if not isinstance(entry, dict):
                ok = False
                continue
            raw_target = str(entry.get("path") or "")
            if not raw_target:
                ok = False
                continue
            target = Path(raw_target)
            if target == root_path or not _path_within(target, root_path):
                # Ни корень, ни путь наружу: манифест не должен уметь
                # удалить/перезаписать весь HOME или чужой каталог.
                ok = False
                continue
            if not entry.get("existed"):
                _remove_path(target)
                continue
            index = entry.get("index")
            source = base / "files" / str(index)
            kind = str(entry.get("kind") or "")
            if kind == "file":
                _restore_file(source, target)
            elif kind == "dir":
                _restore_dir(source, target)
            elif kind == "symlink":
                _restore_link(str(entry.get("link") or ""), target)
            else:
                ok = False
        except (OSError, shutil.Error):
            ok = False
    return ok


def _attach_zapret2(
    result: dict[str, Any],
    root: str | os.PathLike[str] | None,
) -> dict[str, Any]:
    """Добавить снимок zapret2 к результату обновления (ok/failed не меняем)."""
    try:
        state = zapret2.status(root)
    except Exception:  # noqa: BLE001 — чтение состояния не должно ронять обновление
        return result
    result["zapret2"] = state
    if state.get("phase") == "failed":
        result.setdefault("notes", []).append(zapret2.describe(state))
    return result


def _failure(
    name: str,
    reason: str,
    *,
    failed: list[str] | None = None,
    rolled_back: list[str] | None = None,
    busy: bool = False,
    manual: bool = False,
) -> dict[str, Any]:
    result = {
        "ok": False,
        "updated": [],
        "failed": list(failed or []) + [name],
        "rolled_back": list(rolled_back or []),
        "errors": {name: reason},
    }
    if busy:
        # Отдельный признак: это не сбой установки, а честный отказ второму
        # вызову, пока первый ещё держит замок.
        result["busy"] = True
    if manual:
        # Не «обновлено»: из установленной копии нет доверенного установщика,
        # нужен ручной запуск install.sh из репозитория.
        result["manual"] = True
    return result


def update_component(
    name: str,
    *,
    root: str | os.PathLike[str] | None = None,
    installer: Callable[..., Any] | None = None,
    downloader: Callable[..., Any] | None = None,
    verify: Callable[..., Any] | None = None,
    backup: Callable[..., Any] | None = None,
    restore: Callable[..., Any] | None = None,
    url: str | None = None,
    sha256: str | None = None,
    _outer_locked: bool = False,
) -> dict[str, Any]:
    """Скачать и поставить один компонент (или ``program``) с откатом.

    Callbacks вызываются позиционно: ``downloader(url, dest)``,
    ``backup(name, root)``, ``installer(name, artifact, root)``,
    ``verify(name, root)``, ``restore(name, backup, root)``. Возврат callback'ов
    приводится через :func:`_ok`; причина — из ``error``/``reason``/``message``.

    Замок берётся до загрузки и держится через бэкап, установку, проверку и
    откат: второй вызов получает ``{"ok": false, "busy": true}``, а не
    начинает второй бэкап поверх чужой установки. ``_outer_locked`` —
    внутренний флаг для :func:`update_all`, который уже держит общий замок.
    """
    name = str(name or "").strip()
    if name not in COMPONENTS and name != "program":
        return _failure(name or "?", f"неизвестный компонент: {name!r}")

    def run_locked() -> dict[str, Any]:
        return _update_component_locked(
            name,
            root=root,
            installer=installer,
            downloader=downloader,
            verify=verify,
            backup=backup,
            restore=restore,
            url=url,
            sha256=sha256,
        )

    if _outer_locked:
        # Вызывающий (update_all) уже держит общий замок; повторный flock на
        # том же файле не рекурсивен и привёл бы к самоблокировке.
        return run_locked()
    with _update_lock(root) as (acquired, reason):
        if not acquired:
            if reason == "busy":
                return _failure(
                    name, "уже идёт обновление компонентов (update.lock)",
                    busy=True,
                )
            # Не смогли открыть файл замка (нет прав/диска) — установку не
            # начинаем: без замка возможен второй установщик поверх бэкапа.
            return _failure(name, reason)
        return run_locked()


def _update_component_locked(
    name: str,
    *,
    root: str | os.PathLike[str] | None = None,
    installer: Callable[..., Any] | None = None,
    downloader: Callable[..., Any] | None = None,
    verify: Callable[..., Any] | None = None,
    backup: Callable[..., Any] | None = None,
    restore: Callable[..., Any] | None = None,
    url: str | None = None,
    sha256: str | None = None,
) -> dict[str, Any]:
    """Тело установки; вызывающий уже держит замок обновления."""
    name = str(name or "").strip()
    if name not in COMPONENTS and name != "program":
        return _failure(name or "?", f"неизвестный компонент: {name!r}")

    if name == "tgws":
        # До url/кэша/скачивания/бэкапа/записи: ложный успех недопустим.
        return _failure(name, TGWS_MANUAL_REASON, manual=True)

    if name == "program" and installer is None:
        script = _project_root() / "install.sh"
        if not script.is_file():
            # Установленная раскладка: install.sh рядом с пакетом нет, а
            # артефакт релиза агенту не нужен — архив по закреплённому SHA
            # качает CLI-обновлятор. Локально ничего не пишем, поэтому бэкап и
            # откат здесь не нужны: результат делегирования отдаём как есть.
            try:
                delegated = _run_project_installer(root)
            except UpdateError as exc:
                return _failure(name, str(exc))
            if not _ok(delegated):
                return _failure(
                    name,
                    _detail(delegated) or "обновлятор вернул ошибку",
                    manual=bool(delegated.get("manual")),
                )
            deferred = bool(delegated.get("deferred"))
            updated = bool(delegated.get("updated")) and not deferred
            result = {
                "ok": True,
                "updated": [name] if updated else [],
                "failed": [],
                "rolled_back": [],
                "errors": {},
            }
            if deferred:
                result["deferred"] = True
            if delegated.get("message"):
                result["messages"] = [str(delegated["message"])]
            return result

    if name == "zapret" and _zapret2_installed(root):
        # До скачивания и бэкапа: zapret2 живёт пакетом, а не tarball'ом.
        # install.sh зовёт наш установщик сам, агент второй раз его не зовёт.
        return _failure(name, _ZAPRET2_MANUAL_REASON, manual=True)

    if url is None or sha256 is None:
        snapshot = cached(root)
        source = snapshot.get("components", {}).get(name)
        if not isinstance(source, dict):
            source = snapshot.get("program") if name == "program" else None
        source = source if isinstance(source, dict) else {}
        if url is None:
            url = str(source.get("url") or "")
        if sha256 is None:
            sha256 = str(source.get("sha256") or "")
    if not url:
        return _failure(name, "нет адреса загрузки: сначала выполните проверку обновлений")
    if not str(sha256 or "").strip():
        # Fail-closed: без digest нельзя убедиться, что скачано именно то, что
        # проверено. Раньше проверка молча пропускалась и ставился любой
        # артефакт по URL. Ничего не скачиваем и не трогаем share.
        return _failure(
            name,
            "нет sha256 для артефакта — обновление без проверки запрещено "
            "(fail-closed); повторите проверку обновлений или обновитесь "
            "вручную через install.sh",
            manual=True,
        )

    suffix = Path(urlsplit(url).path).suffix or ".bin"
    artifact = _work_dir(root) / f"{name}{suffix}"
    download = downloader or _default_download
    try:
        downloaded = download(url, artifact)
    except Exception as exc:  # noqa: BLE001 - сбой загрузки в отчёт
        return _failure(name, f"загрузка: {type(exc).__name__}: {exc}")
    if isinstance(downloaded, dict):
        downloaded = downloaded.get("path") or artifact
    path = Path(downloaded) if downloaded is not None else artifact
    if not path.is_file():
        return _failure(name, f"артефакт не скачан: {path}")

    if sha256:
        actual = _sha256_file(path)
        if actual.lower() != str(sha256).strip().lower():
            # Хеш скачанного не совпал — установку не начинаем вовсе.
            return _failure(name, f"sha256 не совпал: ожидалось {sha256}, получено {actual}")

    backup_path: Any = None
    try:
        backup_path = (backup or _default_backup)(name, root)
    except Exception as exc:  # noqa: BLE001 - без бэкапа установку не начинаем
        return _failure(name, f"бэкап: {type(exc).__name__}: {exc}")

    install = installer or _default_installer
    try:
        installed = install(name, path, root)
    except Exception as exc:  # noqa: BLE001 - откат ниже
        reason = f"установка: {type(exc).__name__}: {exc}"
        return _rollback(name, reason, backup_path, root, restore)

    if not _ok(installed):
        reason = _detail(installed) or "установщик вернул ошибку"
        if isinstance(installed, dict) and installed.get("manual"):
            # Ничего не меняли — откатывать нечего, и это не успешное
            # обновление: пользователю нужен ручной install.sh.
            return _failure(name, reason, manual=True)
        return _rollback(name, reason, backup_path, root, restore)

    check_run = verify or _default_verify
    try:
        alive = check_run(name, root)
    except Exception as exc:  # noqa: BLE001 - «не запустилось» тоже провал
        reason = f"проверка запуска: {type(exc).__name__}: {exc}"
        return _rollback(name, reason, backup_path, root, restore)

    if not _ok(alive):
        return _rollback(
            name, _detail(alive) or "новая версия не прошла проверку запуска", backup_path, root, restore
        )

    result = {
        "ok": True,
        "updated": [name],
        "failed": [],
        "rolled_back": [],
        "errors": {},
    }
    messages: list[str] = []
    if name == "xray-core":
        # Версию берём у фактически установленного файла, а не из тега: тег и
        # сборка могут расходиться. Сбой записи метаданных не делает установку
        # неудачной (ядро уже на диске и отвечает), но и молчать о нём нельзя.
        try:
            version = _binary_version(_share_dir(root) / "bin" / "xray")
            _record_xray_version(version, root)
            if not version:
                messages.append("версия xray не прочиталась — снимок версий не обновлён")
        except Exception as exc:  # noqa: BLE001 - метаданные не условие установки
            messages.append(f"версия xray не записана: {type(exc).__name__}: {exc}")
        messages.append(XRAY_RESTART_NOTE)
    if messages:
        result["messages"] = messages
    if name == "program":
        # install.sh уже зовёт zapret2-установщик; агент второй раз его не
        # запускает, только читает состояние. Провал zapret2 не делает
        # обновление программы неуспешным — иначе панель откатывала бы
        # рабочую программу из-за пакетного менеджера.
        _attach_zapret2(result, root)
    _prune_backups(name, root)
    return result


#: Сколько последних резервных копий компонента хранить. Каждая установка
#: Xray пишет копию бинарника и гео-баз, поэтому без лимита каталог
#: ``<cache>/updates`` растёт с каждой обновой. Самый свежий откат всегда
#: остаётся.
_BACKUP_KEEP = 3


def _prune_backups(
    name: str,
    root: str | os.PathLike[str] | None,
) -> None:
    """Оставить только последние копии компонента; сбой уборки не важен."""
    def mtime(path: Path) -> float:
        try:
            return path.stat().st_mtime
        except OSError:
            return 0.0

    try:
        work = _work_dir(root)
        paths_found = [
            path for path in work.glob(f"backup-{name}-*")
            if path.is_dir() and not path.is_symlink()
        ]
    except OSError:
        return
    paths_found.sort(key=mtime, reverse=True)
    for stale in paths_found[_BACKUP_KEEP:]:
        shutil.rmtree(stale, ignore_errors=True)


def _rollback(
    name: str,
    reason: str,
    backup_path: Any,
    root: str | os.PathLike[str] | None,
    restore: Callable[..., Any] | None,
) -> dict[str, Any]:
    """Вернуть прежнюю версию; честно сказать, удалось ли это."""
    rolled: list[str] = []
    if backup_path is not None:
        try:
            restored = (restore or _default_restore)(name, backup_path, root)
        except Exception:  # noqa: BLE001 - об ошибке отката сообщим в причине
            restored = False
        if _ok(restored):
            rolled.append(name)
        else:
            # Не скрываем, что именно осталось: путь к backup помогает
            # восстановиться вручную, если авто-откат не удался.
            reason += f"; откат не удался (backup: {backup_path})"
        if name == "program":
            # Пользовательские CLI и пакет возвращены (или попытка была), но
            # root-копию $SYS_BIN/omavpn апдейтер не трогает и не откатывает,
            # а bin/omavpn запускает именно её — без переустановки осталась бы
            # молчаливая смесь версий.
            reason += (
                f"; root-копия в {_system_bin()} не откатывается — "
                "после отката запусти ./install.sh (root он запросит сам)"
            )
    return _failure(name, reason, rolled_back=rolled)


def update_all(
    *,
    root: str | os.PathLike[str] | None = None,
    fetch: Callable[[str], Any] | None = None,
    installer: Callable[..., Any] | None = None,
    downloader: Callable[..., Any] | None = None,
    verify: Callable[..., Any] | None = None,
    backup: Callable[..., Any] | None = None,
    restore: Callable[..., Any] | None = None,
    force: bool = False,
) -> dict[str, Any]:
    """Поставить всё устаревшее под общим замком.

    Второй одновременный вызов (таймер и кнопка панели) сразу получает
    ``{"ok": false, "busy": true}`` и ничего не скачивает: иначе два прогона
    чередовали бы бэкапы и откаты одного и того же каталога.
    """
    with _update_lock(root) as (acquired, reason):
        if not acquired:
            if reason == "busy":
                return {
                    "ok": False,
                    "busy": True,
                    "updated": [],
                    "failed": [],
                    "rolled_back": [],
                    "errors": {"all": "уже идёт обновление компонентов (update.lock)"},
                }
            return {
                "ok": False,
                "updated": [],
                "failed": [],
                "rolled_back": [],
                "errors": {"lock": reason},
            }
        return _update_all_locked(
            root=root,
            fetch=fetch,
            installer=installer,
            downloader=downloader,
            verify=verify,
            backup=backup,
            restore=restore,
            force=force,
        )


def _update_all_locked(
    *,
    root: str | os.PathLike[str] | None = None,
    fetch: Callable[[str], Any] | None = None,
    installer: Callable[..., Any] | None = None,
    downloader: Callable[..., Any] | None = None,
    verify: Callable[..., Any] | None = None,
    backup: Callable[..., Any] | None = None,
    restore: Callable[..., Any] | None = None,
    force: bool = False,
) -> dict[str, Any]:
    """Тело ``update_all``; общий замок уже удерживается."""
    info = check(root=root, fetch=fetch, force=force)
    names = [str(name) for name in info.get("outdated") or [] if name in COMPONENTS]
    program = info.get("program") if isinstance(info.get("program"), dict) else {}
    if program.get("outdated"):
        names.append("program")

    result: dict[str, Any] = {
        "ok": True,
        "updated": [],
        "failed": [],
        "rolled_back": [],
        "errors": {},
    }
    if not names:
        if info.get("error"):
            result["ok"] = False
            result["errors"]["fetch"] = str(info["error"])
        return result

    for name in names:
        single = update_component(
            name,
            root=root,
            installer=installer,
            downloader=downloader,
            verify=verify,
            backup=backup,
            restore=restore,
            _outer_locked=True,
        )
        result["updated"].extend(single.get("updated") or [])
        result["failed"].extend(single.get("failed") or [])
        result["rolled_back"].extend(single.get("rolled_back") or [])
        result["errors"].update(single.get("errors") or {})
        if single.get("manual"):
            result["manual"] = True
        # deferred/messages раньше терялись: «обновить всё» возвращало пустой
        # успех, и панель не писала «установщик открыт в терминале». Теперь
        # отложенное обновление видно в общем результате и не делает ok=false.
        if single.get("deferred"):
            result["deferred"] = True
        if single.get("messages"):
            result.setdefault("messages", []).extend(single.get("messages") or [])
        for note in single.get("notes") or []:
            notes = result.setdefault("notes", [])
            if note not in notes:
                notes.append(note)
        if single.get("busy"):
            # Занятый компонент — не успех и не «нечего обновлять»: второй
            # прогон должен увидеть явный отказ, а не ok=true без изменений.
            result["busy"] = True
    if "program" in result["updated"]:
        # update_component прикладывает снимок zapret2 только к своему
        # результату; в общий словарь он не попадает. Без этого «обновить всё»
        # теряло фазу zapret2, и панель показывала старую. Установщик здесь не
        # зовём — его уже вызвал install.sh, ok/failed от статуса не зависят.
        _attach_zapret2(result, root)
    result["ok"] = not result["failed"] and not result.get("busy")
    return result
