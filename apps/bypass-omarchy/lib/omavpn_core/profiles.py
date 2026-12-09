"""Профили игр и стримов: именованные наборы доменных маршрутов (Ф3).

Профиль — это **набор маршрутов**, а не второй туннель. TUN на Linux и так
глобальный (``settings.mode=tun``, стек gvisor), поэтому профиль не поднимает
свой интерфейс, а расставляет оверрайды доменов через уже проверенный CLI:

    omavpn --json route set <domain> direct|proxy --no-restart --reason profile:<id>
    omavpn --json route unset <domain> --no-restart

Правила:

* **Никогда не перезапускаем туннель.** Все вызовы идут с ``--no-restart``:
  профили меняют только правила поверх существующего соединения.
* **Namespace через причину.** Каждая запись профиля помечена
  ``reason="profile:<id>"``. Выключение снимает только записи со своей
  причиной: ручные оверрайды пользователя и аудита маршрутов целы.
* **Хранение — только декларация.** Профили лежат в ``settings.profiles[]``
  (``config.load_settings``/``save_settings``); рантайм-статус пишет агент.
  Песочница — ``OMAVPN_ROOT``, пути берутся через :mod:`paths`.
* **Чтения пассивны.** Активность профиля проверяется разбором
  ``omavpn --json route list``; никаких действий из чтения.

Ограничение (TODO, следующая фаза): маршруты по процессу. Анти-чит игры,
OBS и голос Discord ходят по UDP/произвольным адресам, а не по доменам, и
требуют ``process_name`` в ``build_singbox()``. Пока такие профили помечены
``process_only: true``: шаблон виден в списке, но :func:`apply` возвращает
``{"ok": false, "error": "unsupported_process_rules"}`` и не трогает
маршруты. Доменные шаблоны для них — приближение (сайты/CDN), а не сама
игровая сессия; это записано в ``description`` шаблона.
"""

from __future__ import annotations

import copy
import os
import re
import time
import uuid
from contextlib import nullcontext
from typing import Any, Iterable

from . import config, paths, store, vpn

__all__ = [
    "KINDS",
    "PATHS",
    "REASON_PREFIX",
    "UNSUPPORTED_PROCESS_RULES",
    "ProfileError",
    "normalize_domain",
    "normalize_domains",
    "templates",
    "template",
    "list_profiles",
    "find",
    "create",
    "update",
    "delete",
    "validate_import_profile",
    "reconcile_routes",
    "apply",
    "remove",
    "active",
    "seed_defaults",
]

#: Виды профилей (SPEC 2.5, как в Windows-версии) плюс ``service`` —
#: веб-сервисы, доступные только через туннель (соцсети, биржи), и ``api`` —
#: API-эндпоинты LLM, к которым подключаются агенты (OpenAI, Anthropic…).
KINDS = ("game", "stream", "voice", "video", "launcher", "service", "api")
#: Куда уводить домены профиля: прямо или через туннель.
PATHS = ("direct", "proxy")
#: Причина, которой помечаются записи профиля в ``route_overrides.json``.
REASON_PREFIX = "profile:"
#: Ошибка «профиль требует процессных правил» — их в этой фазе нет.
UNSUPPORTED_PROCESS_RULES = "unsupported_process_rules"

#: Домен для ``domain_suffix`` sing-box: та же проверка, что в ``bin/omavpn``.
#: Шаблоны (``*.x.com``), IP, пустые метки и кириллица не поддерживаются.
DOMAIN_RE = re.compile(r"^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,62}$")

#: Встроенные шаблоны. ``domains`` — только то, что действительно адресуется
#: доменом; игровой UDP-трафик доменом не описать (см. TODO в docstring).
BUILTIN_TEMPLATES: tuple[dict[str, Any], ...] = (
    {
        "id": "cs2",
        "name": "CS2",
        "kind": "game",
        "path": "direct",
        "domains": [],
        "process_only": True,
        "description": "Трафик игры и VAC идёт UDP на адреса серверов — "
                       "нужен process_name, доменного приближения нет.",
    },
    {
        "id": "dota2",
        "name": "Dota 2",
        "kind": "game",
        "path": "direct",
        "domains": ["dota2.com", "valvesoftware.com"],
        "process_only": False,
        "description": "Домены закрывают сайты и CDN Valve; сама игра — UDP, "
                       "её охватит только process_name (TODO).",
    },
    {
        "id": "valorant",
        "name": "Valorant",
        "kind": "game",
        "path": "direct",
        "domains": [],
        "process_only": True,
        "description": "Vanguard и игровой трафик — службы и UDP, не домены: "
                       "нужен process_name.",
    },
    {
        "id": "roblox",
        "name": "Roblox",
        "kind": "game",
        "path": "direct",
        "domains": ["robloxlabs.com"],
        "process_only": False,
        "description": "Roblox с 10.06.2026 разблокирован в РФ — маршрут "
                       "напрямую; профиль оставлен для ручного включения при "
                       "сбоях.",
    },
    {
        "id": "warframe",
        "name": "Warframe",
        "kind": "game",
        "path": "direct",
        "domains": ["warframe.com", "digitalextremes.com", "wfcdn.com"],
        "process_only": False,
        "description": "Сайт и CDN обновлений; бой — UDP, для него нужен "
                       "process_name (TODO).",
    },
    {
        "id": "minecraft",
        "name": "Minecraft",
        "kind": "game",
        "path": "direct",
        "domains": ["minecraft.net", "mojang.com", "minecraftservices.com"],
        "process_only": False,
        "description": "Авторизация и загрузка клиента/библиотек доменные; "
                       "серверы миров — произвольные адреса.",
    },
    {
        "id": "steam-downloads",
        "name": "Steam-загрузки",
        "kind": "launcher",
        "path": "direct",
        "domains": [
            "steamcontent.com",
            "steamstatic.com",
            "steamcdn-a.akamaihd.net",
        ],
        "process_only": False,
        "description": "Загрузки Steam идут напрямую: так быстрее и не тратит "
                       "туннель.",
    },
    # Remote Play — это стрим (kind=stream, как у Twitch), а не игра: сам
    # игровой сеанс идёт UDP на прямые подсети Valve из BUILTIN_DIRECT_CIDRS
    # и по process_name (steam/steamwebhelper/streaming_client), а профиль
    # закрывает доменную часть — карту SDR-релеев и авторизацию.
    # steampowered.com живёт здесь, а не в «Steam-загрузках»: один домен —
    # один шаблон (см. test_templates_do_not_share_domains), иначе при
    # выключении одного профиля снимался бы оверрайд, нужный другому.
    {
        "id": "steam-remoteplay",
        "name": "Steam Remote Play",
        "kind": "stream",
        "path": "direct",
        "domains": [
            "steampowered.com",
            "steamcommunity.com",
            "steamusercontent.com",
        ],
        "process_only": False,
        "description": "Карта SDR-релеев приходит с api.steampowered.com "
                       "(GetSDRConfig), авторизация и аватары — с "
                       "steamcommunity/steamusercontent. Через туннель "
                       "конфиг SDR не загружается, клиент выбирает далёкий "
                       "релей и стрим лагает или теряет звук. Домены идут "
                       "напрямую; игровой сеанс (UDP) — подсети Valve и "
                       "process_name. Слишком широкий akamaihd.net сюда не "
                       "берём: под ним весь чужой CDN.",
    },
    {
        "id": "twitch",
        "name": "Twitch-стрим",
        "kind": "stream",
        "path": "proxy",
        "domains": ["twitch.tv", "ttvnw.net", "jtvnw.net", "twitchcdn.net", "ext-twitch.tv"],
        "process_only": False,
        "description": "Плеер, чат и CDN Twitch — целиком доменные, через "
                       "туннель.",
    },
    {
        "id": "obs",
        "name": "OBS",
        "kind": "video",
        "path": "direct",
        "domains": [],
        "process_only": True,
        "description": "Исходящий поток OBS идёт на ingest-сервер по адресу, "
                       "не домену: нужен process_name.",
    },
    {
        "id": "discord-voice",
        "name": "Голос Discord",
        "kind": "voice",
        "path": "direct",
        "domains": [],
        "process_only": True,
        "description": "Голос — UDP на медиасерверы Discord, доменом не "
                       "описывается: нужен process_name.",
    },
    # --- лаунчеры и магазины (сетевые/гео-ограничения) -----------------------
    {
        "id": "epic-games",
        "name": "Epic Games / Fortnite",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["epicgames.com", "epicgames.dev", "fortnite.com",
                    "unrealengine.com", "easyanticheat.net"],
        "process_only": False,
        "description": "Сетевые сбои и ограничения оплаты/региона с 2022; "
                       "трафик Epic/Fortnite — через туннель. Игровая сессия — "
                       "только процессными правилами (TODO).",
    },
    {
        "id": "ea-app",
        "name": "EA app / Origin",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["ea.com", "origin.com"],
        "process_only": False,
        "description": "EA app/Origin — сбои доступа через ТСПУ (в реестре "
                       "нет); магазин и авторизация через туннель. Сессия — "
                       "process_name (TODO).",
    },
    {
        "id": "ubisoft-connect",
        "name": "Ubisoft Connect",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["ubisoft.com", "ubi.com", "ubisoftconnect.com"],
        "process_only": False,
        "description": "Ubisoft Connect — сбои подключения (R6 Siege и др.); "
                       "магазин и авторизация через туннель. Сессия — "
                       "process_name (TODO).",
    },
    {
        "id": "battlenet",
        "name": "Battle.net / Blizzard",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["blizzard.com", "battle.net", "battlenet.com"],
        "process_only": False,
        "description": "Battle.net/Blizzard — сетевой блок с 07.2026; клиент и "
                       "авторизация через туннель. Сессия — process_name "
                       "(TODO).",
    },
    {
        "id": "riot-games",
        "name": "Riot Games",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["riotgames.com", "leagueoflegends.com", "playvalorant.com"],
        "process_only": False,
        "description": "Riot (League/Valorant) — перебои, для стабильности "
                       "нужен VPN; сайты и логин через туннель. Сессия — "
                       "process_name (TODO).",
    },
    {
        "id": "xbox",
        "name": "Xbox / Microsoft Store",
        "kind": "launcher",
        "path": "proxy",
        "domains": ["xbox.com", "xboxlive.com", "xboxservices.com"],
        "process_only": False,
        "description": "Xbox/Microsoft — точечные блокировки Xbox Live, продажи "
                       "приостановлены; сервисы и магазин через туннель.",
    },
    {
        "id": "war-thunder",
        "name": "War Thunder (Gaijin)",
        "kind": "game",
        "path": "proxy",
        "domains": ["warthunder.com", "gaijinent.com"],
        "process_only": False,
        "description": "War Thunder — лаунчер Gaijin требует VPN; сайт и логин "
                       "через туннель. Бой — process_name (TODO).",
    },
    # --- сервисы (гео/блокировка) --------------------------------------------
    {
        "id": "tumblr",
        "name": "Tumblr",
        "kind": "service",
        "path": "proxy",
        "domains": ["tumblr.com"],
        "process_only": False,
        "description": "Tumblr частично заблокирован в РФ (DNS/медиа) — через "
                       "туннель.",
    },
    {
        "id": "binance",
        "name": "Binance",
        "kind": "service",
        "path": "proxy",
        "domains": ["binance.com", "binance.cloud"],
        "process_only": False,
        "description": "Binance ушла из РФ (гео/комплаенс) — доступ через "
                       "туннель.",
    },
    {
        "id": "coinbase",
        "name": "Coinbase",
        "kind": "service",
        "path": "proxy",
        "domains": ["coinbase.com", "coinbaseusercontent.com"],
        "process_only": False,
        "description": "Coinbase ограничивает вход из РФ (санкции) — доступ "
                       "через туннель.",
    },
    # --- API-эндпоинты LLM для агентов ---------------------------------------
    {
        "id": "openai-api",
        "name": "OpenAI API",
        "kind": "api",
        "path": "proxy",
        "domains": ["api.openai.com"],
        "process_only": False,
        "description": "API OpenAI для агентов — недоступен из РФ (гео/сеть). "
                       "Домен уже в Re:filter; профиль — явный переключатель "
                       "туннеля.",
    },
    {
        "id": "anthropic-api",
        "name": "Anthropic API",
        "kind": "api",
        "path": "proxy",
        "domains": ["api.anthropic.com"],
        "process_only": False,
        "description": "API Anthropic/Claude для агентов; недоступен из РФ. "
                       "Домен в Re:filter; профиль для туннеля.",
    },
    {
        "id": "gemini-api",
        "name": "Google Gemini API",
        "kind": "api",
        "path": "proxy",
        "domains": ["generativelanguage.googleapis.com"],
        "process_only": False,
        "description": "API Gemini (generativelanguage) для агентов; из РФ "
                       "недоступен. Домен не в Re:filter — через туннель.",
    },
    {
        "id": "xai-api",
        "name": "xAI Grok API",
        "kind": "api",
        "path": "proxy",
        "domains": ["api.x.ai"],
        "process_only": False,
        "description": "API xAI/Grok для агентов; недоступен из РФ. Домен в "
                       "Re:filter; профиль для туннеля.",
    },

)


class ProfileError(ValueError):
    """Некорректный профиль или домен; ничего не записано."""


# --------------------------------------------------------------------------- #
# Модель: чтение, поиск, шаблоны
# --------------------------------------------------------------------------- #

def templates() -> list[dict[str, Any]]:
    """Копии всех встроенных шаблонов: вызывающий может править без побочек."""
    return [copy.deepcopy(item) for item in BUILTIN_TEMPLATES]


def template(template_id: Any) -> dict[str, Any] | None:
    """Шаблон по идентификатору или ``None``."""
    key = str(template_id or "").strip()
    for item in BUILTIN_TEMPLATES:
        if item["id"] == key:
            return copy.deepcopy(item)
    return None


def list_profiles(settings: dict[str, Any]) -> list[dict[str, Any]]:
    """Профили из ``settings.profiles[]`` (копии, в порядке хранения)."""
    items = settings.get("profiles") if isinstance(settings, dict) else None
    if not isinstance(items, list):
        return []
    return [copy.deepcopy(item) for item in items if isinstance(item, dict)]


def find(settings: dict[str, Any], profile_id: Any) -> dict[str, Any] | None:
    """Профиль по ``id`` — сам объект из настроек, не копия."""
    key = str(profile_id or "").strip()
    if not key:
        return None
    items = settings.get("profiles") if isinstance(settings, dict) else None
    if not isinstance(items, list):
        return None
    for item in items:
        if isinstance(item, dict) and str(item.get("id") or "") == key:
            return item
    return None


def _save(settings: dict[str, Any], root: str | os.PathLike[str] | None) -> None:
    """Записать настройки после правки ``settings.profiles`` (атомарно)."""
    config.save_settings(settings, root)


def _adopt(settings: dict[str, Any], fresh: dict[str, Any]) -> None:
    """Обновить снимок вызывающего данными, которые реально легли на диск.

    ``apply``/``remove``/``delete`` перечитывают настройки под локом, чтобы не
    затереть чужую правку. Без этой синхронизации переданный ``settings``
    остаётся старым, и следующий вызов в том же процессе (например,
    ``update`` после ``remove``) видит профиль всё ещё включённым.
    """
    settings.clear()
    settings.update(fresh)


def _now() -> int:
    return int(time.time())


def _unique_id(settings: dict[str, Any], base: str) -> str:
    """Свободный ``id``: ``base``, ``base-2``, ``base-3`` …"""
    used = {str(item.get("id") or "") for item in list_profiles(settings)}
    if base and base not in used:
        return base
    suffix = 2
    while f"{base}-{suffix}" in used:
        suffix += 1
    return f"{base}-{suffix}"


def _domains_taken_by(
    settings: dict[str, Any], domains: Iterable[Any], *, ignore_id: str = ""
) -> dict[str, str]:
    """Домен → ``id`` чужого профиля, который его уже занимает.

    Домен — ключ оверрайда в ``route_overrides.json``, поэтому два профиля с
    одним доменом конфликтуют по записи: второй либо молча проигрывает первому,
    либо (если бы перезаписывал) отбирает её при снятии. Свой профиль
    ``ignore_id`` не считается — при правке домены остаются у него же.
    """
    wanted = {str(dom) for dom in domains if isinstance(dom, str)}
    taken: dict[str, str] = {}
    if not wanted:
        return taken
    for item in list_profiles(settings):
        pid = str(item.get("id") or "")
        if not pid or pid == ignore_id:
            continue
        for dom in item.get("domains") or []:
            if isinstance(dom, str) and dom in wanted:
                taken.setdefault(dom, pid)
    return taken


def _domain_taken_error(taken: dict[str, str]) -> dict[str, Any]:
    """Отказ занять чужой домен: код, виновники и понятная подсказка."""
    pairs = dict(sorted(taken.items()))
    holders = ", ".join(f"{dom} → {pid}" for dom, pid in pairs.items())
    return {
        "ok": False,
        "error": "domain_taken",
        "domains": sorted(taken),
        "taken_by": pairs,
        "hint": "домен уже занят другим профилем: " + holders,
    }


# --------------------------------------------------------------------------- #
# Первичный засев профилей из шаблонов
# --------------------------------------------------------------------------- #

#: Маркер в state-каталоге: шаблоны уже превращены в профили один раз.
SEED_MARKER = "profiles_seeded"


def _seed_profiles(settings: dict[str, Any]) -> int:
    """Добавить по профилю на каждый туннельный шаблон — **без** сохранения.

    Чистая функция: меняет только переданный ``settings``. Засеваются только
    ``path="proxy"`` с доменами и ``process_only=False``: direct-профили не
    нужны (сервис и так идёт напрямую), а процессным нечего включать — их
    доменных маршрутов нет. Профили создаются выключенными: маршруты ставит
    только явный :func:`apply`. Если профили уже есть, список не трогается:
    засев — стартовый набор, а не синхронизация с шаблонами.
    """
    items = settings.get("profiles")
    if isinstance(items, list) and items:
        return 0
    if not isinstance(items, list):
        items = []
        settings["profiles"] = items
    added = 0
    for tpl in BUILTIN_TEMPLATES:
        if tpl.get("path") != "proxy":
            continue
        if tpl.get("process_only") or not tpl.get("domains"):
            continue
        items.append(
            {
                "id": _unique_id(settings, str(tpl["id"])),
                "name": tpl["name"],
                "kind": tpl["kind"],
                "path": tpl["path"],
                "domains": list(tpl["domains"]),
                "process_only": False,
                "builtin": True,
                "enabled": False,
                "created_at": _now(),
            }
        )
        added += 1
    return added


def seed_defaults(
    settings: dict[str, Any], root: str | os.PathLike[str] | None = None
) -> int:
    """Один раз наполнить ``settings.profiles`` шаблонами (выключенными).

    В песочнице (``OMAVPN_ROOT``, тесты) не сеет — там ``profile.list``
    должен оставаться пустым. Маркер :data:`SEED_MARKER` в state-каталоге
    гарантирует, что после удаления профилей пользователем повторного
    засева не будет. Ошибка записи маркера не отменяет уже сохранённые
    профили — наружу не всплывает.
    """
    if paths._is_sandbox(root):
        return 0
    marker = paths.state_dir(root) / SEED_MARKER
    if marker.exists():
        return 0
    added = _seed_profiles(settings)
    if added:
        _save(settings, root)
    try:
        paths.ensure_dir(marker.parent)
        marker.write_text("1\n", encoding="utf-8")
    except OSError:
        pass
    return added


# --------------------------------------------------------------------------- #
# Валидация
# --------------------------------------------------------------------------- #

def normalize_domain(value: Any) -> str:
    """Домен в том виде, в каком его поймёт ``domain_suffix`` sing-box.

    Прощаем регистр, пробелы по краям и точку в конце FQDN — как
    ``valid_domain``/``norm_domain`` в ``bin/omavpn``. Всё остальное (схема,
    путь, пустые метки, IP, кириллица) — :class:`ProfileError`: тихая «починка»
    мусора дала бы правило, которое молча не совпадает.
    """
    if not isinstance(value, str):
        raise ProfileError(f"домен должен быть строкой: {value!r}")
    text = value.strip().lower()
    if not text or ".." in text or text.startswith("."):
        raise ProfileError(f"некорректный домен: {value!r}")
    dom = text.rstrip(".")
    if not DOMAIN_RE.fullmatch(dom):
        raise ProfileError(
            f"некорректный домен: {value!r} — нужен обычный домен без схемы и пути, "
            "например twitch.tv"
        )
    return dom


def normalize_domains(values: Iterable[Any] | None) -> list[str]:
    """Список доменов: нормализация, отказ на мусоре, без дублей (порядок цел)."""
    if values is None:
        return []
    if isinstance(values, (str, bytes)) or not isinstance(values, Iterable):
        raise ProfileError("domains должен быть списком доменов")
    result: list[str] = []
    for item in values:
        dom = normalize_domain(item)
        if dom not in result:
            result.append(dom)
    return result


def _check_kind(value: Any) -> str:
    kind = str(value or "").strip().lower()
    if kind not in KINDS:
        raise ProfileError(f"kind={value!r}: нужно одно из {KINDS}")
    return kind


def _check_path(value: Any) -> str:
    path = str(value or "").strip().lower()
    if path not in PATHS:
        raise ProfileError(f"path={value!r}: нужно direct или proxy")
    return path


def _check_name(value: Any) -> str:
    name = str(value or "").strip()
    if not name:
        raise ProfileError("имя профиля не должно быть пустым")
    return name[:80]


def validate_import_profile(profile: Any) -> dict[str, Any]:
    """Проверить один профиль из файла переноса и вернуть нормализованную копию.

    Импорт не должен принимать «объект, похожий на профиль»: пустой ``{}``
    раньше проходил проверку списка и затирал рабочий профиль. Требуем
    минимум, без которого профиль нельзя ни применить, ни удалить: ``id``,
    непустое имя, ``kind``, ``path`` и корректные ``domains``.
    """
    if not isinstance(profile, dict):
        raise ProfileError("профиль должен быть объектом")
    profile_id = str(profile.get("id") or "").strip()
    if not profile_id:
        raise ProfileError("у профиля нет id")
    name = _check_name(profile.get("name"))
    kind = _check_kind(profile.get("kind"))
    path = _check_path(profile.get("path"))
    domains = normalize_domains(profile.get("domains") or [])
    enabled = profile.get("enabled", False)
    if not isinstance(enabled, bool):
        raise ProfileError("enabled должен быть true/false")
    process_only = profile.get("process_only", False)
    if not isinstance(process_only, bool):
        raise ProfileError("process_only должен быть true/false")
    cleaned = copy.deepcopy(profile)
    cleaned.update(
        {
            "id": profile_id,
            "name": name,
            "kind": kind,
            "path": path,
            "domains": domains,
            "enabled": enabled,
            "process_only": process_only,
        }
    )
    return cleaned


# --------------------------------------------------------------------------- #
# Создание, правка, удаление
# --------------------------------------------------------------------------- #

def create(
    settings: dict[str, Any],
    name: Any,
    kind: Any,
    path: Any,
    domains: Iterable[Any] | None = (),
    *,
    process_only: bool = False,
    template_id: Any = None,
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Добавить профиль в ``settings.profiles[]`` и сохранить настройки.

    Новый профиль выключен: маршруты ставит только явный :func:`apply`.
    ``template_id`` задаёт основу ``id`` (``twitch``, ``twitch-2``), чтобы
    причина ``profile:twitch`` читалась человеком.

    Домены других профилей занимать нельзя: оверрайд хранится по домену, и
    второй владелец либо молча проигрывает, либо отбирает запись при снятии.
    Ответ — ``{"ok": False, "error": "domain_taken", "taken_by": {...}}``.
    Засев из шаблонов (:func:`_seed_profiles`) пишет записи напрямую и этой
    проверкой не задет.
    """
    clean_name = _check_name(name)
    clean_kind = _check_kind(kind)
    clean_path = _check_path(path)
    clean_domains = normalize_domains(domains)
    taken = _domains_taken_by(settings, clean_domains)
    if taken:
        return _domain_taken_error(taken)
    base = str(template_id or "").strip() or f"{clean_kind}-{uuid.uuid4().hex[:8]}"
    profile = {
        "id": _unique_id(settings, base),
        "name": clean_name,
        "kind": clean_kind,
        "path": clean_path,
        "domains": clean_domains,
        "process_only": bool(process_only) or not clean_domains,
        "builtin": bool(template_id),
        "enabled": False,
        "created_at": _now(),
    }
    items = settings.get("profiles")
    if not isinstance(items, list):
        items = []
        settings["profiles"] = items
    items.append(profile)
    _save(settings, root)
    return {"ok": True, "profile": copy.deepcopy(profile)}


def update(
    settings: dict[str, Any],
    profile_id: Any,
    *,
    name: Any = None,
    kind: Any = None,
    path: Any = None,
    domains: Iterable[Any] | None = None,
    root: str | os.PathLike[str] | None = None,
    cli_path: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Изменить профиль. Применяемый профиль менять нельзя: сначала :func:`remove`.

    Иначе пришлось бы гадать, какие записи остались от старого набора и
    какие поставил пользователь между вызовами.

    При замене ``domains`` свои оверрайды ``profile:<id>`` со старых доменов,
    которых нет в новом наборе, снимаются здесь же — через ``route unset`` и
    только со своей причиной. Иначе после ``remove``/``delete`` они остались бы
    сиротами: перебор идёт по новому списку, а старая запись жила бы вечно.
    Чужие записи не трогаются. Сбой чтения маршрутов или снятия — отказ
    (``route_list_unreadable``/``route_unset_failed``) без смены набора:
    тихий мусор хуже честной ошибки. Снятые домены — в ``removed``.
    """
    profile = find(settings, profile_id)
    if profile is None:
        return {"ok": False, "error": "not_found", "id": str(profile_id or "")}
    changes_routing = path is not None or domains is not None
    if changes_routing and profile.get("enabled"):
        return {
            "ok": False,
            "error": "profile_active",
            "id": profile["id"],
            "hint": "сначала снимите профиль (enabled=false / profile.remove)",
        }
    removed: list[str] = []
    if domains is not None:
        clean_domains = normalize_domains(domains)
        taken = _domains_taken_by(settings, clean_domains, ignore_id=profile["id"])
        if taken:
            return _domain_taken_error(taken)
        old_domains = [
            str(item) for item in (profile.get("domains") or []) if isinstance(item, str)
        ]
        stale = [dom for dom in old_domains if dom not in clean_domains]
        if stale:
            current, read_error = _overrides(path=cli_path)
            if current is None:
                return {
                    "ok": False,
                    "error": "route_list_unreadable",
                    "id": profile["id"],
                    "removed": [],
                    "hint": "маршруты не прочитаны "
                            f"({read_error or 'route list'}) — набор доменов не изменён",
                }
            reason = _reason(profile["id"])
            for dom in stale:
                entry = current.get(dom)
                if not entry or entry.get("reason") != reason:
                    continue      # чужая запись: не наше дело
                ok, error = _route_unset(dom, cli_path=cli_path)
                if not ok:
                    return {
                        "ok": False,
                        "error": "route_unset_failed",
                        "id": profile["id"],
                        "removed": removed,
                        "hint": f"{dom}: {error} — набор доменов не изменён",
                    }
                removed.append(dom)
        profile["domains"] = clean_domains
        # Флаг — производная от доменов: без них профиль процессный, с ними —
        # доменный. Иначе после добавления домена `process_only` оставался бы
        # true и apply отказывал бы «unsupported_process_rules».
        profile["process_only"] = not bool(profile["domains"])
    if name is not None:
        profile["name"] = _check_name(name)
    if kind is not None:
        profile["kind"] = _check_kind(kind)
    if path is not None:
        profile["path"] = _check_path(path)
    if name is not None or kind is not None or path is not None or domains is not None:
        profile["builtin"] = False
    _save(settings, root)
    return {"ok": True, "profile": copy.deepcopy(profile), "removed": removed}


def _cli_route_domain(value: Any) -> str:
    """Нормализация ключа ``route_overrides.json`` как в ``bin/omavpn``.

    CLI читает файл через ``norm_domain``: ``strip().strip(".").lower()``.
    Поэтому ``"EXAMPLE.com."`` и ``"example.com"`` — один и тот же домен.
    """
    return str(value or "").strip().strip(".").lower()


def reconcile_routes(
    profiles_list: Iterable[Any],
    *,
    root: str | os.PathLike[str] | None = None,
    locked: bool = False,
) -> dict[str, Any]:
    """Привести ``route_overrides.json`` к списку профилей из файла переноса.

    Импорт заменяет ``settings.profiles[]`` целиком, поэтому:

    * записи ``profile:<id>``, которых нет у включённых профилей нового
      списка, снимаются — иначе удалённый профиль продолжал бы действовать;
    * записи того же профиля с доменом, которого больше нет в его списке,
      тоже снимаются (остаток от прежнего набора);
    * домены включённых профилей ставятся на их ``path`` — иначе после
      переноса на чистую установку профиль выглядел бы включённым, но правил
      бы не было;
    * чужие причины (ручные, аудит, другой профиль) не перезаписываются:
      такие домены возвращаются в ``kept``. Ключи сравниваются в той же
      нормализации, что у CLI, поэтому ``"EXAMPLE.com."`` не дублируется.

    Пишем под тем же ``state/ctrl.lock``, что и ``omavpn route set/unset``.
    ``locked=True`` — вызывающий уже держит этот лок (импорт берёт его
    первым, до ``settings.json.lock``, чтобы не спорить с ``omavpn on``).
    """
    by_id: dict[str, dict[str, Any]] = {}
    for profile in profiles_list if isinstance(profiles_list, (list, tuple)) else []:
        if not isinstance(profile, dict):
            continue
        profile_id = str(profile.get("id") or "").strip()
        if profile_id:
            by_id[profile_id] = profile
    keep_domains: dict[str, set[str]] = {}
    for profile_id, profile in by_id.items():
        if not bool(profile.get("enabled")):
            continue
        domains = profile.get("domains")
        keep_domains[_reason(profile_id)] = {
            _cli_route_domain(domain)
            for domain in (domains if isinstance(domains, list) else [])
            if isinstance(domain, str) and _cli_route_domain(domain)
        }
    keep_reasons = set(keep_domains)
    path = paths.route_overrides_path(root)
    removed: list[str] = []
    applied: list[str] = []
    kept: list[str] = []
    guard = (
        nullcontext()
        if locked
        else store.file_lock(paths.state_dir(root) / "ctrl")
    )
    with guard:
        loaded = store.load_json(path, default={})
        if not loaded.ok:
            return {
                "ok": False,
                "error": loaded.error or "route_overrides_unreadable",
                "removed": [],
                "applied": [],
                "kept": [],
                "changed": False,
            }
        data = loaded.data if isinstance(loaded.data, dict) else {}
        for domain in list(data):
            entry = data.get(domain)
            reason = str(entry.get("reason") or "") if isinstance(entry, dict) else ""
            if not reason.startswith(REASON_PREFIX):
                continue
            if (
                reason not in keep_reasons
                or _cli_route_domain(domain) not in keep_domains[reason]
            ):
                data.pop(domain, None)
                removed.append(str(domain))

        # Нормализованный индекс после очистки: CLI видит ровно один домен на
        # группу эквивалентных ключей, поэтому и мы не должны добавлять второй.
        existing: dict[str, str] = {}
        for domain in data:
            normalized = _cli_route_domain(domain)
            if normalized:
                existing[normalized] = str(domain)

        moment = _now()
        for profile_id, profile in by_id.items():
            if not bool(profile.get("enabled")):
                continue
            reason = _reason(profile_id)
            target = str(profile.get("path") or "").strip().lower()
            if target not in PATHS:
                continue
            domains = profile.get("domains")
            for domain in domains if isinstance(domains, list) else []:
                if not isinstance(domain, str) or not domain:
                    continue
                normalized = _cli_route_domain(domain)
                if not normalized:
                    continue
                key = existing.get(normalized)
                if key is not None:
                    entry = data.get(key)
                    if not isinstance(entry, dict):
                        # Краткая форма CLI ``{"домен": "direct"}`` — тоже
                        # чужое правило: не перезаписываем, оставляем как есть.
                        kept.append(domain)
                        continue
                    if str(entry.get("reason") or "") != reason:
                        # Ручное правило, аудит или другой профиль сильнее.
                        kept.append(domain)
                        continue
                    if str(entry.get("path") or "").strip().lower() != target:
                        data[key] = {
                            "path": target,
                            "reason": reason,
                            "ts": moment,
                        }
                        applied.append(domain)
                    continue
                data[domain] = {"path": target, "reason": reason, "ts": moment}
                existing[normalized] = domain
                applied.append(domain)
        if removed or applied:
            store.save_json(path, data)
    return {
        "ok": True,
        "removed": sorted(removed),
        "applied": sorted(applied),
        "kept": sorted(kept),
        "changed": bool(removed or applied),
    }


def delete(
    settings: dict[str, Any],
    profile_id: Any,
    *,
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Удалить профиль. Применяемый сначала снимает свои маршруты.

    Снятие — до удаления записи: иначе оверрайды ``profile:<id>`` остались бы
    сиротами и «висели» в маршрутах без владельца. Сбой снятия — профиль не
    удаляется (лучше честная ошибка, чем брошенные правила).

    ``changed`` — реально снятые маршруты, а не правка ``settings.json``:
    удаление профиля без правил не меняет живой туннель и не требует
    перезапуска, поэтому API не ставит ``pending_apply``.
    """
    profile = find(settings, profile_id)
    if profile is None:
        return {"ok": False, "error": "not_found", "id": str(profile_id or "")}
    removed: list[str] = []
    if profile.get("domains"):
        result = remove(settings, profile["id"], root=root)
        if not result.get("ok"):
            return {
                "ok": False,
                "error": result.get("error") or "remove_failed",
                "id": profile["id"],
                "removed": result.get("removed", []),
            }
        removed = list(result.get("removed") or [])
    # `settings` — снимок, прочитанный до снятия маршрутов: за это время CLI или
    # панель могли законно поменять настройки, и запись всего снимка затёрла бы
    # их правку. Перечитываем с диска под локом и убираем только свой профиль;
    # удалённый параллельно не воскрешаем.
    with config.settings_lock(root):
        fresh = config.load_settings(root)
        if not fresh.ok:
            payload: dict[str, Any] = {
                "ok": False,
                "error": fresh.error or "settings_unreadable",
                "id": profile["id"],
            }
            if removed:
                payload["routes_removed"] = removed
                payload["hint"] = "маршруты сняты, но профиль не удалён: настройки не прочитаны"
            return payload
        if find(fresh.data, profile["id"]) is None:
            return {"ok": False, "error": "not_found", "id": profile["id"]}
        fresh.data["profiles"] = [
            item
            for item in (fresh.data.get("profiles") or [])
            if not (isinstance(item, dict) and item.get("id") == profile["id"])
        ]
        _save(fresh.data, root)
        _adopt(settings, fresh.data)
    return {
        "ok": True,
        "id": profile["id"],
        "deleted": True,
        "routes_removed": removed,
        "changed": bool(removed),
    }


# --------------------------------------------------------------------------- #
# Применение: только через `omavpn route set/unset --no-restart`
# --------------------------------------------------------------------------- #

def _overrides(
    path: str | os.PathLike[str] | None = None,
) -> tuple[dict[str, dict[str, str]] | None, str]:
    """Текущие оверрайды из ``omavpn --json route list`` (пассивно).

    Возвращает ``(домен → {path, reason}, ошибка)``. ``None`` — прочитать не
    удалось: вызывающий сам решает, продолжать ли (маршруты при этом не
    снимаются, чтобы не задеть чужое).
    """
    data, error = vpn._call_json(["--json", "route", "list"], vpn.DEFAULT_TIMEOUT, path=path)
    if data is None:
        return None, error
    result: dict[str, dict[str, str]] = {}
    items = data.get("overrides")
    for item in items if isinstance(items, list) else []:
        if not isinstance(item, dict):
            continue
        dom = str(item.get("domain") or "").strip().lower()
        if not dom:
            continue
        result[dom] = {
            "path": str(item.get("path") or "").strip().lower(),
            "reason": str(item.get("reason") or "").strip(),
        }
    return result, ""


def _reason(profile_id: str) -> str:
    return f"{REASON_PREFIX}{profile_id}"


def _conflict_hint(kept: list[str], current: dict[str, dict[str, str]]) -> str:
    """Кто именно держит домены: другой профиль, аудит маршрутов или человек."""
    parts: list[str] = []
    for dom in kept:
        reason = str((current.get(dom) or {}).get("reason") or "")
        if reason.startswith(REASON_PREFIX):
            where = "профилем " + reason[len(REASON_PREFIX):]
        elif reason:
            where = f"чужим правилом ({reason})"
        else:
            where = "ручным правилом"
        parts.append(f"{dom} — занят {where}")
    return "; ".join(parts)


def _route_set(
    domain: str,
    path: str,
    reason: str,
    *,
    cli_path: str | os.PathLike[str] | None = None,
) -> tuple[bool, str]:
    args = ["--json", "route", "set", domain, path, "--no-restart", "--reason", reason]
    data, error = vpn._call_json(args, vpn.DEFAULT_TIMEOUT, path=cli_path)
    if data is None:
        return False, error
    if not data.get("ok", False):
        return False, str(data.get("error") or "omavpn route set вернул ok=false")
    return True, ""


def _route_unset(
    domain: str,
    *,
    cli_path: str | os.PathLike[str] | None = None,
) -> tuple[bool, str]:
    args = ["--json", "route", "unset", domain, "--no-restart"]
    data, error = vpn._call_json(args, vpn.DEFAULT_TIMEOUT, path=cli_path)
    if data is None:
        return False, error
    if not data.get("ok", False):
        return False, str(data.get("error") or "omavpn route unset вернул ok=false")
    return True, ""


def apply(
    settings: dict[str, Any],
    profile_id: Any,
    *,
    root: str | os.PathLike[str] | None = None,
    cli_path: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Включить профиль: поставить его домены на ``path`` без перезапуска.

    Идемпотентно: домены, у которых уже стоит наша причина и тот же путь,
    пропускаются — повторный вызов не плодит ни процессов, ни записей.

    Чужой оверрайд на домен (ручной ``route set``, аудит маршрутов или другой
    профиль, например старый ``profile:steam-downloads`` с ``steampowered.com``)
    не перезаписывается: он сильнее профиля, а перезапись ещё и сделала бы его
    «своим» — :func:`remove` потом снял бы настройку человека. Такие домены
    идут в ``kept`` с подсчётом ``kept_count``; профиль включается, только если
    хотя бы один домен реально его (``applied``/``skipped``). Если заняты ВСЕ
    домены, это честный отказ ``domain_conflict`` с ``hint``: вызывающему
    (виджет, агент) нельзя показывать его как успешное включение. Частичный
    случай остаётся ``ok=True`` и виден по ``kept``.

    Если ``route list`` не читается, ничего не ставим: вслепую можно затереть
    ручной оверрайд, которого мы не видели. Ответ —
    ``{"ok": False, "error": "route_list_unreadable"}``, ``enabled`` не трогаем.
    ``process_only`` не применяется: процессных правил в этой фазе нет.
    """
    profile = find(settings, profile_id)
    if profile is None:
        return {"ok": False, "error": "not_found", "id": str(profile_id or "")}
    if profile.get("process_only"):
        return {
            "ok": False,
            "error": UNSUPPORTED_PROCESS_RULES,
            "id": profile["id"],
            "process_only": True,
            "hint": "профиль требует process_name в build_singbox — пока не поддержано",
        }
    domains = [str(item) for item in (profile.get("domains") or []) if isinstance(item, str)]
    if not domains:
        return {"ok": False, "error": "no_domains", "id": profile["id"]}

    reason = _reason(profile["id"])
    target = str(profile.get("path") or "")
    current, read_error = _overrides(path=cli_path)
    if current is None:
        return {
            "ok": False,
            "error": "route_list_unreadable",
            "id": profile["id"],
            "applied": [],
            "skipped": [],
            "kept": [],
            "failed": [],
            "changed": False,
            "hint": "маршруты не прочитаны "
                    f"({read_error or 'route list'}) — профиль не применён, "
                    "чтобы не затереть чужие правила",
        }

    applied: list[str] = []
    skipped: list[str] = []
    kept: list[str] = []
    failed: list[dict[str, str]] = []
    for dom in domains:
        entry = current.get(dom)
        if entry and entry.get("reason") != reason:
            # Чужое решение (человек, аудит, другой профиль) не трогаем.
            kept.append(dom)
            continue
        if entry and entry.get("path") == target:
            skipped.append(dom)
            continue
        ok, error = _route_set(dom, target, reason, cli_path=cli_path)
        if ok:
            applied.append(dom)
        else:
            failed.append({"domain": dom, "error": error})

    result: dict[str, Any] = {
        "ok": not failed,
        "id": profile["id"],
        "path": target,
        "applied": applied,
        "skipped": skipped,
        "kept": kept,
        "kept_count": len(kept),
        "failed": failed,
        "changed": bool(applied),
    }
    if failed:
        result["error"] = failed[0]["error"] or "route_set_failed"
        return result
    if kept and not applied and not skipped:
        # Ни одного своего правила не поставлено: это конфликт, а не успех.
        result["ok"] = False
        result["error"] = "domain_conflict"
        result["hint"] = _conflict_hint(kept, current)
        return result

    profile["enabled"] = bool(applied or skipped)
    # `settings` — снимок, прочитанный вызывающим до постановки маршрутов. За
    # это время CLI или панель могли законно поменять настройки, и запись всего
    # снимка затёрла бы их правку. Перечитываем с диска под локом и меняем
    # только `enabled` своего профиля; удалённый параллельно не воскрешаем.
    with config.settings_lock(root):
        fresh = config.load_settings(root)
        if not fresh.ok:
            return {
                "ok": False,
                "error": fresh.error or "settings_unreadable",
                "id": profile["id"],
            }
        stored = find(fresh.data, profile["id"])
        if stored is None:
            return {"ok": False, "error": "not_found", "id": profile["id"]}
        stored["enabled"] = bool(applied or skipped)
        try:
            _save(fresh.data, root)
        except (config.SettingsError, OSError) as exc:
            # Маршруты уже стоят: молчать нельзя — иначе вызывающий решит, что
            # профиль не включён, хотя правила на месте, и не увидит причину.
            result["ok"] = False
            result["error"] = "settings_save_failed"
            result["hint"] = f"маршруты поставлены, но настройки не сохранены: {exc}"
            return result
        _adopt(settings, fresh.data)
    return result


def remove(
    settings: dict[str, Any],
    profile_id: Any,
    *,
    root: str | os.PathLike[str] | None = None,
    cli_path: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Снять только свои маршруты: записи с ``reason="profile:<id>"``.

    Чужой оверрайд на тот же домен (ручной или от аудита) не трогается — он
    сильнее профиля по смыслу. Со своей причиной снимаются и записи, которых
    уже нет в списке доменов профиля (сироты прежних ``update``): удалять их
    некому, а жить без владельца они не должны. Если список маршрутов
    прочитать нельзя, ничего не снимаем: вслепую можно стереть правило
    пользователя.
    """
    profile = find(settings, profile_id)
    if profile is None:
        return {"ok": False, "error": "not_found", "id": str(profile_id or "")}
    reason = _reason(profile["id"])
    domains = [str(item) for item in (profile.get("domains") or []) if isinstance(item, str)]

    current, read_error = _overrides(path=cli_path)
    if current is None:
        return {
            "ok": False,
            "error": read_error or "route_list_failed",
            "id": profile["id"],
            "removed": [],
        }

    removed: list[str] = []
    kept: list[str] = []
    failed: list[dict[str, str]] = []
    # Домены профиля плюс осиротевшие записи с нашей же причиной (могли
    # остаться от прежних версий update, когда старый набор не чистился):
    # для remove они такие же «свои», и оставлять их без владельца нельзя.
    candidates = list(domains)
    for dom, entry in current.items():
        if dom not in candidates and entry.get("reason") == reason:
            candidates.append(dom)
    for dom in candidates:
        entry = current.get(dom)
        if not entry or entry.get("reason") != reason:
            if entry and dom in domains:
                kept.append(dom)
            continue
        ok, error = _route_unset(dom, cli_path=cli_path)
        if ok:
            removed.append(dom)
        else:
            failed.append({"domain": dom, "error": error})

    result: dict[str, Any] = {
        "ok": not failed,
        "id": profile["id"],
        "removed": removed,
        "kept": kept,
        "failed": failed,
        "changed": bool(removed),
    }
    if failed:
        result["error"] = failed[0]["error"] or "route_unset_failed"
        return result

    # Снимок `settings` мог устареть, пока снимали маршруты. Перечитываем диск
    # под локом и гасим только свой профиль: чужие правки не теряются,
    # удалённый параллельно профиль не воскрешаем.
    with config.settings_lock(root):
        fresh = config.load_settings(root)
        if not fresh.ok:
            result["ok"] = False
            result["error"] = fresh.error or "settings_unreadable"
            result["hint"] = "маршруты сняты, но настройки не прочитаны — профиль остался включённым"
            return result
        stored = find(fresh.data, profile["id"])
        if stored is None:
            result["ok"] = False
            result["error"] = "not_found"
            return result
        stored["enabled"] = False
        _save(fresh.data, root)
        _adopt(settings, fresh.data)
    return result


def active(
    settings: dict[str, Any],
    *,
    cli_path: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Какие профили реально включены — сверка настроек с оверрайдами.

    Активен профиль, у которого ``enabled`` и есть хотя бы одна запись с
    ``reason="profile:<id>"``. Обратное тоже важно: маркеры есть, а профиль
    выключен или удалён — это ``orphans`` (следы прошлого сбоя), а не активный
    профиль; ``orphan_domains`` показывает, какие правила остались.
    Только чтение ``route list``, действий нет.
    """
    current, error = _overrides(path=cli_path)
    if current is None:
        return {"ok": False, "error": error, "profiles": [], "orphans": []}

    by_reason: dict[str, list[str]] = {}
    for dom, entry in current.items():
        reason = entry.get("reason") or ""
        if not reason.startswith(REASON_PREFIX):
            continue
        by_reason.setdefault(reason[len(REASON_PREFIX):], []).append(dom)

    result: list[dict[str, Any]] = []
    orphans: list[str] = []
    profiles_list = list_profiles(settings)
    known = {str(profile.get("id") or "") for profile in profiles_list}
    for profile in profiles_list:
        pid = str(profile.get("id") or "")
        domains = by_reason.get(pid) or []
        if profile.get("enabled") and domains:
            result.append(
                {
                    "id": pid,
                    "name": str(profile.get("name") or ""),
                    "kind": str(profile.get("kind") or ""),
                    "path": str(profile.get("path") or ""),
                    "domains": domains,
                }
            )
        elif domains and not profile.get("enabled"):
            orphans.append(pid)
    # Причина без профиля — тоже сирота: профиль удалён (например, импортом),
    # а оверрайд остался. Раньше такая запись не показывалась вообще.
    for pid in sorted(by_reason):
        if pid and pid not in known and pid not in orphans:
            orphans.append(pid)
    orphan_domains = {
        pid: sorted(by_reason.get(pid) or []) for pid in orphans
    }
    return {
        "ok": True,
        "profiles": result,
        "orphans": orphans,
        "orphan_domains": orphan_domains,
    }
