"""Чистое ядро updates — версии, разбор релиза, владение URL (4E, D-034).

База — чистые функции bypass-tray v2.0.3.1 (``app_update.py``/``updates.py``)
и атомы omavpn 4.1.2 (``updater.py``): сравнение версий приложения (tray),
разбор GitHub-релиза и выбор архива по точному имени (tray), проверка
безопасности URL (tray), пакетное сравнение версий (omarchy — pacman/AUR
``epoch:version-pkgrel``). Сравнение версий omarchy для НЕпакетных версий
переиспользует ``core/domain/versions.version_key`` (побайтово идентичен
omarchy ``updater._version_key`` — 2A), поэтому здесь он не дублируется.

Шов «partial + явная установка по дефолту» (PLAN §9 фаза 4): флаг partial
— это результат оркестрации проверки (часть пакетов не проверилась — I/O),
решение «явная установка по дефолту» — прикладное (миграция
``auto_update_components`` — 4A ``migrate_auto_update``). Здесь — чистые
решения без I/O.

Что НЕ перенесено и почему (фаза 5): HTTP-загрузки (``_fetch_release``/
``_fetch_json``/``zapret2_release``), кэш-файлы, скачивание/распаковка
архивов, UAC-эскалация (порт Elevation), написание/запуск скрипта
(``self_update``), оркестрация (``latest_release``/``check``/``start``),
флаг partial из результатов проверки (I/O-оркестрация), сценарии
«частичный сбой GitHub»/«отказ UAC»/«прерванная публикация» — на фейковых
портах Http/Process/Elevation (сервисный уровень, фаза 5).
"""

from __future__ import annotations

import re
import urllib.parse
from typing import Any

from bypass_manager.core.domain.versions import version_key

# ---------------------------------------------------------------- tray

#: Фиксированное имя релизного архива: CI и локальная сборка дают одно и то
#: же, а ``latest_release`` выбирает ассет по точному имени, а не «первый zip».
ASSET_TEMPLATE = "obhody-{version}.zip"

#: Разрешённые домены ссылок обновления (копия tray ``updates.py``).
ALLOWED_UPDATE_HOSTS = {
    "github.com", "codeload.github.com", "api.github.com",
    "objects.githubusercontent.com",
}


def version_tuple(text: str) -> tuple[int, ...] | None:
    """«v2.0.10» → ``(2, 0, 10)``; ``None``, если это не числовая версия.

    Копия tray ``_version_tuple``. Сравнивать строки нельзя: «2.0.10» как
    текст меньше «2.0.9». Суффикс пререлиза отбрасывается — такие релизы
    всё равно не ставим. ОТЛИЧИЕ от ``versions.version_key`` (омарчи):
    tray-алгоритм требует все-цифровые части и режет пререлиз по ``-``/``+``,
    без поиска версии в середине строки и без срезки хвостовых нулей.
    """
    raw = str(text or "").strip()
    if not raw:
        return None
    raw = raw.lstrip("vV")
    for separator in ("-", "+"):
        if separator in raw:
            raw = raw.split(separator, 1)[0]
    parts = raw.split(".")
    # issue #3 ревью, H07: ``str.isdigit`` принимает юникод-цифры (``²``,
    # ``١``), которые ``int`` не берёт, и «2.²» давал ValueError вместо
    # честного None/False. Ограничиваем формат ASCII-цифрами и страхуемся
    # на исключении преобразования (чрезмерно длинные части).
    if not parts or any(not part.isascii() or not part.isdigit()
                        for part in parts):
        return None
    try:
        return tuple(int(part) for part in parts)
    except ValueError:
        return None


def is_newer(installed: str, latest: str) -> bool:
    """Установленная версия строго старше последней (копия tray ``_is_newer``)."""
    have = version_tuple(installed)
    want = version_tuple(latest)
    if have is None or want is None:
        return False
    size = max(len(have), len(want))
    have += (0,) * (size - len(have))
    want += (0,) * (size - len(want))
    return have < want


def core_outdated(installed: Any, pinned: Any) -> bool:
    """«Ядро устарело» (PLAN §13, D-054): закреплённая версия новее
    установленной.

    Сравнение — доменный ``is_newer`` (числовые точечные кортежи,
    префикс ``v`` и пререлиз отбрасываются); битая/пустая версия —
    ``False`` (нельзя подтвердить устаревание — честный отказ, апдейтер
    платформы не должен ломаться на мусоре). Вызывающий (платформенный
    апдейтер: ``app_update.py``/install.sh) передаёт установленную
    версию ядра (``bypass_manager.__version__``) и закреплённый тег/
    версию, которую пинит приложение. PLAN §13 называл место
    «core/services/updates» — сравнение чистое, атом живёт в домене
    (сервисный слой I/O не добавляет; D-054).
    """
    return is_newer(str(installed or ""), str(pinned or ""))


def _asset_size(value) -> int:
    """Числовое поле размера ассета: мусор (``"?"``) — 0, а не ValueError.

    issue #3 ревью, H06: повреждённые метаданные одного релиза не должны
    ронять проверку всего источника (и соседних) — на границе релиза
    нормализуем поле в честное число.
    """
    try:
        return int(value)
    except (TypeError, ValueError):
        return 0


def release_from(data: dict) -> dict:
    """Нормализация записи релиза (копия tray ``_release_from``)."""
    return {
        "tag": str(data.get("tag") or ""),
        "version": str(data.get("version") or ""),
        "url": str(data.get("url") or ""),
        "size": _asset_size(data.get("size")),
        "digest": str(data.get("digest") or ""),
        "published_at": str(data.get("published_at") or ""),
    }


def safe_url(url: str) -> str:
    """Проверяет схему и домен; возвращает URL или бросает ``ValueError``.

    Копия tray ``updates._safe_url``: только https и разрешённые домены
    GitHub (или ``*.githubusercontent.com``).
    """
    parts = urllib.parse.urlsplit(str(url or ""))
    host = (parts.hostname or "").lower()
    if parts.scheme != "https" or not host:
        raise ValueError("разрешены только https-ссылки GitHub")
    if host not in ALLOWED_UPDATE_HOSTS and not host.endswith(
            ".githubusercontent.com"):
        raise ValueError(f"домен не разрешён: {host}")
    return str(url)


def parse_release(data: dict) -> dict | None:
    """Выбирает релиз и его архив; пререлизы и черновики пропускает.

    Копия tray ``_parse_release``. Ассет ищется по точному имени
    ``obhody-<version>.zip``: у разных прогонов сборки могли быть разные
    архивы, и «первый zip» ставил бы неполный состав. Ссылка архива
    проверяется ``safe_url`` (https + разрешённый домен).
    """
    if not isinstance(data, dict):
        return None
    if data.get("prerelease") or data.get("draft"):
        return None
    tag = str(data.get("tag_name") or "").strip()
    if not tag:
        return None
    version = tag.lstrip("vV")
    wanted = ASSET_TEMPLATE.format(version=version).casefold()
    asset = None
    for item in data.get("assets") or []:
        item = item if isinstance(item, dict) else {}
        name = str(item.get("name") or "").casefold()
        url = str(item.get("browser_download_url") or "")
        if name == wanted and url:
            asset = item
            break
    if asset is None:
        return None
    url = str(asset.get("browser_download_url") or "")
    try:
        safe_url(url)
    except ValueError:
        return None
    return {
        "tag": tag,
        "version": version,
        "url": url,
        # issue #3 ревью, H06: размер — через безопасную нормализацию.
        "size": _asset_size(asset.get("size")),
        "digest": str(asset.get("digest") or ""),
        "published_at": str(data.get("published_at") or ""),
    }


# -------------------------------------------------------------- omarchy

#: Строгая версия пакета: ``[epoch:]version[-pkgrel]`` (pacman/AUR, zapret2).
PACKAGE_RE = re.compile(r"^(?:(\d+):)?(\d+(?:\.\d+)*)(?:-(\d+))?$")

#: Явная эпоха пакета (``1:1.0.8-1``): без неё у тега релиза эпохи нет.
EPOCH_PREFIX = re.compile(r"^\d+:")


def strip_v(text) -> str:
    """Версия без ведущего ``v``: «v4.0.11» и «4.0.11» — одно и то же.

    Копия omarchy ``_strip_v``.
    """
    value = str(text or "").strip()
    if value[:1] in ("v", "V"):
        value = value[1:].strip()
    return value


def package_key(text) -> tuple[int, tuple[int, ...], int] | None:
    """Ключ версии пакета: ``(epoch, кортеж чисел, pkgrel)`` или ``None``.

    Копия omarchy ``_package_key``. ``version_key`` намеренно не трогаем:
    он обрезает хвост после первого нецифрового символа вдобавок к одной
    точке, поэтому ``1.0.8-1`` и ``1.0.8-2`` для него равны. Для сверки
    установленного с latest нужна именно пакетная ревизия: без неё панель
    скрывала обновление zapret.
    """
    value = strip_v(text)
    match = PACKAGE_RE.fullmatch(value)
    if match is None:
        return None
    epoch = int(match.group(1) or 0)
    parts = tuple(int(piece) for piece in match.group(2).split("."))
    pkgrel = int(match.group(3) or 0)
    return epoch, parts, pkgrel


def package_compare(installed, latest) -> int | None:
    """Сравнить пакетные версии: ``-1/0/1``; ``None`` — не пакетные.

    Копия omarchy ``_package_compare``. ``epoch`` сравнивается, только
    когда он явно указан у обеих сторон: тег релиза (``v1.0.8``) эпохи не
    несёт, и упаковочная эпоха установленного пакета (``1:1.0.7-1``) не
    должна скрывать обновление upstream. Кортеж чисел выравнивается нулями
    (``4.0 == 4.0.0``), затем сравнивается ``pkgrel`` (``1.0.8-1 < 1.0.8-2``).
    """
    have = package_key(installed)
    want = package_key(latest)
    if have is None or want is None:
        return None
    epoch_have, version_have, rel_have = have
    epoch_want, version_want, rel_want = want
    have_epoch = EPOCH_PREFIX.match(strip_v(installed)) is not None
    want_epoch = EPOCH_PREFIX.match(strip_v(latest)) is not None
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


def is_outdated(installed, latest) -> bool:
    """Установленная версия старше последней (копия omarchy ``_is_outdated``).

    G5: пустая — не устарела. Сначала пакетное сравнение
    (``package_compare``: epoch/version/pkgrel), без него ``1.0.8-1`` и
    ``1.0.8-2`` выглядели равными. Если версии не пакетные — прежний разбор
    через ``versions.version_key`` (побайтово идентичен omarchy
    ``_version_key``, 2A). Неразборчивая версия — «неизвестно», а не «старая».
    """
    have_raw = str(installed or "").strip()
    want_raw = str(latest or "").strip()
    if not have_raw or not want_raw:
        return False
    comparison = package_compare(have_raw, want_raw)
    if comparison is not None:
        return comparison < 0
    have = version_key(have_raw)
    want = version_key(want_raw)
    if have is None or want is None:
        # Неразборчивая установленная версия — «неизвестно», а не «старая».
        return False
    return have < want
