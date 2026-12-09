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

Модуль чистый: :func:`apply` меняет только переданный словарь и ничего не
пишет на диск. Сохранение — дело вызывающего, поэтому сценарий можно
примерить до нажатия «Сохранить».

Активный сценарий определяется по ``settings.scenario_snapshot`` — снимку
значений, который положил :func:`apply`. Если пользователь потом поменял один
из ключей руками, :func:`active` сообщает ``changed=True`` и перечисляет
изменённые ключи; сам снимок при этом не переписывается.

Происхождение (PLAN.md §4, D-022): база — bypass-omarchy 4.1.2
``presets.py``; единственная адаптация — ``DEFAULT_SETTINGS`` приложения
заменён явным параметром ``defaults`` (ядро не импортирует конфиг
приложения; вызывающий передаёт свои дефолты — без него отсутствующие ключи
сравниваются с ``None``). Каталог tray и семантика «новый словарь +
matching-active» расходятся и объединяются в фазе 4 по golden-тестам.
"""

from __future__ import annotations

import copy
from typing import Any

from bypass_manager.core.domain import config as core_config

__all__ = [
    "PRESETS",
    "PRESET_KEYS",
    "PresetError",
    "presets",
    "get",
    "apply",
    "active",
    # tray-сторона (D-036): каталог и matching-семантика
    "TRAY_PRESETS",
    "tray_get",
    "tray_title",
    "tray_apply",
    "tray_matches",
    "tray_active",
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


def presets() -> list[dict[str, Any]]:
    """Копии всех сценариев — вызывающий может править без побочек."""
    return [copy.deepcopy(item) for item in PRESETS]


def get(preset_id: Any) -> dict[str, Any] | None:
    """Сценарий по id или ``None``."""
    key = str(preset_id or "").strip()
    item = _BY_ID.get(key)
    return copy.deepcopy(item) if item is not None else None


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
          defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Применить сценарий к словарю настроек и запомнить снимок.

    Меняются только ключи из :data:`PRESET_KEYS`; остальные значения (профили,
    серверы, маршруты, подписка) остаются нетронутыми. ``settings`` меняется
    на месте — вызывающий сам решает, когда сохранять.

    Возвращает ``{"ok", "id", "title", "values", "changed"}``, где ``changed``
    — ключи, чьё значение действительно изменилось. Неизвестный id —
    :class:`PresetError`, настройки при этом не тронуты.
    """
    preset = get(preset_id)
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
    settings.update(values)
    settings["scenario_snapshot"] = dict(values)
    return {
        "ok": True,
        "id": preset["id"],
        "title": preset["title"],
        "values": dict(values),
        "changed": changed,
    }


def active(settings: dict[str, Any], *,
           defaults: dict[str, Any] | None = None) -> dict[str, Any]:
    """Активный сценарий и признаки ручной правки.

    Сценарий считается применённым, только если в настройках есть
    ``scenario_snapshot``: сам по себе совпадающий набор значений ещё не
    значит, что его выбрали из списка. Идентификатор ищется по снимку, а
    ``changed`` сравнивает текущие значения со снимком — так правка одного
    ключа не теряет сценарий, но честно показывает «изменено вручную».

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
    for preset in PRESETS:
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


# ---- tray-сторона: каталог и matching-семантика (D-036) -------------------
#
# Контракты сторон НЕсовместимы, поэтому слияние в единый ``apply``/
# ``active`` невозможно без продуктовый выбор: tray ``apply`` возвращает
# НОВЫЙ словарь (``cfg`` не меняется; неизвестный id — тот же объект),
# ``active`` — matching по значениям (снимка нет); omarchy ``apply`` —
# МУТАЦИЯ + ``scenario_snapshot`` + ``changed`` + ``PresetError``. Ядро
# несёт обе семантики: omarchy — канонические ``apply``/``active`` выше,
# tray — каталог ``TRAY_PRESETS`` и matching-функции с префиксом ``tray_``
# здесь. Шов ``defaults``: tray ``_matches`` берёт отсутствующие ключи из
# ``DEFAULTS`` приложения (в ядре схемы нет) — ядро принимает дефолты
# параметром. Единый контракт — решение фазы 5+; подсистема сценариев
# новичков (``get_scenario``/``apply_scenario``/``scenario_state``) —
# отложение (tray-специфична, переплетена с ``config``).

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
