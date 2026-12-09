"""Чистое ядро transfer — перенос настроек (PLAN.md фаза 4, подшаг 4F, D-035).

Отложение D-022/D-023 (слияние transfer в фазу 4): зависимости
(``config``/``routes``/``secrets``) теперь в ядре (2A/4B), поэтому чистое
ядро переносится. База — bypass-tray v2.0.3.1 (``transfer.py``) + атомы
omavpn 4.1.2 (``lib/omavpn_core/transfer.py``).

**Расхождения сторон (не унифицированы, D-035)** — разные модели переноса:
* tray — «safe/full + бэкап + coerce»: настройки в типе ``DEFAULTS``,
  списки держат СТРОКИ (``xray_routes`` — каноничный payload маршрутов);
* omarchy — «subscription-state + canonical + лимиты»: payload с лимитами
  ``MAX_BYTES``/``MAX_LINKS``, списки держат СЛОВАРИ (профили), канонизация
  подписки, сигнатуры маршрутов и конфликты включённых профилей.
Ядро несёт чистое ядро каждой стороны под своими именами; слияние
семантик export/import — фаза 5 (оркестрация + I/O).

Шов ``known_keys``: tray ``_settings_from`` итерирует ``config.DEFAULTS``
(схема настроек приложения — в ядре её нет); ядро принимает множество
известных ключей параметром (приложение передаёт свою схему).

Что НЕ перенесено и почему (фаза 5): оркестрация export/import (файлы,
бэкап, применение), состояние подписки (``_subscription_state``/
``_write_subscription`` — ``vpn``), сети (``_networks_for_export`` —
``networks``), ``coerce_subscription``/``canonical_subscription``
(зависимость ``vpn.valid_subscription_url``), ``coerce_profiles``
(зависимость ``profiles.validate_import_profile`` — объёмная прикладная
валидация профилей).
"""

from __future__ import annotations

import copy
import json
import re
from typing import Any

from bypass_manager.core.domain import config as core_config
from bypass_manager.core.domain import routes as core_routes

# ---------------------------------------------------------------- tray

FORMAT_VERSION = 1

#: Ключи-секреты: в safe-режиме не переносятся (копия tray ``transfer.py``).
SECRET_KEYS = ("xray_links", "xray_subscription")

#: Ключ маршрутов в конфиге (отдельной секцией, в каноничном виде).
ROUTES_KEY = "xray_routes"


def settings_from(cfg: dict, include_secrets: bool, known_keys) -> dict:
    """Настройки для файла: только известные ключи, без секретов в safe-режиме.

    Копия tray ``_settings_from`` с швом ``known_keys``: tray итерирует
    ``config.DEFAULTS`` (схема настроек приложения), ядро принимает
    множество известных ключей параметром. Ключ ``ROUTES_KEY`` пропускается
    (отдельной секцией, в каноничном виде — ``routes_for_export``).
    """
    settings: dict = {}
    for key in known_keys:
        if key == ROUTES_KEY:
            continue  # отдельной секцией, в каноничном виде
        if not include_secrets and key in SECRET_KEYS:
            continue
        if key in cfg:
            settings[key] = cfg[key]
    return settings


def routes_payload(cfg: dict) -> dict:
    """``xray_routes`` из конфига в каноничном виде (копия tray ``_routes_payload``).

    Через ядерные ``routes.normalise_routes`` + ``routes.routes_payload``
    (4B): нормализация, затем payload (строка без сервера, объект с ним).
    """
    mapping = core_routes.normalise_routes(cfg or {})
    return core_routes.routes_payload(
        {name: info["route"] for name, info in mapping.items()},
        {name: info["server"] for name, info in mapping.items()},
    )


def routes_for_export(cfg: dict, include_secrets: bool) -> dict:
    """Правила для файла: в safe-режиме — без имён серверов.

    Копия tray ``_routes_for_export``. Сервер в правиле — это доступ к нему,
    а не настройка маршрута: без галочки в файл уходит только сам маршрут
    (``direct``/``proxy``).
    """
    payload = routes_payload(cfg)
    if include_secrets:
        return payload
    return {
        name: (info.get("route") if isinstance(info, dict) else info)
        for name, info in payload.items()
    }


def coerce_setting(key: str, value, default) -> tuple[bool, object, str, int]:
    """Значение из файла в типе ``default`` (копия tray ``_coerce_setting``).

    Мусор не должен попадать в конфиг: строка ``"abc"`` в числовом ключе
    превращала бы порт в строку, а список с числами ломал бы построение
    маршрутов. Возвращает ``(подходит, значение, причина отказа, отброшено)``:
    ``отброшено`` — сколько не-СТРОК выкинуто из списка (tray-семантика:
    списки настроек — списки строк; см. расхождение с omarchy ``coerce``).
    """
    if isinstance(default, bool):
        if isinstance(value, bool):
            return True, value, "", 0
        if isinstance(value, int) and value in (0, 1):
            return True, bool(value), "", 0
        if isinstance(value, str) and value.strip().lower() in ("true", "false"):
            return True, value.strip().lower() == "true", "", 0
        return False, None, "ожидалось true/false", 0
    if isinstance(default, int):
        if isinstance(value, bool):
            return False, None, "ожидалось целое число", 0
        if isinstance(value, int):
            return True, value, "", 0
        if isinstance(value, str):
            try:
                return True, int(value.strip()), "", 0
            except ValueError:
                return False, None, "ожидалось целое число", 0
        return False, None, "ожидалось целое число", 0
    if isinstance(default, str):
        if not isinstance(value, str):
            return False, None, "ожидалось строковое значение", 0
        return True, value, "", 0
    if isinstance(default, list):
        if not isinstance(value, list):
            return False, None, "ожидался список строк", 0
        kept = [item for item in value if isinstance(item, str)]
        return True, kept, "", len(value) - len(kept)
    return False, None, "неизвестный тип значения", 0


def mode_setting(value) -> str:
    """Режим маршрутизации: только известное значение, иначе пустая строка.

    Копия tray ``_mode_setting``. ``normalise_routing_mode`` на мусоре
    отдаёт ``blocked`` — для импорта это была бы тихая подмена, поэтому
    неизвестное значение здесь — отказ (пустая строка).
    """
    if not isinstance(value, str):
        return ""
    mode = core_config.normalise_routing_mode(value)
    return mode if mode == value.strip().lower() else ""


# -------------------------------------------------------------- omarchy

#: Лимиты payload переноса (копия omarchy ``transfer.py``).
MAX_BYTES = 512 * 1024
MAX_LINKS = 500

#: Ключи-секреты omarchy (копия): в safe-режиме не переносятся.
OMARCHY_SECRET_KEYS = ("subscription_url", "subscription")

#: Регулярка ссылок серверов (копия omarchy ``_LINK_RE``).
LINK_RE = re.compile(
    r"(?:vless|vmess|trojan|ss|ssr|hysteria2|hy2|tuic)://[^\s\"'<>`,;]+",
    re.IGNORECASE,
)

#: Служебные ключи файла, которые не переносятся как настройки (копия).
META_KEYS = ("schema",)


def decode(payload: Any) -> tuple[dict[str, Any] | None, int, str]:
    """Разобрать вход и посчитать его размер: ``(data, bytes, error)``.

    Копия omarchy ``_decode``. Размер считается по UTF-8 до разбора, поэтому
    огромная строка не превращается в дерево объектов. Для готового словаря
    размер — его сериализация; это дороже, но лимит нужен и для вызова из API.
    """
    if isinstance(payload, (bytes, bytearray)):
        raw = bytes(payload)
        if len(raw) > MAX_BYTES:
            return None, len(raw), "payload_too_large"
        try:
            data = json.loads(raw.decode("utf-8"))
        except (ValueError, UnicodeDecodeError, RecursionError):
            # Глубоко вложенный JSON валит парсер по лимиту рекурсии; это
            # такой же негодный вход, как синтаксическая ошибка.
            return None, len(raw), "invalid_json"
        return (data if isinstance(data, dict) else None), len(raw), (
            "" if isinstance(data, dict) else "invalid_payload"
        )
    if isinstance(payload, str):
        raw = payload.encode("utf-8")
        if len(raw) > MAX_BYTES:
            return None, len(raw), "payload_too_large"
        try:
            data = json.loads(payload)
        except (ValueError, RecursionError):
            return None, len(raw), "invalid_json"
        return (data if isinstance(data, dict) else None), len(raw), (
            "" if isinstance(data, dict) else "invalid_payload"
        )
    if isinstance(payload, dict):
        try:
            size = len(
                json.dumps(payload, ensure_ascii=False).encode("utf-8")
            )
        except (TypeError, ValueError, RecursionError):
            return None, 0, "invalid_payload"
        if size > MAX_BYTES:
            return None, size, "payload_too_large"
        return copy.deepcopy(payload), size, ""
    return None, 0, "invalid_payload"


def count_links(value: Any) -> int:
    """Сколько ссылок серверов внутри значения (копия omarchy ``_count_links``).

    Рекурсивно по dict/list.
    """
    if isinstance(value, str):
        return len(LINK_RE.findall(value))
    if isinstance(value, dict):
        return sum(count_links(item) for item in value.values())
    if isinstance(value, (list, tuple)):
        return sum(count_links(item) for item in value)
    return 0


def coerce(key: str, value: Any, default: Any) -> tuple[bool, Any, str, int]:
    """Привести значение из файла к типу умолчания (копия omarchy ``_coerce``).

    Возвращает ``(подходит, значение, причина, отброшено)``. ``отброшено`` —
    сколько элементов списка выкинуто как не-СЛОВАРИ (omarchy-семантика:
    списки переноса — списки объектов; см. расхождение с tray ``coerce_setting``
    — там списки строк).
    """
    if isinstance(default, bool):
        if isinstance(value, bool):
            return True, value, "", 0
        if isinstance(value, int) and value in (0, 1):
            return True, bool(value), "", 0
        if isinstance(value, str):
            text = value.strip().lower()
            if text in ("true", "false"):
                return True, text == "true", "", 0
        return False, None, "ожидалось true/false", 0
    if isinstance(default, int):
        if isinstance(value, bool):
            return False, None, "ожидалось целое число", 0
        if isinstance(value, int):
            return True, value, "", 0
        if isinstance(value, str):
            try:
                return True, int(value.strip()), "", 0
            except ValueError:
                return False, None, "ожидалось целое число", 0
        return False, None, "ожидалось целое число", 0
    if isinstance(default, str):
        if not isinstance(value, str):
            return False, None, "ожидалось строковое значение", 0
        return True, value.strip(), "", 0
    if isinstance(default, list):
        if not isinstance(value, list):
            return False, None, "ожидался список", 0
        kept = [item for item in value if isinstance(item, dict)]
        if value and not kept:
            # Непустой список без единого объекта — это не намеренное «очистить
            # всё», а мусор из чужого файла. Иначе ["Office"] вместо профиля
            # стирал бы рабочие профили; пустой [] по-прежнему очищает.
            return False, None, "в списке нет ни одного объекта", 0
        return True, kept, "", len(value) - len(kept)
    if default is None:
        # ``mtu`` и ``scenario_snapshot``: None — «не задано», иначе тип
        # проверит ``validate_settings``.
        return True, value, "", 0
    return False, None, "неизвестный тип значения", 0


def profile_map(items: Any) -> dict[str, dict[str, Any]]:
    """``{id: профиль}`` из списка (копия omarchy ``_profile_map``)."""
    result: dict[str, dict[str, Any]] = {}
    if not isinstance(items, list):
        return result
    for item in items:
        if not isinstance(item, dict):
            continue
        profile_id = str(item.get("id") or "").strip()
        if profile_id:
            result[profile_id] = item
    return result


def routing_signature(profile: Any) -> tuple[tuple[str, ...], str]:
    """Домены и путь профиля в сравнимом виде (копия omarchy ``_routing_signature``).

    Регистр и порядок не важны.
    """
    if not isinstance(profile, dict):
        return (), ""
    domains = profile.get("domains")
    if not isinstance(domains, list):
        domains = []
    normalized = sorted(
        {str(item).strip().lower() for item in domains if isinstance(item, str)}
    )
    return tuple(normalized), str(profile.get("path") or "").strip().lower()


def enabled_routing_conflicts(old: Any, new: Any) -> list[str]:
    """Включённые профили, у которых импорт меняет домены или путь.

    Копия omarchy ``_enabled_routing_conflicts``. Менять маршруты
    работающего профиля — то же, что ``profile.update``: старые и новые
    оверрайды нельзя различить, поэтому сначала нужно выключить профиль.
    Возвращаем id, чтобы отчёт назвал виновников.
    """
    old_map = profile_map(old)
    new_map = profile_map(new)
    conflicts: list[str] = []
    for profile_id, old_profile in old_map.items():
        if not old_profile.get("enabled"):
            continue
        new_profile = new_map.get(profile_id)
        if new_profile is None or not bool(new_profile.get("enabled")):
            continue
        if routing_signature(old_profile) != routing_signature(new_profile):
            conflicts.append(profile_id)
    return conflicts


def fail(error: str, **extra: Any) -> dict[str, Any]:
    """Отчёт об отказе: ничего не записано, настройки целы.

    Копия omarchy ``_fail``.
    """
    report = {
        "ok": False,
        "error": error,
        "applied": [],
        "skipped": [],
        "skipped_reasons": {},
        "dropped": [],
        "backup": "",
        "secrets_included": False,
    }
    report.update(extra)
    return report
