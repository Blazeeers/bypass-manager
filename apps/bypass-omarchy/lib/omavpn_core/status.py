"""Агрегатор реального статуса для дашборда (Ф1, режим «только чтение»).

Модуль **не выполняет действий**: он вызывает существующие скрипты с
JSON-флагами, разбирает ответ и раскладывает его по секциям ``state.json``
(план 3.2). Никаких ``on/off/restart/heal/best/probe`` здесь нет и быть не
должно — этим займётся FSM в Ф4.

Источник данных — те же команды, что уже использует виджет:

* ``bin/bypass-status --json`` — агрегат (vpn, zapret, tgwsproxy, health из
  кэша, route_audit, updates, direct);
* ``bin/omavpn --json status`` — детальный статус VPN (порты, режим,
  аптайм, профиль/нода, пути YouTube/Telegram);
* ``bin/omavpn --json route list`` — оверрайды и маршруты для сетевой карты;
* ``bin/omavpn --json refilter status`` — Re:filter (заблокированный список);
* ``bin/bypass-status --health-json`` — только если ``health=True`` (сеть,
  без самовосстановления); по умолчанию берётся кэш из ``--json``.

Любой сбой раздела не роняет сбор: секция получает безопасные умолчания, а
имя источника попадает в ``degraded``. Пути к скриптам — параметр; по
умолчанию ``<repo>/bin/...`` рядом с пакетом, а не ``~/.local/bin``.
"""

from __future__ import annotations

import json
import os
import subprocess
import time
from pathlib import Path
from typing import Any, Mapping

from . import updater

__all__ = [
    "DEFAULT_TIMEOUT",
    "DEFAULT_HEALTH_TIMEOUT",
    "default_scripts",
    "collect_state",
    "health_level",
]

#: Таймаут обычного JSON-вызова (статус читается с диска, сеть не нужна).
DEFAULT_TIMEOUT = 12.0
#: Таймаут health-прогона: внутри сетевые пробы и проверка видео.
DEFAULT_HEALTH_TIMEOUT = 150.0


def default_scripts(repo_root: str | os.PathLike[str] | None = None) -> dict[str, str]:
    """Пути к скриптам по умолчанию — ``<repo>/bin``, не ``~/.local/bin``."""
    base = Path(repo_root) if repo_root is not None else Path(__file__).resolve().parents[2]
    return {
        "omavpn": str(base / "bin" / "omavpn"),
        "bypass_status": str(base / "bin" / "bypass-status"),
    }


def _resolve_scripts(scripts: Mapping[str, Any] | None) -> dict[str, str]:
    """Явные пути из ``scripts`` поверх умолчания ``<repo>/bin``."""
    resolved = default_scripts()
    if isinstance(scripts, Mapping):
        for key in ("omavpn", "bypass_status"):
            value = scripts.get(key)
            if value:
                resolved[key] = str(value)
    return resolved


def _run_json(command: list[str], timeout: float) -> tuple[dict | None, str]:
    """Запустить скрипт и вернуть JSON-объект либо ``(None, причина)``.

    Не бросает исключений: таймаут, отсутствие файла, мусор в stdout — всё
    превращается в причину, которую вызывающий запишет в ``degraded``.
    """
    try:
        proc = subprocess.run(
            command,
            capture_output=True,
            text=True,
            timeout=max(0.1, float(timeout)),
        )
    except (OSError, subprocess.SubprocessError, ValueError) as exc:
        return None, f"{type(exc).__name__}: {exc}"

    text = (proc.stdout or "").strip()
    if not text:
        err = (proc.stderr or "").strip()
        reason = "пустой вывод"
        if err:
            reason += f": {err.splitlines()[0][:200]}"
        return None, reason

    candidates = [text]
    last_line = text.splitlines()[-1].strip()
    if last_line and last_line != text:
        candidates.append(last_line)
    for candidate in candidates:
        try:
            data = json.loads(candidate)
        except (ValueError, TypeError):
            continue
        if isinstance(data, dict):
            return data, ""
    return None, "вывод не JSON-объект"


def _dict(value: Any) -> dict:
    return value if isinstance(value, dict) else {}


def _list(value: Any) -> list:
    return value if isinstance(value, list) else []


def _num(value: Any, default: float = 0.0) -> float:
    if isinstance(value, bool):
        return default
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _int(value: Any, default: int = 0) -> int:
    return int(_num(value, default))


def _str(value: Any) -> str:
    return "" if value is None else str(value)


def _tri(value: Any) -> bool | None:
    """Третий вариант: True/False как есть, всё остальное — «неизвестно» (None)."""
    return value if isinstance(value, bool) else None


def health_level(verdict: Any) -> str:
    """Вердикт health → уровень иконки. Неизвестное — ``unknown``."""
    return {
        "ok": "ok",
        # tuning — штатный autotune zapret: это не деградация и не повод лечить.
        "tuning": "ok",
        "warn": "degraded",
        "bad": "down",
        "error": "down",
    }.get(str(verdict or "").lower(), "unknown")


# --------------------------------------------------------------------------- #
# Секции
# --------------------------------------------------------------------------- #

def _vpn_section(
    status: dict,
    bypass_vpn: dict,
    settings: dict,
    now: float,
) -> dict:
    """VPN из ``omavpn status``; если его нет — из агрегата ``bypass-status``."""
    running = bool(status.get("running", bypass_vpn.get("running", False)))
    xray_alive = bool(status.get("xray_alive", bypass_vpn.get("xray_alive", False)))
    sbox_alive = bool(status.get("sbox_alive", bypass_vpn.get("sbox_alive", False)))
    if running:
        vpn_state = "on"
    elif xray_alive or sbox_alive:
        # Частичная живость: часть процессов жива, трафик может идти в мёртвый
        # socks. Это не «выключен намеренно» — отмечаем отдельно.
        vpn_state = "partial"
    else:
        vpn_state = "off"

    uptime = max(0, _int(status.get("uptime", bypass_vpn.get("uptime", 0))))
    started_at = int(now - uptime) if uptime > 0 else 0
    return {
        "installed": bool(status.get("installed", bypass_vpn.get("installed", False))),
        "state": vpn_state,
        "mode": _str(status.get("mode", bypass_vpn.get("mode", settings.get("mode", "tun")))),
        "stack": _str(settings.get("stack", "gvisor")),
        "strict_route": bool(status.get("strict_route", settings.get("strict_route", False))),
        # pids в старом CLI не отдаются: Ф2 добавит pid+starttime из /proc.
        "pids": {},
        "started_at": started_at,
        "uptime": uptime,
        "profile_index": _int(status.get("profile_index", settings.get("profile_index", 0))),
        "profile_name": _str(status.get("profile_name", bypass_vpn.get("profile", ""))),
        "node_index": _int(status.get("node_index", settings.get("node_index", -1)), -1),
        "node_name": _str(status.get("node_name", bypass_vpn.get("node", "auto")) or "auto"),
        "socks_port": _int(status.get("socks_port", 10808), 10808),
        "http_port": _int(status.get("http_port", 10809), 10809),
        "tun_iface": _str(status.get("tun_iface", "omavpn0") or "omavpn0"),
        "caps_ok": bool(status.get("caps_ok", bypass_vpn.get("caps_ok", False))),
        "last_error": _str(status.get("last_error", bypass_vpn.get("error", ""))),
        "settings_error": _str(
            status.get("settings_error", bypass_vpn.get("settings_error", ""))
        ),
        "xray_alive": xray_alive,
        "sbox_alive": sbox_alive,
        # Счётчики интерфейса: traffic.py может взять их отсюда (иначе /proc).
        "rx": _int(status.get("rx", bypass_vpn.get("rx", 0))),
        "tx": _int(status.get("tx", bypass_vpn.get("tx", 0))),
    }


def _zapret_section(raw: dict) -> dict:
    service = _str(raw.get("service", ""))
    if not service:
        return {
            "installed": False,
            "active": False,
            "failed": False,
            "service": "",
            "autotune": "idle",
            "strategy": "",
            "net_key": "",
        }
    autotune = _str(raw.get("autotune", ""))
    return {
        # Отдельного признака установки в JSON нет: пустой/unknown service
        # означает «не нашли», а не «пакет стоит».
        "installed": service not in ("", "unknown"),
        "active": service == "active",
        # ``systemctl is-active`` отдаёт и ``failed``, и ``inactive``. Это
        # разные факты: авария против ручного выключения. Никаких новых
        # вызовов не нужно — поле уже пришло в общем сборе.
        "failed": service == "failed",
        "service": service,
        "autotune": "running" if autotune == "active" else "idle",
        "autotune_service": autotune,
        "strategy": _str(raw.get("mode") or raw.get("strategy", "")),
        "net_key": _str(raw.get("network", "")),
        "iface": _str(raw.get("iface", "")),
        "timer": _str(raw.get("timer", "")),
        "testing": bool(raw.get("testing", False)),
        # Oneshot-юнит автоподбора zapret2 (zapret2-strategy.service).
        "strategy_service": _str(raw.get("strategy_service", "")),
        "retry_in": _int(raw.get("retry_in", 0)),
    }


def _tgws_section(raw: dict) -> dict:
    if not raw:
        return {
            "installed": False,
            "running": False,
            "port": 0,
            "listening": False,
            # Проба прямого канала: None — не проверяли/неизвестно.
            "reachable": None,
            "working": None,
            "reason": "",
            "churn": {"fd": 0, "close_wait": 0},
        }
    running = bool(raw.get("running", False))
    listening = bool(raw.get("listening", False))
    churn = _dict(raw.get("churn"))
    return {
        "installed": bool(running or listening),
        "running": running,
        "pid": _int(raw.get("pid", 0)),
        "port": _int(raw.get("port", 0)),
        "listening": listening,
        "cfproxy": bool(raw.get("cfproxy", False)),
        "h2": bool(raw.get("h2", False)),
        "pool_size": _int(raw.get("pool_size", 0)),
        # «Мост слушает» и «Telegram через него доступен» — разные факты.
        "reachable": _tri(raw.get("reachable")),
        "working": _tri(raw.get("working")),
        "reason": _str(raw.get("reason", "")),
        "churn": {
            "fd": _int(churn.get("fd", 0)),
            "close_wait": _int(churn.get("close_wait", 0)),
            "verdict": _str(churn.get("verdict", "")),
        },
    }


def _health_section(raw: dict) -> dict:
    if not raw:
        return {
            "checked": 0,
            "stale": True,
            "level": "unknown",
            "verdict": "unknown",
            "items": [],
        }
    verdict = _str(raw.get("verdict", "") or "unknown")
    items: list[dict] = []
    for item in _list(raw.get("items")):
        if not isinstance(item, dict):
            continue
        state = _str(item.get("state", "")) or "unknown"
        items.append(
            {
                "id": _str(item.get("id", "")),
                "name": _str(item.get("name", "")),
                "state": state,
                "detail": _str(item.get("detail", "")),
                **({"ms": _int(item["ms"])} if "ms" in item else {}),
            }
        )
    return {
        "checked": _num(raw.get("checked", 0)),
        "stale": bool(raw.get("stale", False)),
        "level": health_level(verdict),
        "verdict": verdict,
        "summary": _str(raw.get("summary", "")),
        "items": items,
        "age": _int(raw.get("age", 0)),
        "vpn_idle": bool(raw.get("vpn_idle", False)),
    }


def _route_audit_section(raw: dict) -> dict:
    if not raw:
        return {"at": 0, "count": 0, "fixed": 0, "probes": [], "verdict": "unknown"}
    return {
        "at": _num(raw.get("checked", 0)),
        "count": _int(raw.get("count", 0)),
        "fixed": _int(raw.get("fixed", 0)),
        "verdict": _str(raw.get("verdict", "") or "unknown"),
        "summary": _str(raw.get("summary", "")),
        "stale": bool(raw.get("stale", False)),
        "probes": [
            {
                "domain": _str(item.get("domain", "")),
                "path": _str(item.get("path", "")),
                "after": bool(item.get("after", False)),
                "action": _str(item.get("action", "")),
                "detail": _str(item.get("detail", "")),
            }
            for item in _list(raw.get("probes"))
            if isinstance(item, dict)
        ],
    }


def _routes_section(raw: dict, status: dict) -> dict:
    overrides = [
        {
            "domain": _str(item.get("domain", "")),
            "path": _str(item.get("path", "")),
            "reason": _str(item.get("reason", "")),
            "since": _num(item.get("ts", 0)),
        }
        for item in _list(raw.get("overrides"))
        if isinstance(item, dict) and item.get("domain")
    ]
    entries = [
        {
            "domain": _str(item.get("domain", "")),
            "path": _str(item.get("path", "")),
            "source": _str(item.get("source", "")),
            "reason": _str(item.get("reason", "")),
            "ts": _num(item.get("ts", 0)),
        }
        for item in _list(raw.get("routes"))
        if isinstance(item, dict) and item.get("domain")
    ]
    direct_count = len({entry["domain"] for entry in entries if entry["path"] == "direct"})
    return {
        "overrides": overrides,
        "entries": entries,
        "direct_count": direct_count,
        "always_direct": [_str(x) for x in _list(raw.get("always_direct")) if x],
        "always_proxy": [_str(x) for x in _list(raw.get("always_proxy")) if x],
        # Пути YouTube/Telegram — уже вычислены CLI без сети (по правилам/флагам).
        "youtube_path": _dict(status.get("youtube_path")),
        "telegram_path": _dict(status.get("telegram_path")),
    }


def _refilter_section(raw: dict, settings: dict) -> dict:
    if not raw:
        return {
            "enabled": bool(settings.get("blocked_list_enabled", True)),
            "loaded": False,
            "updated": 0,
        }
    files = _dict(raw.get("files"))
    domain = _dict(files.get("domain"))
    ip = _dict(files.get("ip"))
    if files:
        loaded = bool(domain.get("ok", False) and ip.get("ok", False))
    else:
        loaded = bool(raw.get("loaded", False))
    return {
        "enabled": bool(raw.get("enabled", settings.get("blocked_list_enabled", True))),
        "loaded": loaded,
        "updated": _num(raw.get("updated", 0)),
        "total_bytes": _int(raw.get("total_bytes", 0)),
    }


def _updates_section(raw: dict) -> dict:
    if not raw:
        return {"checked": 0, "components": {}, "outdated": []}
    components: dict[str, dict] = {}
    outdated: list[str] = []
    for name in ("zapret", "tgwsproxy"):
        value = _dict(raw.get(name))
        if not value:
            continue
        installed = _str(value.get("installed", ""))
        latest = _str(value.get("latest", ""))
        # Правило SPEC 2.4: неизвестная установленная версия не считается
        # устаревшей — иначе панель вечно предлагала бы «обновить».
        update = bool(value.get("update", False)) and bool(installed) and bool(latest)
        components[name] = {
            "installed": installed,
            "latest": latest,
            "update": update,
        }
        if update:
            outdated.append(name)
    return {
        "checked": _num(raw.get("checked", 0)),
        "components": components,
        "outdated": outdated,
    }


def _compat_updates(raw: Any) -> dict:
    """Привести секцию обновлений к форме, понятной старой и новой панели.

    v4 пишет ``outdated``, прежние кэши — ``update``; оставляем оба ключа.
    ``checked`` может отсутствовать или быть строкой, ``program`` — отсутствовать.
    """
    raw = _dict(raw)
    components: dict[str, dict] = {}
    for name, value in _dict(raw.get("components")).items():
        item = _dict(value)
        if not item:
            continue
        installed = _str(item.get("installed", ""))
        latest = _str(item.get("latest", ""))
        stale = bool(item.get("outdated", item.get("update", False)))
        if not installed or not latest:
            stale = False
        entry = {
            "installed": installed,
            "latest": latest,
            "outdated": stale,
            "update": stale,
        }
        if item.get("error"):
            entry["error"] = _str(item["error"])
        components[str(name)] = entry
    program: dict | None = None
    program_raw = _dict(raw.get("program"))
    if program_raw:
        installed = _str(program_raw.get("installed", ""))
        latest = _str(program_raw.get("latest", ""))
        stale = bool(program_raw.get("outdated", program_raw.get("update", False)))
        if not installed or not latest:
            stale = False
        program = {
            "installed": installed,
            "latest": latest,
            "outdated": stale,
            "update": stale,
        }
        for key in ("label", "error"):
            if program_raw.get(key):
                program[key] = _str(program_raw[key])
    outdated_raw = raw.get("outdated")
    outdated = [str(name) for name in outdated_raw] if isinstance(outdated_raw, list) else []
    if not outdated:
        outdated = [name for name, entry in components.items() if entry["outdated"]]
        if program and program["outdated"]:
            outdated.append("program")
    result: dict[str, Any] = {
        "checked": _num(raw.get("checked", 0)),
        "components": components,
        "outdated": outdated,
    }
    if program is not None:
        result["program"] = program
    if raw.get("error"):
        result["error"] = _str(raw["error"])
    if raw.get("cached"):
        result["cached"] = True
    return result


# --------------------------------------------------------------------------- #
# Публичный вход
# --------------------------------------------------------------------------- #

def collect_state(
    settings: Mapping[str, Any] | None = None,
    *,
    root: str | os.PathLike[str] | None = None,
    scripts: Mapping[str, Any] | None = None,
    now: float | None = None,
    health: bool = False,
    timeout: float = DEFAULT_TIMEOUT,
    health_timeout: float = DEFAULT_HEALTH_TIMEOUT,
) -> dict[str, Any]:
    """Собрать секции статуса для ``state.json``. Только чтение.

    Возвращает словарь с ключами ``vpn``, ``zapret``, ``tgwsproxy``,
    ``health``, ``route_audit``, ``routes``, ``refilter``, ``updates``,
    ``direct`` и ``degraded``. Вызывающий (supervisor) раскладывает их по
    снапшоту; здесь нет ни одного действия над VPN или сервисами.
    """
    source_settings = settings if isinstance(settings, Mapping) else {}
    settings_dict = dict(source_settings)
    moment = time.time() if now is None else float(now)
    resolved = _resolve_scripts(scripts)
    degraded: list[str] = []

    def call(name: str, command: list[str], wait: float = timeout) -> dict:
        data, reason = _run_json(command, wait)
        if data is None:
            degraded.append(name)
            return {}
        return data

    bypass = call("bypass_status", [resolved["bypass_status"], "--json"])
    status = call("vpn_cli", [resolved["omavpn"], "--json", "status"])
    routes_raw = call("routes", [resolved["omavpn"], "--json", "route", "list"])
    refilter_raw = call("refilter", [resolved["omavpn"], "--json", "refilter", "status"])

    # Health: по умолчанию — кэш из агрегата. Явный health=True запускает
    # `--health-json` (сеть, без самовосстановления) и только раз в интервал.
    health_raw = _dict(bypass.get("health"))
    if health:
        fresh = call("health", [resolved["bypass_status"], "--health-json"], health_timeout)
        if fresh:
            health_raw = fresh

    bypass_vpn = _dict(bypass.get("vpn"))
    vpn = _vpn_section(status, bypass_vpn, settings_dict, moment)
    if not status and not bypass_vpn:
        # Оба источника молчат — vpn остаётся безопасными умолчаниями.
        vpn = _vpn_section({}, {}, settings_dict, moment)

    # Обновления: таймер пишет кэш CLI, панель читает снапшот. Если проверка
    # уже была (checked > 0), отдаём v4-контракт (outdated/program); иначе —
    # легаси-секцию из bypass-status, чтобы не терять старые установки.
    updates_section = _updates_section(_dict(bypass.get("updates")))
    try:
        fresh_updates = updater.cached(root)
    except OSError:
        fresh_updates = {}
    if _num(fresh_updates.get("checked", 0)) > 0:
        updates_section = fresh_updates
    # Панель бывает старой и новой: отдаём оба ключа (update/outdated) и
    # терпим отсутствующий program/checked.
    updates_section = _compat_updates(updates_section)

    result: dict[str, Any] = {
        "vpn": vpn,
        "zapret": _zapret_section(_dict(bypass.get("zapret"))),
        "tgwsproxy": _tgws_section(_dict(bypass.get("tgwsproxy"))),
        "health": _health_section(health_raw),
        "route_audit": _route_audit_section(_dict(bypass.get("route_audit"))),
        "routes": _routes_section(routes_raw, status),
        "refilter": _refilter_section(refilter_raw, settings_dict),
        "updates": updates_section,
        "direct": {
            "file": _str(_dict(bypass.get("direct")).get("file", "")),
            "count": _int(_dict(bypass.get("direct")).get("count", 0)),
            "youtube": _dict(status.get("youtube_path")),
            "telegram": _dict(status.get("telegram_path")),
        },
        "degraded": degraded,
    }
    # Сообщаем наружу, что источник данных — реальное чтение, а не догадка.
    result["sources"] = {
        "bypass_status": bool(bypass),
        "vpn_cli": bool(status),
        "routes": bool(routes_raw),
        "refilter": bool(refilter_raw),
    }
    return result
