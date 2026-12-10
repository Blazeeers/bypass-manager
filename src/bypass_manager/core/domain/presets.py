"""Готовые сценарии настроек: один клик вместо нескольких переключателей
(фаза 2, подшаг 2C, листовой модуль).

Сценарий — это только значения реальных ключей настроек приложения:

* ``routing_mode`` — какие маршруты строить (``normal`` — обычные правила,
  ``all`` — весь трафик через VPN);
* ``youtube_via_vpn`` — YouTube через туннель или через обход DPI;
* ``blocked_list_enabled`` — подключать список заблокированных (Re:filter);
* ``discord_via`` — Discord голосом и данными через zapret или VPN;
* ``strict_route`` — строгая маршрутизация (kill switch): без утечек мимо VPN.

Профили, серверы, подписку и пользовательские маршруты сценарий не знает и не
трогает: какие сайты вести через VPN и каким сервером — выбор пользователя.

Модуль чистый: :func:`apply` НЕ меняет переданный словарь — возвращает
НОВЫЙ (значения сценария + снимок) и ничего не пишет на диск. Сохранение —
дело вызывающего, поэтому сценарий можно примерить до нажатия «Сохранить»
(D-050: чистота — единый контракт для обоих приложений).

Активный сценарий определяется по ``settings.scenario_snapshot`` — снимку
значений, который положил :func:`apply`. Если пользователь потом поменял один
из ключей руками, :func:`active` сообщает ``changed=True`` и перечисляет
изменённые ключи; сам снимок при этом не переписывается.

Происхождение (PLAN.md §4, D-022): база — bypass-omarchy 4.1.2
``presets.py``; адаптации — параметр ``defaults`` (ядро не импортирует
конфиг приложения; вызывающий передаёт свои дефолты — без него отсутствующие
ключи сравниваются с ``None``) и чистота ``apply`` (D-050: решение
владельца 10.12.2026 — единый контракт «чистота + снимок»; каталог —
параметр ``catalog``: omarchy и tray имеют продуктовые каталоги). Склад
``tray_*`` первого слоя (D-036: «новый словарь + matching-active») —
устаревший, удаление 5H; сценарный слой (4K) — живой.
"""

from __future__ import annotations

import copy
from collections.abc import Sequence
from typing import Any

from bypass_manager.core.domain import config as core_config

__all__ = [
    "PRESETS",
    "PRESET_KEYS",
    "PresetError",
    "presets",
    "get",
    "title",
    "apply",
    "active",
    # tray-сторона (D-036): каталог; matching-атомы устарели (D-050), 5H
    "TRAY_PRESETS",
    "tray_get",
    "tray_title",
    "tray_apply",
    "tray_matches",
    "tray_active",
    # tray-сценарии новичков (хвост D-036, подшаг 4K)
    "TRAY_SCENARIOS",
    "TRAY_ZAPRET_MISSING_WARNING",
    "tray_get_scenario",
    "tray_apply_scenario",
    "tray_scenario_state",
]

#: Ключи, которые сценарий имеет право менять. Всё остальное — не его дело.
PRESET_KEYS = (
    "routing_mode",
    "youtube_via_vpn",
    "blocked_list_enabled",
    "discord_via",
    "strict_route",
)

#: Упорядоченный список сценариев. Каждый задаёт полный набор ключей, иначе
#: один и тот же конфиг подходил бы сразу под два сценария и подсветка чипа
#: была бы случайной.
PRESETS: tuple[dict[str, Any], ...] = (
    {
        "id": "just",
        "title": "Просто работает",
        "hint": "Обычный трафик — напрямую; проблемное — через обход DPI и tg-ws. "
                "VPN — только когда обход не справляется. YouTube — через DPI, "
                "не через туннель.",
        "values": {
            "routing_mode": "normal",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "discord_via": "zapret",
            "strict_route": False,
        },
    },
    {
        "id": "max",
        "title": "Максимум",
        "hint": "Весь трафик через VPN, Discord тоже, со строгой маршрутизацией "
                "(kill switch). Максимум надёжности и приватности, дороже по "
                "трафику и скорости.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
            "discord_via": "vpn",
            "strict_route": True,
        },
    },
)

_BY_ID: dict[str, dict[str, Any]] = {item["id"]: item for item in PRESETS}


class PresetError(ValueError):
    """Неизвестный сценарий или некорректный словарь настроек."""


def _default(defaults: dict[str, Any] | None, key: str) -> Any:
    """Дефолт ключа из переданных приложением значений (или ``None``)."""
    return (defaults or {}).get(key)


def presets(catalog: Sequence[dict[str, Any]] = PRESETS) -> list[dict[str, Any]]:
    """Копии всех сценариев каталога — вызывающий может править без побочек."""
    return [copy.deepcopy(item) for item in catalog]


def _find(catalog: Sequence[dict[str, Any]],
          preset_id: Any) -> dict[str, Any] | None:
    """Сценарий из каталога по id или ``None`` (линейно: каталоги малы)."""
    key = str(preset_id or "").strip()
    for item in catalog:
        if item["id"] == key:
            return item
    return None


def get(preset_id: Any,
        *, catalog: Sequence[dict[str, Any]] = PRESETS) -> dict[str, Any] | None:
    """Сценарий по id или ``None`` (копия — вызывающий может править)."""
    item = _find(catalog, preset_id)
    return copy.deepcopy(item) if item is not None else None


def title(preset_id: Any,
          *, catalog: Sequence[dict[str, Any]] = PRESETS) -> str:
    """Название сценария для журнала; неизвестный id — пустая строка."""
    item = _find(catalog, preset_id)
    return str(item["title"]) if item else ""


def _normalise(key: str, value: Any) -> Any:
    """Значение в сравнимом виде: те же правила, что у конфига приложения.

    Загруженные настройки уже нормализованы, но ``active`` может получить
    сырой словарь (тест, будущий вызов из CLI) — строка ``"true"`` в булевом
    ключе не должна выглядеть как «пользователь поменял».
    """
    if key in ("youtube_via_vpn", "blocked_list_enabled"):
        if isinstance(value, str):
            text = value.strip().lower()
            if text in ("1", "true", "yes", "on", "да"):
                return True
            if text in ("0", "false", "no", "off", "нет"):
                return False
        return bool(value)
    if key == "routing_mode":
        return str(value or "").strip().lower()
    if key == "discord_via":
        return str(value or "").strip().lower()
    return value


def _same(key: str, got: Any, want: Any) -> bool:
    return _normalise(key, got) == _normalise(key, want)


def _matches(values: dict[str, Any], target: dict[str, Any],
             defaults: dict[str, Any] | None = None) -> bool:
    """Совпадает ли набор значений со значениями сценария по его ключам."""
    for key, want in target.items():
        if not _same(key, values.get(key, _default(defaults, key)), want):
            return False
    return True


def apply(settings: dict[str, Any], preset_id: Any, *,
          catalog: Sequence[dict[str, Any]] = PRESETS,
          defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Применить сценарий к словарю настроек и запомнить снимок.

    Меняются только ключи сценария; остальные значения (профили, серверы,
    маршруты, подписка) остаются нетронутыми. Функция ЧИСТАЯ (D-050:
    единый контракт «чистота + снимок»): ``settings`` не меняется — новый
    словарь (значения сценария + снимок) возвращается в ``"settings"``;
    сохранение — дело вызывающего.

    Возвращает ``{"ok", "id", "title", "values", "changed", "settings"}``,
    где ``changed`` — ключи, чьё значение действительно изменилось
    (сравнение с текущим ``settings`` и ``defaults``), ``settings`` —
    новый конфиг. Неизвестный id — :class:`PresetError`, настройки при этом
    не тронуты.
    """
    preset = _find(catalog, preset_id)
    if preset is None:
        raise PresetError(f"неизвестный сценарий: {preset_id!r}")
    if not isinstance(settings, dict):
        raise PresetError("настройки должны быть объектом")

    values = dict(preset["values"])
    changed = [
        key
        for key, want in values.items()
        if not _same(key, settings.get(key, _default(defaults, key)), want)
    ]
    new_settings = dict(settings)
    new_settings.update(values)
    new_settings["scenario_snapshot"] = dict(values)
    return {
        "ok": True,
        "id": preset["id"],
        "title": preset["title"],
        "values": dict(values),
        "changed": changed,
        "settings": new_settings,
    }


def active(settings: dict[str, Any], *,
           catalog: Sequence[dict[str, Any]] = PRESETS,
           defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Активный сценарий и признаки ручной правки.

    Сценарий считается применённым, только если в настройках есть
    ``scenario_snapshot``: сам по себе совпадающий набор значений ещё не
    значит, что его выбрали из списка. Идентификатор ищется по снимку
    (сопоставление с каталогом), а ``changed`` сравнивает текущие значения
    со снимком — так правка одного ключа не теряет сценарий, но честно
    показывает «изменено вручную».

    Ничего не бросает: битый снимок — это «сценария нет».
    """
    if not isinstance(settings, dict):
        return {"id": "", "active": False, "changed": False,
                "changed_keys": [], "values": {}}

    snapshot = settings.get("scenario_snapshot")
    if not isinstance(snapshot, dict) or not snapshot:
        return {"id": "", "active": False, "changed": False,
                "changed_keys": [], "values": {}}

    applied_id = ""
    for preset in catalog:
        if _matches(snapshot, preset["values"], defaults):
            applied_id = preset["id"]
            break

    changed_keys = [
        key
        for key, want in snapshot.items()
        if not _same(key, settings.get(key, _default(defaults, key)), want)
    ]
    values = {
        key: settings.get(key, _default(defaults, key))
        for key in snapshot
    }
    return {
        "id": applied_id,
        "active": bool(applied_id),
        "changed": bool(changed_keys),
        "changed_keys": changed_keys,
        "values": values,
    }


# ---- tray-сторона: каталог и устаревший matching-склад (D-036 → D-050) ----
#
# D-050 (решение владельца 10.12.2026): контракты слиты — единые
# ``apply``/``active`` выше («чистота + снимок», каталог — параметр).
# Атомы первого слоя с префиксом ``tray_`` (``tray_get``/``tray_title``/
# ``tray_apply``/``tray_matches``/``tray_active``) несут СТАРУЮ tray-
# семантику («новый словарь + matching-active», снимка нет) — устарели,
# удаление 5H. ``TRAY_PRESETS`` остаётся: каталог для tray-приложения
# (передаётся в ``catalog``) + golden. Шов ``defaults`` — тот же, что у
# единого контракта. Подсистема сценариев новичков (``tray_get_scenario``/
# ``tray_apply_scenario``/``tray_scenario_state``) — в секции ниже
# (подшаг 4K, хвост D-036) — живая, унификации не подлежит.

#: Каталог tray: 4 сценария маршрутизации (копия bypass-tray ``presets.py``).
TRAY_PRESETS: list[dict[str, Any]] = [
    {
        "id": "zapret",
        "title": "Под zapret",
        "hint": "Заблокированное из списка Re:filter идёт через VPN, а YouTube "
                "и Discord остаются под zapret. Так настроено по умолчанию.",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
        },
    },
    {
        "id": "vpn",
        "title": "Всё через VPN",
        "hint": "Весь трафик, кроме РФ и локальной сети, идёт через VPN; YouTube "
                "принудительно через VPN. Общий список заблокированных в этом "
                "режиме не нужен — он выключен.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": False,
        },
    },
    {
        "id": "telegram",
        "title": "Только Telegram",
        "hint": "Через VPN идут только ваши правила маршрутов — минимум трафика. "
                "Telegram работает через tg-ws-proxy, список заблокированных и "
                "YouTube через VPN выключены.",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": False,
        },
    },
    {
        "id": "max",
        "title": "Максимум обхода",
        "hint": "Всё через VPN и список заблокированных включён. В режиме «всё, "
                "кроме РФ» список и «YouTube через VPN» уже ничего не добавляют — "
                "они остаются включёнными на случай возврата в режим списка.",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
        },
    },
]

_TRAY_BY_ID: dict[str, dict] = {preset["id"]: preset for preset in TRAY_PRESETS}


def tray_get(preset_id: Any) -> dict[str, Any] | None:
    """Сценарий tray по id или ``None`` (копия tray ``get``)."""
    return _TRAY_BY_ID.get(str(preset_id or "").strip())


def tray_title(preset_id: Any) -> str:
    """Название сценария tray для журнала; неизвестный id — пустая строка."""
    preset = tray_get(preset_id)
    return str(preset["title"]) if preset else ""


def tray_apply(cfg: dict, preset_id: Any) -> dict:
    """Конфиг со значениями сценария — НОВЫЙ словарь, ``cfg`` не меняется.

    Копия tray ``apply``: переносятся все ключи как есть (сценарий не
    касается ``xray_routes``/``xray_links``). Неизвестный id — возвращается
    **тот же** объект ``cfg`` (признак «не применено»: ``tray_apply(cfg,
    "нет") is cfg``). ОТЛИЧИЕ от omarchy ``apply`` (мутация + snapshot +
    ``PresetError``) — контракты сторон несовместимы (D-036).
    """
    preset = tray_get(preset_id)
    if preset is None or not isinstance(cfg, dict):
        return cfg
    merged = dict(cfg)
    merged.update(preset["values"])
    return merged


def tray_matches(cfg: dict, values: dict,
                 defaults: dict[str, Any] | None = None) -> bool:
    """Совпадает ли конфиг со значениями сценария по его ключам.

    Копия tray ``_matches`` с швом ``defaults``: tray берёт отсутствующие
    ключи из ``DEFAULTS`` приложения, ядро — из параметра. ``routing_mode``
    сравнивается через ``normalise_routing_mode`` (ядерный config 4B);
    булево значение из строки правленого вручную config.json не должно
    читаться как «включено» только потому, что оно непустое.
    """
    defaults = defaults or {}
    for key, want in values.items():
        got = cfg.get(key, defaults.get(key))
        if key == "routing_mode":
            if core_config.normalise_routing_mode(got) != want:
                return False
        elif isinstance(want, bool):
            if isinstance(got, str):
                got = got.strip().lower() in ("1", "true", "yes", "on")
            if bool(got) != want:
                return False
        elif got != want:
            return False
    return True


def tray_active(cfg: dict,
                defaults: dict[str, Any] | None = None) -> str | None:
    """id сценария tray, которому соответствует конфиг, иначе ``None``.

    Копия tray ``active`` (matching-active): сравниваются только ключи
    сценария; отсутствующий ключ берётся из ``defaults`` (шов). Ничего не
    бросает: битое значение просто не совпадёт. ОТЛИЧИЕ от omarchy
    ``active`` (снимок ``scenario_snapshot`` + ``changed``) — D-036.
    """
    if not isinstance(cfg, dict):
        return None
    for preset in TRAY_PRESETS:
        if tray_matches(cfg, preset["values"], defaults):
            return str(preset["id"])
    return None


# ---- tray-сценарии новичков (подшаг 4K, хвост D-036) ----------------------
#
# Второй, независимый слой (bypass-tray ``presets.py``): сценарий знает про
# файлы zapret 2.0 (YouTube WS, игровой фильтр) и про перезапуск сервисов.
# ``values`` — по-прежнему только ключи конфига; ``files`` — содержимое
# ``utils\*.enabled``; ``restart`` — что перезапустить после применения.
# Сценарий сам ничего не пишет: сохранение, файлы и перезапуск — дело
# вызывающего. Шов ``defaults`` — как у ``tray_matches`` (D-036): tray берёт
# отсутствующие ключи из ``DEFAULTS`` приложения, ядро — из параметра.
# ``zapret_dir`` читается из ``cfg``; нормализаторы — из ядерного ``config``
# (подшаг 4K). Каталог — копия tray ``presets.py`` ``SCENARIOS`` побайтово.

#: Упорядоченный список сценариев новичков (копия bypass-tray ``presets.py``).
TRAY_SCENARIOS: list[dict[str, Any]] = [
    {
        "id": "just",
        "title": "Просто работает",
        "hint": "Заблокированное из списка идёт через VPN, YouTube и Discord "
                "остаются под zapret. Так настроено по умолчанию.",
        "summary": "Список Re:filter через VPN, YouTube и Discord под zapret.",
        "details": {
            "includes": "Список заблокированных, режим YouTube WS, zapret "
                        "без игрового фильтра.",
            "needs": "Установленный zapret и права администратора для службы.",
            "who": "Тем, кто хочет настроить один раз и забыть.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        "restart": ("zapret",),
        "warn": [],
    },
    {
        "id": "games",
        "title": "Игры",
        "hint": "Игровой фильтр zapret для TCP и UDP: меньше лагов в онлайн-"
                "играх. Часть трафика по-прежнему идёт через VPN.",
        "summary": "Игровой фильтр zapret по TCP и UDP плюс обычный обход.",
        "details": {
            "includes": "Игровой фильтр TCP/UDP 1024–65535, YouTube WS, "
                        "список Re:filter.",
            "needs": "zapret, права администратора; античиты могут мешать "
                     "фильтру.",
            "who": "Онлайн-играм без жёстких античитов вроде Vanguard.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "all",
            "game_filter_tcp": "1024-65535",
            "game_filter_udp": "1024-65535",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "all"},
        "restart": ("zapret",),
        "warn": [
            "Ядерные античиты (Vanguard, Faceit и подобные) конфликтуют с "
            "WinDivert: пока защита активна, игровой фильтр может не работать.",
        ],
    },
    {
        "id": "streams",
        "title": "Стримы",
        "hint": "YouTube под zapret с режимом WS: видео и трансляции идут "
                "стабильнее. Игровой фильтр выключен.",
        "summary": "Обход как «Просто работает»: YouTube WS, игровой фильтр выключен.",
        "details": {
            "includes": "Список Re:filter, режим YouTube WS, игровой фильтр "
                        "выключен — те же значения, что у «Просто работает».",
            "needs": "zapret и права администратора; OBS не видит системный "
                     "прокси — RTMP на порт 1935 пойдёт только через TUN.",
            "who": "Стримерам на YouTube и Discord, которым не нужен RTMP.",
        },
        "level": "beginner",
        "values": {
            "routing_mode": "blocked",
            "youtube_via_vpn": False,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": False,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        "restart": ("zapret",),
        "warn": [
            "OBS не умеет системный прокси: RTMP на порт 1935 пойдёт только "
            "через TUN, RTMPS на 443 иногда проходит под zapret.",
        ],
    },
    {
        "id": "max",
        "title": "Максимум",
        "hint": "Весь трафик через полный туннель (TUN), как у обычного VPN-"
                "клиента. zapret при этом выключается — они конфликтуют.",
        "summary": "Весь трафик через TUN; zapret при этом выключается.",
        "details": {
            "includes": "Полный туннель TUN, режим «всё, кроме РФ и локальной "
                        "сети», YouTube через VPN, список Re:filter включён "
                        "про запас.",
            "needs": "Права администратора и рабочий VPN-сервер; TUN "
                     "конфликтует с zapret и гасит его — обход DPI, YouTube "
                     "WS и игровой фильтр не работают.",
            "who": "Тем, кому zapret не помогает и нужен обычный VPN-клиент; "
                   "RTMP OBS идёт только так.",
        },
        "level": "advanced",
        "values": {
            "routing_mode": "all",
            "youtube_via_vpn": True,
            "blocked_list_enabled": True,
            "youtube_ws_mode": "ws-disorder",
            "game_filter_mode": "disabled",
            "game_filter_tcp": "",
            "game_filter_udp": "",
            "telegram_mode": "xray",
            "droute_enabled": False,
            "tun_enabled": True,
        },
        "files": {"youtube_ws": "ws-disorder", "game_filter": "disabled"},
        # TUN включает app.set_tun_enabled отдельно: перезапуск zapret нужен,
        # чтобы после выключения TUN обход вернулся в прежнее состояние.
        "restart": ("tun", "zapret"),
        "warn": [],
    },
]

_TRAY_SCENARIO_BY_ID: dict[str, dict] = {item["id"]: item
                                         for item in TRAY_SCENARIOS}

#: Значение предупреждения, когда zapret ещё не установлен (копия tray
#: ``ZAPRET_MISSING_WARNING``).
TRAY_ZAPRET_MISSING_WARNING = "сначала установите zapret"


def _tray_scenario_value(key: str, value: Any) -> Any:
    """Значение ключа в сравнимом виде: те же нормализаторы, что у конфига.

    Копия tray ``_scenario_value``; нормализаторы — из ядерного ``config``
    (``routing_mode`` — 4B, остальные — подшаг 4K).
    """
    if key == "routing_mode":
        return core_config.normalise_routing_mode(value)
    if key == "youtube_ws_mode":
        return core_config.normalise_youtube_ws_mode(value)
    if key == "game_filter_mode":
        return core_config.normalise_game_filter_mode(value)
    if key in ("game_filter_tcp", "game_filter_udp"):
        return core_config.normalise_game_filter(value)
    if key == "telegram_mode":
        return core_config.normalise_telegram_mode(value)
    if isinstance(value, bool):
        return bool(value)
    return value


def tray_get_scenario(scenario_id: Any) -> dict[str, Any] | None:
    """Сценарий новичков по id или ``None`` (копия tray ``get_scenario``)."""
    return _TRAY_SCENARIO_BY_ID.get(str(scenario_id or "").strip())


def tray_apply_scenario(cfg: dict, scenario_id: Any,
                        defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Применить сценарий: новый конфиг и что сделать после сохранения.

    Копия tray ``apply_scenario`` с швом ``defaults``. Чистая функция:
    ``cfg`` не меняется, файлы не пишутся. Возвращает
    ``{"cfg", "files", "restart", "changed", "warnings"}``. ``changed`` —
    ключи, чьё значение действительно изменится. ``warnings`` — подсказки
    сценария плюс «сначала установите zapret», если путь пуст. Неизвестный
    id возвращает **тот же** ``cfg``.
    """
    scenario = tray_get_scenario(scenario_id)
    defaults = defaults or {}
    if scenario is None or not isinstance(cfg, dict):
        return {"cfg": cfg, "files": {}, "restart": (), "changed": [],
                "warnings": [f"неизвестный сценарий: {scenario_id}"]}
    values = dict(scenario["values"])
    changed: list[str] = []
    for key, want in values.items():
        got = cfg.get(key, defaults.get(key))
        if _tray_scenario_value(key, got) != _tray_scenario_value(key, want):
            changed.append(key)
    merged = dict(cfg)
    merged.update(values)
    merged["scenario_id"] = str(scenario["id"])
    merged["scenario_snapshot"] = dict(values)
    warnings = [str(text) for text in scenario.get("warn") or []]
    if not str(merged.get("zapret_dir") or "").strip():
        warnings.append(TRAY_ZAPRET_MISSING_WARNING)
    return {
        "cfg": merged,
        "files": dict(scenario.get("files") or {}),
        "restart": tuple(scenario.get("restart") or ()),
        "changed": sorted(changed),
        "warnings": warnings,
    }


def tray_scenario_state(cfg: dict,
                        defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Активный сценарий и ключи, которые пользователь поменял руками.

    Копия tray ``scenario_state`` с швом ``defaults``. ``manual`` — ключи из
    ``scenario_snapshot``, чьё текущее значение уже не совпадает с применённым
    сценарием: по ним панель показывает «изменено». Ничего не бросает: без
    снимка список пуст.
    """
    defaults = defaults or {}
    if not isinstance(cfg, dict):
        return {"id": "", "manual": []}
    scenario_id = str(cfg.get("scenario_id") or "").strip()
    snapshot = cfg.get("scenario_snapshot")
    manual: list[str] = []
    if isinstance(snapshot, dict):
        for key, want in snapshot.items():
            got = cfg.get(key, defaults.get(key))
            if _tray_scenario_value(key, got) != _tray_scenario_value(key, want):
                manual.append(key)
    return {"id": scenario_id, "manual": sorted(manual)}
