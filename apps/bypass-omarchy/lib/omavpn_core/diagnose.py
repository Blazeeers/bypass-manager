"""Диагностика списком: что не так, насколько и чем чинится (Ф6, G3).

В отличие от одного ответа «одна причина + одно действие», здесь — полный
список найденных проблем. Каждый пункт::

    {
      "id": "vpn_off",
      "severity": "error" | "warn" | "info",
      "title": "VPN выключен",
      "detail": "Намерение — включённый VPN, а туннель не поднят.",
      "fix_action": "vpn.on" | None,   # имя метода API для кнопки
      "fix_label": "Включить VPN",
      "facts": ["desired: on", "vpn: off"]
    }

Правила читают только факты снапшота (``health``/``intent``/``vpn``/``zapret``/
``routes``/``refilter``) и настроек. Секреты не читаются по построению: факты
собираются из ``id``/``state`` и коротких кодов, без ``detail`` пунктов
health, адресов серверов и текстов ошибок.

``level``: ``error`` → ``down``, ``warn`` → ``degraded``, только ``info`` или
пусто → ``ok``. Режим «весь трафик через VPN» (``routing_mode="all"``) не
считает отсутствие zapret ошибкой: обход DPI там не нужен.
"""

from __future__ import annotations

import time
from typing import Any

__all__ = [
    "SEVERITY_RANK",
    "FIX_LABELS",
    "diagnose",
    "level",
]

#: Порядок показа: сначала то, без чего обход не работает.
SEVERITY_RANK = {"error": 0, "warn": 1, "info": 2}

#: id действия → текст кнопки. Действие исполняет API (Ф6b/Ф7).
FIX_LABELS = {
    "vpn.on": "Включить VPN",
    "vpn.restart": "Перезапустить VPN",
    "zapret.start": "Запустить zapret",
    "zapret.rescan": "Подобрать стратегию заново",
    "refilter.update": "Обновить список",
}

#: Период встроенного health — 10 минут (план 10.3); старше двух периодов
#: отчёт считается устаревшим.
HEALTH_MINUTES = 10
STALE_AFTER = 2 * HEALTH_MINUTES * 60.0


def _as_dict(value: Any) -> dict:
    return value if isinstance(value, dict) else {}


def _as_list(value: Any) -> list:
    return value if isinstance(value, list) else []


def _num(value: Any, default: float = 0.0) -> float:
    if isinstance(value, bool):
        return default
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _text(value: Any) -> str:
    return str(value or "").strip()


def _item(
    check_id: str,
    severity: str,
    title: str,
    detail: str,
    fix_action: str | None = None,
    facts: list[str] | None = None,
) -> dict:
    action = fix_action if fix_action in FIX_LABELS else None
    return {
        "id": check_id,
        "severity": severity,
        "title": title,
        "detail": detail,
        "fix_action": action,
        "fix_label": FIX_LABELS.get(action, "") if action else "",
        "facts": [str(fact) for fact in (facts or [])],
    }


def _health_stale(health: dict, now: float) -> bool:
    checked = _num(health.get("checked"), 0.0)
    if checked <= 0:
        return True
    if bool(health.get("stale", False)):
        return True
    # Метка из будущего — съехали часы; свежесть по ней не доказать, но и
    # «устарело» будет врать. Считаем свежим, как это делает health.
    return now - checked > STALE_AFTER


def _failed_items(health: dict) -> list[str]:
    failed = []
    for item in _as_list(health.get("items")):
        if not isinstance(item, dict):
            continue
        state = _text(item.get("state"))
        item_id = _text(item.get("id"))
        if item_id and state in ("bad", "warn", "down", "degraded"):
            failed.append(item_id)
    return failed[:5]


def _needs_zapret(settings: dict) -> bool:
    """Нужен ли обход DPI: не режим «всё через VPN» и есть что обходить."""
    mode = _text(settings.get("routing_mode")).lower() or "normal"
    if mode == "all":
        return False
    discord_via = _text(settings.get("discord_via")).lower()
    youtube_via_vpn = bool(settings.get("youtube_via_vpn", True))
    return discord_via == "zapret" or not youtube_via_vpn


def _check_items(check_results: Any, settings: dict) -> list[dict]:
    """Пользовательские проверки: неудача важной — warn, прочих — info."""
    by_id: dict[str, dict] = {}
    for raw in _as_list(settings.get("health_checks")):
        if isinstance(raw, dict) and _text(raw.get("id")):
            by_id[_text(raw.get("id"))] = raw
    items: list[dict] = []
    for result in _as_list(check_results):
        if not isinstance(result, dict):
            continue
        check_id = _text(result.get("id"))
        state = _text(result.get("state"))
        if not check_id or state in ("", "ok"):
            continue
        config = by_id.get(check_id) or {}
        name = _text(config.get("name")) or check_id
        important = bool(config.get("important", False))
        detail = _text(result.get("detail")) or state
        if state == "bad":
            severity = "warn" if important else "info"
            title = f"Проверка «{name}» не проходит"
        elif state == "warn":
            severity = "info"
            title = f"Проверка «{name}» с замечанием"
        else:
            severity = "info"
            title = f"Проверку «{name}» выполнить не удалось"
        items.append(
            _item(
                f"check_{check_id}",
                severity,
                title,
                detail,
                None,
                [f"check: {state}", f"important: {'yes' if important else 'no'}"],
            )
        )
    return items


def _decide(
    state: Any,
    settings: Any,
    check_results: Any = None,
    now: float | None = None,
) -> dict:
    """Правила по фактам состояния и настроек — чистая функция."""
    snapshot = _as_dict(state)
    cfg = _as_dict(settings)
    intent = _as_dict(snapshot.get("intent"))
    health = _as_dict(snapshot.get("health"))
    vpn = _as_dict(snapshot.get("vpn"))
    zapret = _as_dict(snapshot.get("zapret"))
    refilter = _as_dict(snapshot.get("refilter"))

    moment = time.time() if now is None else _num(now, time.time())
    desired = _text(intent.get("desired")) or _text(cfg.get("desired_mode")) or "on"
    vpn_state = _text(vpn.get("state")) or "off"
    caps_ok = bool(vpn.get("caps_ok", False))
    installed = bool(vpn.get("installed", False))
    needs_privileges = bool(vpn.get("needs_privileges", False))
    health_level = _text(health.get("level")) or "unknown"
    stale = _health_stale(health, moment)
    # Штатные фоновые подборы: стратегии zapret (служба обхода остановлена)
    # и сервера VPN (туннель может кратко перезапускаться). Пока они идут,
    # свежий down и «zapret не запущен» — ожидаемое следствие, а не проблема.
    zapret_tuning = bool(zapret.get("testing", False)) or (
        _text(health.get("verdict")) == "tuning"
    )
    vpn_selecting = bool(vpn.get("selecting", False)) or bool(
        snapshot.get("vpn_selecting", False)
    )
    quiet_activity = zapret_tuning or vpn_selecting

    items: list[dict] = []

    # 1. Устаревшие данные — info: по ним нельзя ставить диагноз.
    if stale:
        checked = _num(health.get("checked"), 0.0)
        items.append(
            _item(
                "health_stale",
                "info",
                "Данные проверок устарели",
                "Отчёт health старше двух периодов или его нет — дождитесь "
                "следующей проверки.",
                None,
                ["health: stale", f"checked: {int(checked)}"],
            )
        )

    # 2. Намерение «включён», а туннеля нет: это не сбой, а выключенный VPN.
    if desired == "on" and vpn_state != "on":
        items.append(
            _item(
                "vpn_off",
                "error",
                "VPN выключен",
                "Намерение — включённый VPN, но туннель не поднят.",
                "vpn.on",
                [f"desired: {desired}", f"vpn: {vpn_state}"],
            )
        )

    # 3. Свежий health down при работающем туннеле — повод лечить.
    if (
        not stale
        and health_level == "down"
        and vpn_state in ("on", "partial")
        and not quiet_activity
    ):
        failed = _failed_items(health)
        facts = ["health: down", f"vpn: {vpn_state}"] + [
            f"item: {item_id}" for item_id in failed
        ]
        items.append(
            _item(
                "health_down",
                "error",
                "Проверки показывают сбой",
                "Свежий отчёт health — down; попробуйте перезапустить "
                "соединение.",
                "vpn.restart",
                facts,
            )
        )

    # 4. Нет прав на TUN — без них VPN не поднимется; кнопки нет, нужен polkit.
    if (
        not caps_ok
        and desired != "off"
        and (installed or needs_privileges)
    ):
        items.append(
            _item(
                "caps_missing",
                "error",
                "Нет прав для VPN",
                "Для TUN-режима нужны повышенные права — разрешите их через "
                "polkit.",
                None,
                ["caps_ok: false", f"vpn: {'installed' if installed else 'needs_privileges'}"],
            )
        )

    # 5. Обход DPI выключен, а он нужен: в режиме «всё через VPN» — не нужен.
    if not bool(zapret.get("active", False)) and _needs_zapret(cfg) and not quiet_activity:
        no_strategy = _text(zapret.get("strategy")) == "no-strategy"
        items.append(
            _item(
                "zapret_inactive",
                "warn",
                "zapret не запущен",
                ("Для этой сети рабочая стратегия не находится — включите VPN "
                 "или запустите подбор заново.")
                if no_strategy else
                ("Обход DPI настроен, но служба zapret не активна — YouTube/"
                 "Discord могут не открываться."),
                "zapret.rescan" if no_strategy else "zapret.start",
                [
                    "zapret: inactive",
                    f"strategy: {_text(zapret.get('strategy')) or 'unknown'}",
                    f"mode: {_text(cfg.get('routing_mode')) or 'normal'}",
                ],
            )
        )

    # 6. Список Re:filter включён, но rule-set не загружен — info.
    if bool(refilter.get("enabled", False)) and not bool(refilter.get("loaded", False)):
        items.append(
            _item(
                "refilter_missing",
                "info",
                "Список заблокированных не загружен",
                "Re:filter включён, но локальные rule-set'ы не загружены.",
                "refilter.update",
                ["refilter: enabled, not loaded"],
            )
        )

    # 7. Свои проверки пользователя (результаты передаёт API/UI).
    items.extend(_check_items(check_results, cfg))

    items.sort(key=lambda item: SEVERITY_RANK.get(item["severity"], 9))
    return {"items": items, "level": level(items)}


def level(items: Any) -> str:
    """Уровень по списку: худший severity, ``info`` не ухудшает."""
    worst = 0
    for item in _as_list(items):
        if not isinstance(item, dict):
            continue
        severity = _text(item.get("severity"))
        worst = max(worst, {"info": 0, "warn": 1, "error": 2}.get(severity, 0))
    return {0: "ok", 1: "degraded", 2: "down"}[worst]


def diagnose(
    state: Any,
    settings: Any = None,
    check_results: Any = None,
    now: float | None = None,
) -> dict:
    """Публичная обёртка: всегда возвращает ``{items, level}``."""
    return _decide(state, settings, check_results, now)
