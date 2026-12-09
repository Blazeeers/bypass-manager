"""Read-only отчёт поддержки для сторонних ИИ-агентов.

Модуль собирает картину «что с bypass-omarchy сейчас» из файлов состояния,
настроек, истории и (только по запросу) read-only ``systemctl --user show``.
Он не запускает VPN, не трогает службы, маршруты и настройки, не читает файл
подписки и конфиг TgWsProxy.

Правила:

* файлы читаются напрямую через :func:`_read_json_ro` — без ``store.load_json``,
  который откладывает битый файл в ``*.bak-*`` и тем самым пишет на диск;
* никакая строка из состояния не попадает в argv: внешние команды — только
  фиксированные ``systemctl --user show …`` и ``systemctl --user restart …``;
* перед выдачей весь отчёт проходит :func:`_scrub`: секретные ключи
  выбрасываются, ссылки ``vless://`` и подобные скрываются целиком;
* единственное разрешённое действие — :func:`restart_agent`: перезапуск
  ``omavpn-agent.service``, VPN и обходы при этом не затрагиваются.
"""

from __future__ import annotations

import copy
import json
import os
import re
import stat as stat_mod
import subprocess
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any, Callable, Mapping

from . import __version__, checks as checks_mod, config, diagnose, history, paths, secrets, updater
from .state import STATE_SCHEMA, initial_state

__all__ = [
    "REPORT_SCHEMA",
    "AGENT_UNIT",
    "RESTART_ARGV",
    "SUPPORTED_UNITS",
    "STATE_STALE_AFTER",
    "build_report",
    "restart_agent",
    "detect_source",
    "report_exit_code",
]

REPORT_SCHEMA = 1
AGENT_UNIT = "omavpn-agent.service"
RESTART_ARGV = ("systemctl", "--user", "restart", AGENT_UNIT)
SUPPORTED_UNITS = (
    "omavpn-agent.service",
    "omavpn-guard.timer",
    "omavpn-route-audit.timer",
    "omavpn-route-recheck.timer",
    "omavpn-updates.timer",
    "omavpn-autoupdate.timer",
    "omavpn-refilter.timer",
    "tg-ws-proxy.service",
)
#: state.json старше этого возраста считается несвежим: агент пишет его
#: каждый цикл supervisor (по умолчанию 5 с), 180 с — с большим запасом.
STATE_STALE_AFTER = 180.0
_LOG_TAIL_BYTES = 64 * 1024
_LOG_TAIL_LINES = 40
_SYSTEMCTL_TIMEOUT = 5.0
_RESTART_TIMEOUT = 30.0

Runner = Callable[[list[str], float], Any]

#: Ссылки целиком: после redact_text от них остаётся схема и хост, а нам в
#: отчёте не нужен даже хост — заменяем всю ссылку.
_SECRET_LINK_RE = re.compile(
    r"\b(?:vless|vmess|trojan|ss|ssr|hysteria2|hy2|tuic)://[^\s\"'<>]+",
    re.IGNORECASE,
)
#: Секретные параметры в свободном тексте (лог, last_error): убираем вместе с
#: именем, чтобы в отчёте не осталось даже слова ``publicKey``.
_SECRET_PARAM_RE = re.compile(
    r"\b(?:publicKey|privateKey|shortId|password|passwd|psk|uuid|token|secret|"
    r"apikey|api_key|obfs[-_]?password)\b"
    r"\s*[:=]\s*[^\s&,;}\"'<>`]+",
    re.IGNORECASE,
)
#: Ключи, которых в отчёте не должно быть вовсе (не только значение).
_SECRET_KEY_NAMES = frozenset(
    {
        "uuid",
        "password",
        "passwd",
        "pswd",
        "psk",
        "privatekey",
        "publickey",
        "shortid",
        "pbk",
        "sid",
        "spx",
        "subscription",
        "subscriptionurl",
        "token",
        "secret",
        "apikey",
        "cookie",
        "obfspassword",
    }
)


def _norm_key(key: Any) -> str:
    return re.sub(r"[-_\s]", "", str(key or "")).lower()


def _read_json_ro(path: Path) -> tuple[Any, str, bool]:
    """Прочитать JSON, ничего не записывая. ``(data, error, missing)``.

    В отличие от ``store.load_json`` битый файл не копируется в ``*.bak-*``:
    отчёт обязан быть строго read-only.
    """
    try:
        text = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return None, "", True
    except OSError as exc:
        return None, f"не читается: {exc.strerror or exc}", False
    try:
        return json.loads(text), "", False
    except ValueError as exc:
        return None, f"битый JSON: {exc}", False


def _short(path: str | os.PathLike[str] | None) -> str:
    """Домашний путь сократить до ``~``; чужой оставить как есть."""
    if path is None:
        return ""
    text = str(path)
    home = os.path.expanduser("~")
    if home and text == home:
        return "~"
    if home and text.startswith(home + os.sep):
        return "~/" + text[len(home) + 1 :]
    return text


def _merge_defaults(base: dict, extra: Mapping[str, Any]) -> dict:
    """Дополнить копию ``base`` данными ``extra``; недостающие секции остаются."""
    out = copy.deepcopy(base)
    for key, value in extra.items():
        if key not in out:
            out[key] = copy.deepcopy(value)
        elif isinstance(out.get(key), dict) and isinstance(value, Mapping):
            out[key] = _merge_defaults(out[key], value)
        else:
            out[key] = copy.deepcopy(value)
    return out


def _version_tuple(text: Any) -> tuple[int, ...] | None:
    """Числовая версия кортежем; ``None`` — если это не версия."""
    value = str(text or "").strip().lstrip("vV")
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
        return None
    while len(parts) > 1 and parts[-1] == 0:
        parts.pop()
    return tuple(parts)


def detect_source(root: str | os.PathLike[str] | None = None) -> str:
    """``installed``, если запущен код из ``~/.local/lib``, иначе ``repo``."""
    try:
        core = Path(__file__).resolve()
        installed = (paths.root(root) / ".local" / "lib" / "omavpn_core").resolve()
        if installed == core.parent or installed in core.parents:
            return "installed"
    except OSError:
        pass
    return "repo"


def _installed_program_version(root: str | os.PathLike[str] | None) -> tuple[str, str]:
    """Версия установленного пакета и её источник. Только чтение файлов."""
    base = paths.root(root)
    init_path = base / ".local" / "lib" / "omavpn_core" / "__init__.py"
    try:
        text = init_path.read_text(encoding="utf-8")
    except OSError:
        text = ""
    match = re.search(r'__version__\s*=\s*["\']([^"\']+)["\']', text)
    if match:
        return match.group(1), _short(init_path)
    manifest = (
        base
        / ".config"
        / "omarchy"
        / "plugins"
        / "io.github.blazeeers.omavpn"
        / "manifest.json"
    )
    data, _error, _missing = _read_json_ro(manifest)
    if isinstance(data, dict) and str(data.get("version", "")).strip():
        return str(data["version"]).strip(), _short(manifest)
    return "", ""


def _installed_components(
    root: str | os.PathLike[str] | None,
    snapshot: Mapping[str, Any],
) -> dict[str, str]:
    """Установленные версии компонентов без записи на диск.

    Повторяет порядок источников :func:`omavpn_core.updater.installed_versions`,
    но читает файлы через :func:`_read_json_ro`.
    """
    result = {name: "" for name in updater.COMPONENTS}
    base = paths.root(root)
    sources: list[dict[str, str]] = []
    for path in (
        paths.state_dir(root) / "versions.json",
        base / ".local" / "share" / "omavpn" / "versions.json",
    ):
        data, _error, _missing = _read_json_ro(path)
        if isinstance(data, dict):
            sources.append(
                {
                    str(key): str(value)
                    for key, value in data.items()
                    if isinstance(value, (str, int, float)) and not isinstance(value, bool)
                }
            )
    known = snapshot.get("installed")
    if isinstance(known, Mapping):
        sources.append({str(key): str(value) for key, value in known.items()})
    aliases = {"tgwsproxy": "tgws", "xray": "xray-core"}
    for source in sources:
        for key, value in source.items():
            name = aliases.get(key, key)
            if name in result and not result[name] and str(value).strip():
                result[name] = str(value).strip()
    return result


def _settings_summary(
    root: str | os.PathLike[str] | None,
) -> tuple[dict[str, Any], dict[str, Any]]:
    """Краткая выжимка настроек без профилей, подписок и прочих секретов."""
    data, error, missing = _read_json_ro(paths.settings_path(root))
    loaded_ok = not error and (missing or isinstance(data, dict))
    normalized = config.normalize_settings(data if isinstance(data, dict) else {})
    summary = {
        "present": not missing,
        "ok": loaded_ok,
        "error": error or ("" if isinstance(data, dict) or missing else "ожидался объект JSON"),
        "desired_mode": normalized["desired_mode"],
        "autoconnect": bool(normalized["autoconnect"]),
        "autoheal": bool(normalized["autoheal"]),
        "local_recovery": bool(normalized["local_recovery"]),
        "quiet": bool(normalized["quiet"]),
        "mode": normalized["mode"],
        "stack": normalized["stack"],
        "blocked_list_enabled": bool(normalized["blocked_list_enabled"]),
        "health_checks": len(normalized.get("health_checks") or []),
        "profiles": len(normalized.get("profiles") or []),
    }
    return summary, normalized


def _default_runner(argv: list[str], timeout: float) -> Any:
    return subprocess.run(
        list(argv),
        capture_output=True,
        text=True,
        timeout=timeout,
        check=False,
    )


def _services(runner: Runner) -> dict[str, Any]:
    """Состояние user-юнитов через ``systemctl --user show`` — только чтение."""
    units: dict[str, Any] = {}
    for unit in SUPPORTED_UNITS:
        argv = [
            "systemctl",
            "--user",
            "show",
            unit,
            "--property=LoadState,ActiveState,SubState,UnitFileState,MainPID",
        ]
        try:
            proc = runner(argv, _SYSTEMCTL_TIMEOUT)
        except (OSError, subprocess.SubprocessError) as exc:
            return {"available": False, "error": str(exc), "units": units}
        raw = getattr(proc, "stdout", "") or ""
        fields: dict[str, str] = {}
        for line in str(raw).splitlines():
            key, sep, value = line.partition("=")
            if sep:
                fields[key.strip()] = value.strip()
        rc = getattr(proc, "returncode", 1)
        units[unit] = {
            "load": fields.get("LoadState", ""),
            "active": fields.get("ActiveState", ""),
            "sub": fields.get("SubState", ""),
            "enabled": fields.get("UnitFileState", ""),
            "pid": fields.get("MainPID", ""),
            "ok": rc == 0,
        }
    return {"available": True, "units": units}


def _socket_info(root: str | os.PathLike[str] | None) -> dict[str, Any]:
    sock = paths.runtime_dir(root) / "agent.sock"
    info: dict[str, Any] = {"path": _short(sock), "exists": False, "is_socket": False}
    try:
        stat = sock.stat()
    except OSError:
        return info
    info["exists"] = True
    info["is_socket"] = stat_mod.S_ISSOCK(stat.st_mode)
    info["age_seconds"] = round(max(0.0, time.time() - stat.st_mtime), 1)
    return info


def _log_tail(root: str | os.PathLike[str] | None) -> dict[str, Any]:
    path = paths.state_dir(root) / "agent.log"
    info: dict[str, Any] = {"path": _short(path), "present": False, "lines": []}
    try:
        size = path.stat().st_size
        with path.open("rb") as handle:
            if size > _LOG_TAIL_BYTES:
                handle.seek(size - _LOG_TAIL_BYTES)
            data = handle.read()
    except OSError:
        return info
    info["present"] = True
    info["truncated"] = size > _LOG_TAIL_BYTES
    text = data.decode("utf-8", "replace")
    lines = text.splitlines()[-_LOG_TAIL_LINES:]
    info["lines"] = [_scrub_text(line) for line in lines]
    return info


def _scrub_text(text: Any) -> str:
    if not isinstance(text, str):
        return text
    masked = secrets.redact_text(text)
    masked = _SECRET_LINK_RE.sub("[ссылка скрыта]", masked)
    return _SECRET_PARAM_RE.sub("[скрыто]", masked)


def _scrub(value: Any) -> Any:
    """Убрать секреты из отчёта: ключи целиком, значения — маской/ссылкой."""
    if isinstance(value, dict):
        out: dict[Any, Any] = {}
        for key, item in value.items():
            if _norm_key(key) in _SECRET_KEY_NAMES:
                continue
            out[key] = _scrub(item)
        return out
    if isinstance(value, list):
        return [_scrub(item) for item in value]
    if isinstance(value, tuple):
        return tuple(_scrub(item) for item in value)
    if isinstance(value, str):
        return _scrub_text(value)
    return value


def _paths_block(root: str | os.PathLike[str] | None) -> dict[str, Any]:
    items = {
        "config": paths.config_dir(root),
        "state": paths.state_dir(root),
        "cache": paths.cache_dir(root),
        "runtime": paths.runtime_dir(root),
        "socket": paths.runtime_dir(root) / "agent.sock",
        "plugin": paths.root(root)
        / ".config"
        / "omarchy"
        / "plugins"
        / "io.github.blazeeers.omavpn",
        "agent_log": paths.state_dir(root) / "agent.log",
    }
    return {
        name: {"path": _short(path), "exists": path.exists()} for name, path in items.items()
    }


def _state_block(
    snapshot: dict[str, Any],
    raw: Any,
    error: str,
    missing: bool,
    moment: float,
) -> dict[str, Any]:
    if missing:
        status = "missing"
        age: float | None = None
        schema: Any = None
        rev: Any = None
        updated: Any = None
    else:
        schema = raw.get("schema") if isinstance(raw, dict) else None
        rev = raw.get("rev") if isinstance(raw, dict) else None
        updated = raw.get("updated") if isinstance(raw, dict) else None
        try:
            updated_num = float(updated)
        except (TypeError, ValueError):
            updated_num = 0.0
        age = round(max(0.0, moment - updated_num), 1) if updated_num > 0 else None
        if error:
            status = "corrupt"
        elif schema != STATE_SCHEMA:
            status = "stale_schema"
        elif age is None or age > STATE_STALE_AFTER:
            status = "stale"
        else:
            status = "fresh"
    default_keys = list(initial_state())
    missing_sections = [key for key in default_keys if not isinstance(raw, dict) or key not in raw]
    return {
        "status": status,
        "present": not missing,
        "schema": schema,
        "expected_schema": STATE_SCHEMA,
        "rev": rev,
        "updated": updated,
        "age_seconds": age,
        "error": error,
        "missing_sections": missing_sections,
        "snapshot": snapshot,
    }


def _diagnose_block(
    snapshot: dict[str, Any],
    settings: Mapping[str, Any],
    check_results: list[dict] | None,
) -> dict[str, Any]:
    result = diagnose.diagnose(snapshot, dict(settings), check_results)
    return {"level": result.get("level", "unknown"), "items": result.get("items", [])}


#: Шаблоны предложений. Все они уровня ``needs_confirmation``: агент обязан
#: спросить человека и показать impact до выполнения. ``forbidden`` сюда не
#: попадает по построению.
_SUGGESTION_SPECS: dict[str, dict[str, Any]] = {
    "restart_agent": {
        "command": "systemctl --user restart omavpn-agent.service",
        "why": "state.json не обновляется или юнит агента в состоянии failed",
        "impact": "связь панели с агентом прервётся на 1-3 с, state.json обновится после старта; VPN, zapret, tg-ws-proxy и сетевые маршруты не затрагиваются",
        "reversible": True,
    },
    "vpn.on": {
        "command": "omavpnctl action vpn.on",
        "why": "намерение — включённый VPN, но туннель не поднят",
        "impact": "поднимется VPN-туннель, трафик пойдёт через выбранный сервер; соединения вне VPN не меняются",
        "reversible": True,
    },
    "vpn.restart": {
        "command": "omavpnctl action vpn.restart",
        "why": "свежий health down при поднятом туннеле",
        "impact": "туннель и соединения через него прервутся на 5-20 с; локальная сеть, zapret и настройки не меняются",
        "reversible": True,
    },
    "panic.disable_all": {
        "command": "omavpnctl action panic.disable_all",
        "why": "туннель поднят, но проверки показывают сбой: нужен аварийный выход в интернет без обходов",
        "impact": "VPN, zapret, tg-ws-proxy и автостарт будут выключены; доступ к заблокированным сайтам пропадёт до ручного включения, настройки и профили сохранятся",
        "reversible": False,
    },
    "zapret.start": {
        "command": "omavpnctl action zapret.start",
        "why": "обход DPI настроен, но служба zapret не активна",
        "impact": "запустится обход DPI; на время старта возможен короткий провал YouTube/Discord",
        "reversible": True,
    },
    "refilter.update": {
        "command": "omavpnctl action refilter.update",
        "why": "Re:filter включён, но rule-set'ы не загружены",
        "impact": "скачаются rule-set'ы; во время обновления список заблокированных может быть неполным",
        "reversible": True,
    },
    "tgws.restart": {
        "command": "omavpnctl action tgws.restart",
        "why": "tg-ws-proxy установлен, но не запущен",
        "impact": "Telegram-соединения через tg-ws-proxy прервутся на 1-5 с",
        "reversible": True,
    },
    "route.set": {
        "command": "omavpnctl action route.set",
        "why": "аудит маршрутов нашёл домен, который не отвечает на текущем пути",
        "impact": "изменится путь только указанного домена; остальной трафик не меняется",
        "reversible": True,
    },
    "updates.update_all": {
        "command": "omavpnctl action updates.update_all",
        "why": "кэш проверки обновлений показывает устаревшие компоненты",
        "impact": "обновятся компоненты; службы кратко перезапустятся, VPN может прерваться; откат — вручную",
        "reversible": False,
    },
}

_DOMAIN_RE = re.compile(
    r"^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z]{2,63}$"
)
_ROUTE_PATHS = ("proxy", "direct", "auto")


def _suggestion(action: str, why: str, **overrides: Any) -> dict[str, Any] | None:
    """Собрать один пункт suggestions; неизвестное/запрещённое действие — ``None``."""
    spec = _SUGGESTION_SPECS.get(action)
    if spec is None:
        return None
    item = {
        "action": action,
        "command": overrides.pop("command", spec["command"]),
        "why": why,
        "impact": overrides.pop("impact", spec["impact"]),
        "needs_confirmation": True,
        "reversible": overrides.pop("reversible", spec["reversible"]),
    }
    if not item["impact"] or item["impact"] == "—":
        return None
    return item


def _build_suggestions(
    snapshot: dict[str, Any],
    diag: Mapping[str, Any],
    state_status: str,
    services: Mapping[str, Any],
    updates: Mapping[str, Any],
) -> list[dict[str, Any]]:
    """Предложения починки для человека. Ничего не выполняет.

    Список может быть пустым. Уровень каждого пункта — ``needs_confirmation``;
    действия уровня ``forbidden`` сюда не добавляются.
    """
    out: list[dict[str, Any]] = []
    seen: set[tuple[str, str]] = set()

    def add(action: str, why: str, **overrides: Any) -> None:
        item = _suggestion(action, why, **overrides)
        if item is None:
            return
        key = (item["action"], item["command"])
        if key in seen:
            return
        seen.add(key)
        out.append(item)

    vpn = snapshot.get("vpn") if isinstance(snapshot.get("vpn"), dict) else {}
    health = snapshot.get("health") if isinstance(snapshot.get("health"), dict) else {}
    tgws = snapshot.get("tgwsproxy") if isinstance(snapshot.get("tgwsproxy"), dict) else {}
    units = services.get("units") if isinstance(services.get("units"), dict) else {}
    agent = units.get(AGENT_UNIT) if isinstance(units.get(AGENT_UNIT), dict) else {}
    agent_active = str(agent.get("active", ""))

    items = diag.get("items") if isinstance(diag.get("items"), list) else []
    fixes: dict[str, str] = {}
    for item in items:
        if not isinstance(item, dict):
            continue
        action = str(item.get("fix_action") or "")
        if action and action not in fixes:
            fixes[action] = str(item.get("title") or item.get("id") or "диагноз")

    if state_status in ("stale", "corrupt") or agent_active == "failed":
        detail = f"state.json: {state_status}" if state_status in ("stale", "corrupt") else "агент: failed"
        add("restart_agent", detail)

    # Диагноз по пустому/битому state — это догадка о дефолтах, а не факт.
    # Предложения из него строим только по свежим или чуть устаревшим данным.
    state_usable = state_status in ("fresh", "stale")
    if state_usable:
        if "vpn.on" in fixes:
            add("vpn.on", fixes["vpn.on"])
        if "vpn.restart" in fixes:
            add("vpn.restart", fixes["vpn.restart"])
        if (
            str(health.get("level", "")) == "down"
            and not bool(health.get("stale", True))
            and str(vpn.get("state", "")) in ("on", "partial")
        ):
            add("panic.disable_all", "health down при поднятом туннеле")
        if "zapret.start" in fixes:
            add("zapret.start", fixes["zapret.start"])
        if "refilter.update" in fixes:
            add("refilter.update", fixes["refilter.update"])

        if bool(tgws.get("installed", False)) and not bool(tgws.get("running", False)):
            add("tgws.restart", "tg-ws-proxy установлен, но не запущен")

        audit = snapshot.get("route_audit") if isinstance(snapshot.get("route_audit"), dict) else {}
        probes = audit.get("probes") if isinstance(audit.get("probes"), list) else []
        for probe in probes:
            if len([row for row in out if row["action"] == "route.set"]) >= 3:
                break
            if not isinstance(probe, dict) or bool(probe.get("after", False)):
                continue
            domain = str(probe.get("domain", "")).strip().lower().rstrip(".")
            if not _DOMAIN_RE.match(domain):
                continue
            current = str(probe.get("path", "")).strip().lower()
            target = "proxy" if current != "proxy" else "direct"
            if target not in _ROUTE_PATHS:
                target = "proxy"
            params = json.dumps({"domain": domain, "path": target}, ensure_ascii=False)
            add(
                "route.set",
                f"домен {domain} не отвечает на текущем пути ({current or 'неизвестен'})",
                command=f"omavpnctl action route.set '{params}'",
                impact=f"только домен {domain} пойдёт через {target}; остальной трафик не меняется",
            )

    outdated = updates.get("outdated") if isinstance(updates.get("outdated"), list) else []
    if outdated:
        add("updates.update_all", f"устарели компоненты: {len(outdated)}")

    return out



def report_exit_code(report: Mapping[str, Any]) -> int:
    """``0`` — state.json свежий; ``2`` — отчёт есть, но состояние требует внимания."""
    state = report.get("state") if isinstance(report.get("state"), dict) else {}
    return 0 if state.get("status") == "fresh" else 2


def build_report(
    root: str | os.PathLike[str] | None = None,
    live: bool = False,
    collect: bool = True,
    *,
    runner: Runner | None = None,
    source: str | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Собрать read-only отчёт. ``live=True`` дополнительно запускает проверки.

    ``live`` — единственный режим, который ходит в сеть, и только через
    :func:`omavpn_core.checks.run` по списку ``settings.health_checks``.
    ``collect=False`` отключает службы, версии, сокет и хвост лога.
    """
    moment = time.time() if now is None else float(now)
    run = runner or _default_runner

    raw, state_error, state_missing = _read_json_ro(paths.state_path(root))
    if isinstance(raw, dict):
        snapshot = _merge_defaults(initial_state(), raw)
    else:
        snapshot = initial_state()

    settings_summary, normalized = _settings_summary(root)

    check_results: list[dict] | None = None
    checks_block: dict[str, Any] = {"ran": False, "results": []}
    if live:
        configured = normalized.get("health_checks") or []
        check_results = checks_mod.run(configured)
        checks_block = {
            "ran": True,
            "configured": len(configured),
            "results": check_results,
        }

    diag = _diagnose_block(snapshot, normalized, check_results)

    try:
        hist = history.summary(root=root, now=moment)
    except (OSError, ValueError):
        hist = {"error": "история не читается"}

    program_repo = str(__version__ or "")
    program_installed, installed_source = _installed_program_version(root)
    stale = bool(
        program_installed
        and program_repo
        and _version_tuple(program_installed) != _version_tuple(program_repo)
        and _version_tuple(program_repo) is not None
    )

    updates_raw, updates_error, _updates_missing = _read_json_ro(updater.cache_path(root))
    components = _installed_components(root, snapshot)
    update_block: dict[str, Any] = {
        "checked": 0,
        "outdated": [],
        "components": components,
        "error": updates_error,
    }
    if isinstance(updates_raw, dict):
        try:
            update_block["checked"] = float(updates_raw.get("checked", 0) or 0)
        except (TypeError, ValueError):
            update_block["checked"] = 0
        outdated = updates_raw.get("outdated")
        update_block["outdated"] = outdated if isinstance(outdated, list) else []
        if isinstance(updates_raw.get("components"), dict):
            update_block["latest"] = updates_raw["components"]

    state_block = _state_block(snapshot, raw, state_error, state_missing, moment)
    services_block = _services(run) if collect else {"available": False, "units": {}}
    suggestions = _build_suggestions(
        snapshot, diag, str(state_block["status"]), services_block, update_block
    )
    # Короткий статус шагов установки — чтобы агенту не бегать в два отчёта.
    # Импорт локальный: setup.py берёт отсюда read-only читатель JSON.
    from . import setup as setup_mod

    setup_block = setup_mod.summary(root, now=moment)

    report: dict[str, Any] = {
        "schema": REPORT_SCHEMA,
        "kind": "omavpn-support-report",
        "meta": {
            "generated_at": datetime.fromtimestamp(moment, tz=timezone.utc).isoformat(),
            "read_only": True,
            "live": bool(live),
            "collect": bool(collect),
            "source": source or detect_source(root),
            "root": _short(paths.root(root)),
            "contract": "docs/support/contract.json",
        },
        "program": {
            "name": "omavpn",
            "version_repo": program_repo,
            "version_installed": program_installed,
            "installed_source": installed_source,
            "installed_present": bool(program_installed),
            "stale": stale,
        },
        "paths": _paths_block(root),
        "state": state_block,
        "settings": settings_summary,
        "services": services_block,
        "socket": _socket_info(root) if collect else {"path": "", "exists": False},
        "versions": {
            "program_repo": program_repo,
            "program_installed": program_installed,
            "components": components,
            "stale": stale,
        },
        "updates": update_block,
        "history": hist,
        "diagnose": diag,
        "checks": checks_block,
        "log_tail": _log_tail(root) if collect else {"present": False, "lines": []},
        "suggestions": suggestions,
        "setup": setup_block,
        "permissions": {
            "secrets_read": False,
            "secret_configs_read": False,
            "network_used": bool(live),
        },
    }
    return _scrub(report)


def restart_agent(runner: Runner | None = None) -> dict[str, Any]:
    """Перезапустить только ``omavpn-agent.service`` одной командой.

    Ни VPN, ни zapret, ни tg-ws-proxy, ни настройки не затрагиваются.
    ``runner`` подменяется в тестах; по умолчанию — ``subprocess.run`` без shell.
    """
    run = runner or _default_runner
    argv = list(RESTART_ARGV)
    message = (
        "перезапускается только omavpn-agent.service; VPN, zapret и tg-ws-proxy "
        "не затрагиваются"
    )
    try:
        proc = run(argv, _RESTART_TIMEOUT)
    except (OSError, subprocess.SubprocessError) as exc:
        return {
            "ok": False,
            "command": " ".join(argv),
            "argv": argv,
            "returncode": None,
            "error": str(exc),
            "message": message,
        }
    stderr = str(getattr(proc, "stderr", "") or "")
    result = {
        "ok": getattr(proc, "returncode", 1) == 0,
        "command": " ".join(argv),
        "argv": argv,
        "returncode": getattr(proc, "returncode", 1),
        "message": message,
    }
    if stderr.strip():
        result["stderr"] = _scrub_text(stderr)[-500:]
    return result
