"""Настройки omavpn: умолчания v2, миграция v1 и валидация.

``settings.json`` — только декларация намерения пользователя. Рантайм-статус
сюда не пишется никогда: для него есть ``state.json``.

Чтение терпимое (опечатка не должна ронять запуск VPN): неизвестные значения
заменяются умолчаниями. Запись строгая: ``save_settings`` отказывается портить
файл мусором и бросает :class:`SettingsError` до записи.
"""

from __future__ import annotations

import copy
import os
from typing import Any

from . import paths
from .store import JsonLoad, file_lock, load_json, save_json

__all__ = [
    "DEFAULT_SETTINGS",
    "SettingsError",
    "default_settings",
    "normalize_settings",
    "load_settings",
    "save_settings",
    "settings_lock",
    "validate_settings",
]

SETTINGS_SCHEMA = 2

DESIRED_MODES = ("on", "off", "auto")
THEMES = ("auto", "light", "dark")
DISCORD_PATHS = ("zapret", "vpn")
VPN_MODES = ("tun", "proxy")
#: Режимы маршрутизации: ``normal`` — обычные правила (final=direct),
#: ``all`` — весь трафик в туннель (final=proxy, сценарий «Максимум»).
ROUTING_MODES = ("normal", "all")
TUN_STACKS = ("gvisor", "system")
STACK_ALIASES = {"": "gvisor", "mixed": "gvisor"}
# Границы MTU TUN: меньше 1280 ломает крупные пакеты и PMTU. Верхняя граница —
# 8999: ровно 9000 до 2.1.0 рвал ~20 % TLS к YouTube и теперь при записи
# отвергается явно (старые файлы читаются как 1500). Неверное значение не роняет
# запуск — TUN поднимается с умолчанием.
MTU_MIN = 1280
MTU_MAX = 8999
MTU_DEFAULT = 1500

# Значения из settings.json до 4.0: читаются один раз и превращаются в
# `blocked_list_enabled`. В новый файл они не попадают.
LEGACY_KEYS = ("refilter", "refilter_enabled")

_TRUE = {"1", "true", "yes", "on", "да"}
_FALSE = {"0", "false", "no", "off", "нет"}

# Ровно то, что описано в плане (раздел 3.2, пункт `settings.json`).
DEFAULT_SETTINGS: dict[str, Any] = {
    "desired_mode": "on",
    "autoconnect": False,
    "autoheal": True,
    # Быстрое локальное восстановление VPN по 5-секундной проверке процессов.
    # Строго opt-in: по умолчанию агент только показывает статус, но не
    # перезапускает туннель. Panic снимает флаг.
    "local_recovery": False,
    "quiet": True,
    "theme": "auto",
    # Обычный трафик идёт напрямую: YouTube по умолчанию лечится обходом DPI,
    # а VPN — запасной путь, если DPI не справляется (routes.youtube_path).
    "youtube_via_vpn": False,
    "discord_via": "zapret",
    "health_checks": [],
    "profiles": [],
    "profile_index": 0,
    "node_index": -1,
    "mode": "tun",
    "strict_route": False,
    "stack": "gvisor",
    "mtu": None,
    "update_check_hours": 24,
    "blocked_list_enabled": True,
    "routing_mode": "normal",
    "scenario_snapshot": None,
    "schema": SETTINGS_SCHEMA,
}


class SettingsError(ValueError):
    """Настройки не прошли валидацию; файл при этом не тронут."""


def default_settings() -> dict[str, Any]:
    """Глубокая копия умолчаний: вызывающий может менять без побочек."""
    return normalize_settings({})


def _coerce_bool(value: Any, default: bool) -> bool:
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        text = value.strip().lower()
        if text in _TRUE:
            return True
        if text in _FALSE:
            return False
    return default


def _legacy_refilter(raw: Any) -> bool | None:
    """Легаси-ключ Re:filter (``refilter_enabled`` новее ``refilter``).

    ``None`` — ключа нет; мусор — тоже ``None``, чтобы вызывающий взял
    современный ``blocked_list_enabled`` и не переключал фильтр наугад.
    """
    if not isinstance(raw, dict):
        return None
    for key in ("refilter_enabled", "refilter"):
        if key not in raw:
            continue
        value = raw[key]
        if isinstance(value, bool):
            return value
        if isinstance(value, (int, float)):
            return bool(value)
        if isinstance(value, str):
            text = value.strip().lower()
            if text in _TRUE:
                return True
            if text in _FALSE:
                return False
        return None
    return None


def _coerce_int(value: Any, default: int, minimum: int | None = None) -> int:
    if isinstance(value, bool):
        return default
    try:
        number = int(value)
    except (TypeError, ValueError):
        return default
    if minimum is not None and number < minimum:
        return default
    return number


def _norm_stack(value: Any) -> str:
    text = str(value or "").strip().lower()
    text = STACK_ALIASES.get(text, text)
    return text if text in TUN_STACKS else "gvisor"


def _norm_mtu(value: Any) -> int | None:
    if value is None or value == "":
        return None
    if isinstance(value, bool):
        return MTU_DEFAULT
    try:
        number = int(value)
    except (TypeError, ValueError):
        return MTU_DEFAULT
    # До 2.1.0 TUN поднимался с mtu 9000 и рвал ~20 % TLS к YouTube. Такие
    # старые файлы читаются безопасно (1500), а записать 9000 теперь нельзя —
    # см. validate_settings.
    if number == 9000:
        return MTU_DEFAULT
    if MTU_MIN <= number <= MTU_MAX:
        return number
    return MTU_DEFAULT


def _norm_dict_list(value: Any) -> list[dict]:
    if not isinstance(value, list):
        return []
    return [item for item in value if isinstance(item, dict)]


def normalize_settings(raw: Any) -> dict[str, Any]:
    """Привести произвольный словарь (в том числе v1) к полному набору v2.

    Неизвестные ключи сохраняются: будущие версии смогут читать свои поля без
    потери данных при миграции. Известные поля приводятся к допустимым типам.
    """
    settings: dict[str, Any] = copy.deepcopy(DEFAULT_SETTINGS)
    if not isinstance(raw, dict):
        return settings

    for key, value in raw.items():
        if key in LEGACY_KEYS:
            continue
        settings[key] = value

    # --- v1 -> v2: Re:filter был булевым ключом. `refilter_enabled` новее и
    # при конфликте важнее. Легаси-ключ применяется ПОСЛЕ копии сырых значений:
    # старый CLI писал `refilter=false` рядом с уже существующим
    # `blocked_list_enabled=true`, и копия раньше затирала выбор пользователя.
    # Если современный ключ и легаси расходятся, выключение важнее включения:
    # иначе фильтр, выключенный в одной версии, сам включался после записи другой.
    legacy = _legacy_refilter(raw)
    if legacy is not None:
        modern = (
            _coerce_bool(raw["blocked_list_enabled"], True)
            if "blocked_list_enabled" in raw
            else None
        )
        settings["blocked_list_enabled"] = (
            legacy if modern is None else bool(modern and legacy)
        )

    settings["desired_mode"] = (
        raw.get("desired_mode")
        if raw.get("desired_mode") in DESIRED_MODES
        else DEFAULT_SETTINGS["desired_mode"]
    )
    for key in (
        "autoconnect",
        "autoheal",
        "local_recovery",
        "quiet",
        "youtube_via_vpn",
        "strict_route",
        "blocked_list_enabled",
    ):
        settings[key] = _coerce_bool(settings.get(key), bool(DEFAULT_SETTINGS[key]))

    settings["theme"] = (
        raw.get("theme") if raw.get("theme") in THEMES else DEFAULT_SETTINGS["theme"]
    )
    settings["discord_via"] = (
        raw.get("discord_via")
        if raw.get("discord_via") in DISCORD_PATHS
        else DEFAULT_SETTINGS["discord_via"]
    )
    settings["mode"] = (
        raw.get("mode") if raw.get("mode") in VPN_MODES else DEFAULT_SETTINGS["mode"]
    )
    settings["stack"] = _norm_stack(raw.get("stack", settings.get("stack")))
    settings["mtu"] = _norm_mtu(raw.get("mtu", settings.get("mtu")))
    settings["update_check_hours"] = _coerce_int(
        settings.get("update_check_hours"),
        int(DEFAULT_SETTINGS["update_check_hours"]),
        minimum=0,
    )
    settings["profile_index"] = _coerce_int(
        settings.get("profile_index"), int(DEFAULT_SETTINGS["profile_index"]), minimum=0
    )
    settings["node_index"] = _coerce_int(
        settings.get("node_index"), int(DEFAULT_SETTINGS["node_index"]), minimum=-1
    )
    routing = settings.get("routing_mode")
    routing = routing.strip().lower() if isinstance(routing, str) else ""
    settings["routing_mode"] = (
        routing if routing in ROUTING_MODES else DEFAULT_SETTINGS["routing_mode"]
    )
    settings["health_checks"] = _norm_dict_list(settings.get("health_checks"))
    settings["profiles"] = _norm_dict_list(settings.get("profiles"))
    snapshot = settings.get("scenario_snapshot")
    settings["scenario_snapshot"] = snapshot if isinstance(snapshot, dict) else None
    settings["schema"] = SETTINGS_SCHEMA
    return settings


def validate_settings(settings: dict[str, Any]) -> dict[str, Any]:
    """Строгая проверка перед записью. Возвращает нормализованную копию.

    Ничего не пишет: сначала полная проверка, и только потом ``save_settings``
    вызывает запись. Так опечатка не оставляет полупустой файл. Отсутствующий
    ключ допустим — он возьмётся из умолчаний; присутствующий должен быть
    правильного типа и значения.
    """
    if not isinstance(settings, dict):
        raise SettingsError("настройки должны быть объектом JSON")

    def present(key: str) -> bool:
        return key in settings

    for key, allowed in (
        ("desired_mode", DESIRED_MODES),
        ("theme", THEMES),
        ("discord_via", DISCORD_PATHS),
        ("mode", VPN_MODES),
        ("stack", TUN_STACKS),
    ):
        if present(key) and settings[key] not in allowed:
            raise SettingsError(f"{key}={settings[key]!r}: нужно одно из {allowed}")
    for key in (
        "autoconnect",
        "autoheal",
        "local_recovery",
        "quiet",
        "youtube_via_vpn",
        "strict_route",
        "blocked_list_enabled",
    ):
        if present(key) and not isinstance(settings[key], bool):
            raise SettingsError(f"{key} должно быть true/false")
    if present("mtu"):
        mtu = settings["mtu"]
        if mtu == 9000 and not isinstance(mtu, bool):
            # Не молчаливое понижение: записать 9000 нельзя, и человек должен
            # понять почему, а не гадать, куда делось значение.
            raise SettingsError(
                f"mtu={mtu!r} не поддерживается: до 2.1.0 рвал TLS; "
                f"допустимо {MTU_MIN}..{MTU_MAX}"
            )
        if mtu is not None and (
            isinstance(mtu, bool)
            or not isinstance(mtu, int)
            or not MTU_MIN <= mtu <= MTU_MAX
        ):
            raise SettingsError(f"mtu={mtu!r}: допустимо {MTU_MIN}..{MTU_MAX} или null")
    if present("update_check_hours"):
        hours = settings["update_check_hours"]
        if isinstance(hours, bool) or not isinstance(hours, int) or hours < 0:
            raise SettingsError("update_check_hours должно быть целым числом >= 0")
    for key, minimum in (("profile_index", 0), ("node_index", -1)):
        if present(key):
            value = settings[key]
            if isinstance(value, bool) or not isinstance(value, int) or value < minimum:
                raise SettingsError(f"{key} должно быть целым числом >= {minimum}")
    for key in ("health_checks", "profiles"):
        if present(key) and not isinstance(settings[key], list):
            raise SettingsError(f"{key} должно быть списком")
    if present("routing_mode"):
        value = settings["routing_mode"]
        if not isinstance(value, str) or value.strip().lower() not in ROUTING_MODES:
            # Опечатка при импорте не должна менять маршрут: неизвестный режим
            # раньше сохранялся, а генератор молча брал normal/direct.
            raise SettingsError(
                f"routing_mode={value!r}: нужно одно из {ROUTING_MODES}"
            )
    if present("scenario_snapshot") and settings["scenario_snapshot"] is not None and not isinstance(
        settings["scenario_snapshot"], dict
    ):
        raise SettingsError("scenario_snapshot должно быть объектом или null")

    normalized = normalize_settings(settings)
    normalized["schema"] = SETTINGS_SCHEMA
    return normalized


def settings_lock(root: str | os.PathLike[str] | None = None):
    """Межпроцессный lock на ``settings.json`` для чтения-изменения-записи.

    Агент и отдельный ``bin/omavpn`` пишут один файл. Блокировка ``save_json``
    сама по себе не спасает от потерянной правки: процесс A читает, процесс B
    читает, B пишет, A пишет поверх. Поэтому обёртка берётся вокруг всей
    последовательности, а не только записи.

    Использовать только для коротких операций без запуска внешних процессов:
    долгий lock (например, вокруг ``omavpn route set``) может пересечься с
    ``ctrl.lock`` и дать взаимную блокировку.
    """
    return file_lock(paths.settings_path(root))


def load_settings(
    root: str | os.PathLike[str] | None = None,
) -> JsonLoad:
    """Прочитать настройки и привести их к схеме v2.

    Возвращает :class:`~omavpn_core.store.JsonLoad`: ``data`` — полный словарь
    настроек (недостающие ключи взяты из :data:`DEFAULT_SETTINGS`), ``ok`` /
    ``backup`` / ``error`` — сведения о битом файле. Файл на диске при чтении
    не меняется: миграция — отдельное явное действие.
    """
    loaded = load_json(paths.settings_path(root), default=None)
    error = loaded.error
    ok = loaded.ok
    if not loaded.missing and not isinstance(loaded.data, dict):
        # Валидный JSON, но не объект: для настроек это мусор, а не ошибка
        # чтения; сообщаем отдельно и берём умолчания.
        ok = False
        if not error:
            error = "ожидался объект JSON — беру умолчания"
    data = loaded.data if isinstance(loaded.data, dict) else None
    return JsonLoad(
        data=normalize_settings(data),
        ok=ok,
        missing=loaded.missing,
        backup=loaded.backup,
        error=error,
    )


def save_settings(
    settings: dict[str, Any],
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Проверить и атомарно записать настройки. Возвращает записанный словарь."""
    normalized = validate_settings(settings)
    save_json(paths.settings_path(root), normalized)
    return normalized
