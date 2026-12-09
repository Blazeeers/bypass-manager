"""Рантайм-состояние omavpn (``state.json``, схема 2).

``state.json`` — единственный рантайм-источник. Его пишет только агент, атомарно
и с ростом ``rev``. Этот модуль отвечает за форму снапшота, безопасную загрузку,
запись без лишнего роста ``rev`` и перенос пользовательского намерения из
настроек.
"""

from __future__ import annotations

import copy
import json
import os
import time
from typing import Any

from . import paths
from .config import normalize_settings
from .store import bump_rev, load_json, save_json

__all__ = [
    "STATE_SCHEMA",
    "ICON_LEVELS",
    "ICON_MIN_GAP",
    "initial_state",
    "load_state",
    "save_state",
    "merge_intent",
    "icon_level",
    "derive",
]

STATE_SCHEMA = 2

#: Уровни иконки панели. ``unknown`` — «данных ещё нет», не зелёный и не красный.
ICON_LEVELS = ("unknown", "ok", "degraded", "down")
#: Сглаживание иконки: смена уровня не чаще раза в минуту (SPEC 2.1).
ICON_MIN_GAP = 60.0
#: Ухудшение принимается после стольких подряд отчётов (SPEC 2.1).
ICON_DOWN_AFTER = 3
ICON_DEGRADED_AFTER = 2

_LEVEL_RANK = {"down": 0, "degraded": 1, "unknown": 2, "ok": 3}

#: Задачи, которые означают «идёт подбор сервера VPN». Виджету это нужно,
#: чтобы показать свою анимацию и не пугать диагностикой: на время перебора
#: туннель может кратко перезапускаться.
VPN_SELECT_JOB_TYPES = (
    "vpn.best",
    "vpn.probe",
    "vpn.server_select",
    "server_select",
)
_HEALTH_ALIASES = {
    "warn": "degraded",
    "tuning": "ok",
    "bad": "down",
    "error": "down",
    "idle": "unknown",
}


def initial_state() -> dict[str, Any]:
    """Пустой снапшот схемы 2 со всеми секциями контракта (план 3.2).

    Значения — «данных ещё нет»: агент заполнит их первым циклом. ``ok=False``
    и ``icon.level="unknown"`` честнее, чем зелёная иконка на пустом месте.
    """
    now = time.time()
    return {
        "schema": STATE_SCHEMA,
        "rev": 0,
        "updated": now,
        "ok": False,
        "degraded": [],
        "intent": {
            "desired": "on",
            "autoconnect": False,
            "autoheal": True,
            "quiet": True,
            "theme": "auto",
            "youtube_via_vpn": True,
            "discord_via": "zapret",
        },
        "icon": {"level": "unknown", "busy": False, "quiet": True, "since": now},
        "vpn": {
            "installed": False,
            "state": "off",
            "mode": "tun",
            "stack": "gvisor",
            "strict_route": False,
            "pids": {},
            "started_at": 0,
            "uptime": 0,
            "profile_index": 0,
            "profile_name": "",
            "node_index": -1,
            "node_name": "auto",
            "socks_port": 10808,
            "http_port": 10809,
            "tun_iface": "omavpn0",
            "caps_ok": False,
            "last_error": "",
            "settings_error": "",
            "needs_privileges": False,
        },
        "zapret": {
            "installed": False,
            "active": False,
            "failed": False,
            "service": "",
            "autotune": "idle",
            "strategy": "",
            "net_key": "",
        },
        "tgwsproxy": {
            "installed": False,
            "running": False,
            "port": 1080,
            "listening": False,
            "churn": {"fd": 0, "close_wait": 0},
        },
        "health": {
            "checked": 0,
            "stale": True,
            "level": "unknown",
            "verdict": "unknown",
            "items": [],
        },
        "route_audit": {"at": 0, "count": 0, "fixed": 0, "probes": []},
        "routes": {"overrides": [], "direct_count": 0},
        "refilter": {"enabled": True, "loaded": False, "updated": 0},
        "traffic": {
            "rx": 0,
            "tx": 0,
            "rx_total": 0,
            "tx_total": 0,
            "series": [],
        },
        "profiles": [],
        "activity": [],
        "history_summary": {
            "window_hours": 48,
            "max_rows": 500,
            "since": 0,
            "checks": 0,
            "ok": 0,
            "bad": 0,
            "uptime": 0,
            "connections": 0,
            "heals": 0,
        },
        "diagnose": {
            "level": "unknown",
            "code": "",
            "title": "",
            "action": None,
            "facts": [],
        },
        "wizard": {
            "needed": True,
            "step": "transfer",
            "done": [],
            "skipped": [],
            "done_at": 0,
        },
        "updates": {"checked": 0, "components": {}, "outdated": []},
        "jobs": [],
        "net": {
            "key": "",
            "iface": "",
            "ssid": "",
            "strategy": "",
            "source": "none",
            "age": None,
            "updated": 0,
        },
        "fsm": {
            "state": "OFF",
            "desired": "on",
            "since": now,
            "fail_streak": 0,
            "needs_privileges": False,
            "heal_enabled": True,
            "decision": None,
            "dry_run": True,
        },
        "liveness": {
            "version": 1,
            "checked": 0,
            "vpn": "unknown",
            "vpn_reason": "",
            "vpn_confident": False,
            "vpn_mode": "tun",
            "vpn_tun": False,
            "zapret": "unknown",
            "zapret_reason": "",
            "zapret_intent": "unknown",
            "recovery": {
                "enabled": False,
                "state": "disabled",
                "note": "быстрое восстановление не включено",
                "last_at": 0,
                "next_at": 0,
                "last_ok": None,
            },
        },
    }


def _fill_missing(base: dict, extra: dict) -> dict:
    """Дополнить ``base`` недостающими ключами из ``extra`` (base приоритетнее).

    Нужно для снапшота, записанного прошлой версией пакета: новые секции
    появятся, а живые данные агента не затираются.
    """
    for key, value in extra.items():
        if key not in base:
            base[key] = copy.deepcopy(value)
        elif isinstance(base[key], dict) and isinstance(value, dict):
            _fill_missing(base[key], value)
    return base


def _comparable(state: dict) -> str:
    """Нормализованное содержимое без ``rev``/``updated`` — для проверки изменений."""
    body = {key: value for key, value in state.items() if key not in ("rev", "updated")}
    return json.dumps(body, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def _coerce_rev(state: dict) -> int:
    try:
        rev = int(state.get("rev", 0))
    except (TypeError, ValueError):
        rev = 0
    return max(rev, 0)


def load_state(
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Прочитать ``state.json``; при отсутствии/старой схеме — пустой снапшот.

    Битый файл откладывается в ``*.bak-<ts>`` (это делает :func:`load_json`), а
    вызывающий получает чистый снапшот — падать из-за состояния нельзя.
    """
    loaded = load_json(paths.state_path(root), default=None)
    if not isinstance(loaded.data, dict) or loaded.data.get("schema") != STATE_SCHEMA:
        return initial_state()
    state = _fill_missing(loaded.data, initial_state())
    # Старые снапшоты (до NEXT) держали recovery.reason/dead_streak. Новый
    # контракт — note без счётчика; лишние ключи убираем, чтобы форма не
    # расходилась с initial_state и панелью.
    live = state.get("liveness")
    if isinstance(live, dict):
        recovery = live.get("recovery")
        if isinstance(recovery, dict):
            recovery.pop("reason", None)
            recovery.pop("dead_streak", None)
    state["schema"] = STATE_SCHEMA
    state["rev"] = _coerce_rev(state)
    if not isinstance(state.get("updated"), (int, float)):
        state["updated"] = 0
    return state


def save_state(
    state: dict[str, Any],
    root: str | os.PathLike[str] | None = None,
) -> bool:
    """Атомарно записать снапшот. Возвращает ``True``, если содержимое изменилось.

    ``rev`` растёт только при реальном изменении: повторная запись того же
    снапшота (например, повторная миграция) не двигает ``rev`` и не трогает
    файл. Сравнение игнорирует ``rev`` и ``updated``.
    """
    if not isinstance(state, dict):
        raise TypeError("state должен быть объектом")
    if state.get("schema") != STATE_SCHEMA:
        state["schema"] = STATE_SCHEMA

    current_loaded = load_json(paths.state_path(root), default=None)
    current = current_loaded.data if isinstance(current_loaded.data, dict) else None
    if current is not None and current.get("schema") == STATE_SCHEMA:
        if _comparable(current) == _comparable(state):
            # Ничего не поменялось: сохраняем диск как источник rev/updated.
            state["rev"] = _coerce_rev(current)
            state["updated"] = current.get("updated", state.get("updated", 0))
            return False

    base_rev = 0
    if current is not None and current.get("schema") == STATE_SCHEMA:
        base_rev = _coerce_rev(current)
    state["rev"] = max(base_rev, _coerce_rev(state))
    bump_rev(state)
    state["updated"] = time.time()
    save_json(paths.state_path(root), state)
    return True


def merge_intent(state: dict[str, Any], settings: dict[str, Any]) -> dict[str, Any]:
    """Заполнить ``state["intent"]`` из настроек (декларация → намерение)."""
    source = normalize_settings(settings)
    current = state.get("intent")
    intent = current if isinstance(current, dict) else {}
    state["intent"] = intent
    intent.update(
        {
            "desired": source["desired_mode"],
            "autoconnect": source["autoconnect"],
            "autoheal": source["autoheal"],
            "quiet": source["quiet"],
            "theme": source["theme"],
            "youtube_via_vpn": source["youtube_via_vpn"],
            "discord_via": source["discord_via"],
        }
    )
    return intent


def _number(value: Any, default: float) -> float:
    if isinstance(value, bool):
        return default
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _normalize_level(value: Any) -> str:
    text = str(value or "").lower()
    text = _HEALTH_ALIASES.get(text, text)
    return text if text in _LEVEL_RANK else "unknown"


def icon_level(
    prev_icon: dict[str, Any] | None,
    health_level: str,
    now: float | None = None,
    *,
    min_gap: float = ICON_MIN_GAP,
) -> dict[str, Any]:
    """Уровень иконки с гистерезисом — чистая функция (тестируется без sleep).

    Правила SPEC 2.1 / план 3.2:

    * ``down`` — после :data:`ICON_DOWN_AFTER` отчётов подряд;
    * ``degraded`` — после :data:`ICON_DEGRADED_AFTER`;
    * улучшение применяется сразу, но сама иконка не меняется чаще, чем раз
      в ``min_gap`` секунд; первый вердикт из ``unknown`` — без задержки.

    Возвращает ``{level, busy, quiet, since}`` плюс служебные счётчики
    (``down_streak``/``degraded_streak``/``last_change``), которые вызывающий
    передаёт обратно в ``prev_icon`` на следующем отчёте.
    """
    moment = time.time() if now is None else float(now)
    previous = prev_icon if isinstance(prev_icon, dict) else {}
    level = _normalize_level(previous.get("level"))
    target = _normalize_level(health_level)

    down_streak = max(0, int(_number(previous.get("down_streak"), 0)))
    degraded_streak = max(0, int(_number(previous.get("degraded_streak"), 0)))
    if target == "down":
        down_streak += 1
        degraded_streak = 0
    elif target == "degraded":
        degraded_streak += 1
        down_streak = 0
    else:
        down_streak = 0
        degraded_streak = 0

    candidate = level
    if target == "down" and down_streak >= ICON_DOWN_AFTER:
        candidate = "down"
    elif target == "degraded" and degraded_streak >= ICON_DEGRADED_AFTER:
        candidate = "degraded"
    elif target == "ok":
        candidate = "ok"

    since = _number(previous.get("since"), moment)
    last_change = _number(previous.get("last_change"), since)
    if candidate != level:
        # Первый реальный вердикт применяем сразу; дальше — не чаще min_gap.
        blocked = level != "unknown" and (moment - last_change) < max(0.0, float(min_gap))
        if blocked:
            candidate = level
    if candidate != level:
        level = candidate
        since = moment
        last_change = moment

    return {
        "level": level,
        "busy": bool(previous.get("busy", False)),
        "quiet": bool(previous.get("quiet", True)),
        "since": since,
        # Служебное: нужно для следующего вызова, панель эти поля не рисует.
        "down_streak": down_streak,
        "degraded_streak": degraded_streak,
        "last_change": last_change,
    }


def derive(
    snapshot: dict[str, Any],
    settings: dict[str, Any] | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Пересчитать производные поля снапшота из собранных фактов.

    * ``intent`` — из ``settings.json`` (декларация намерения);
    * ``icon`` — гистерезис по ``health.level`` плюс ``busy`` из активных задач;
    * ``vpnOn`` — простой признак «туннель сейчас поднят»;
    * ``ok`` — грубый итог для шапки: нет ``degraded`` и VPN в нужном состоянии.

    Функция ничего не читает и не пишет: только пересчёт. Диагноз и история
    появятся в Ф6.
    """
    moment = time.time() if now is None else float(now)
    if isinstance(settings, dict):
        merge_intent(snapshot, settings)

    intent = snapshot.get("intent") if isinstance(snapshot.get("intent"), dict) else {}
    health = snapshot.get("health") if isinstance(snapshot.get("health"), dict) else {}
    vpn = snapshot.get("vpn") if isinstance(snapshot.get("vpn"), dict) else {}

    # Гистерезис двигаем ровно один раз на отчёт health, а не на каждый тик:
    # иначе один плохой замер за три пятисекундных тика красил иконку в down.
    # Признак отчёта — его ``checked``; тот же отчёт повторно не считаем.
    previous_icon = snapshot.get("icon")
    checked = _number(health.get("checked"), 0.0)
    previous_checked = _number(
        previous_icon.get("health_checked") if isinstance(previous_icon, dict) else None,
        -1.0,
    )
    if checked > 0 and isinstance(previous_icon, dict) and checked == previous_checked:
        icon = dict(previous_icon)
    else:
        icon = icon_level(
            previous_icon, str(health.get("level", "unknown")), moment
        )
        if checked > 0:
            icon["health_checked"] = checked
        else:
            icon.pop("health_checked", None)
    icon["quiet"] = bool(intent.get("quiet", icon.get("quiet", True)))
    jobs = snapshot.get("jobs") if isinstance(snapshot.get("jobs"), list) else []
    icon["busy"] = any(
        isinstance(job, dict) and job.get("status") == "running" for job in jobs
    )
    snapshot["icon"] = icon

    # Подбор сервера VPN: признак для UI (своя анимация и снятие тревоги).
    # Источник — реестр задач агента; kind'ы см. VPN_SELECT_JOB_TYPES.
    selecting = any(
        isinstance(job, dict)
        and job.get("status") == "running"
        and str(job.get("type", "")) in VPN_SELECT_JOB_TYPES
        for job in jobs
    )
    if isinstance(vpn, dict):
        vpn["selecting"] = selecting
        vpn["busy_select"] = selecting
    snapshot["vpn_selecting"] = selecting

    vpn_on = str(vpn.get("state", "")) == "on"
    # Быстрый локальный probe (5 с) главнее кэша тяжёлого сбора (30 с) только
    # в одну сторону: уверенно мёртвые процессы не должны до получаса
    # выглядеть зелёными. Живыми по одному probe не объявляем — это сделает
    # обычный сбор.
    live = snapshot.get("liveness") if isinstance(snapshot.get("liveness"), dict) else {}
    if live.get("vpn") == "dead" and live.get("vpn_confident"):
        vpn_on = False
    snapshot["vpnOn"] = vpn_on

    desired = str(intent.get("desired", "on"))
    degraded = snapshot.get("degraded") if isinstance(snapshot.get("degraded"), list) else []
    if desired == "off":
        ok = not degraded and not vpn_on
    else:
        ok = vpn_on and not degraded and icon["level"] in ("ok", "degraded", "unknown")
    snapshot["ok"] = bool(ok)
    return snapshot
