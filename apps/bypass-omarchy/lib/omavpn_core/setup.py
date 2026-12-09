"""План установки и первичной настройки bypass-omarchy для ИИ-агента.

Модуль отвечает на один вопрос: «что уже сделано и какой шаг следующий?» —
и ничего не выполняет. Он читает только ``settings.json`` и ``state.json``,
проверяет наличие файлов (библиотека, бинари, сокет, плагин, подписка, кэш
подписок) и инструментов в ``PATH``.

Правила:

* файл подписки и кэш серверов (``sub.json``) только проверяются на
  существование — содержимое не читается, URL в план не попадает;
* сеть не используется, ``subprocess`` не вызывается: план остаётся
  read-only и работает без запущенного агента;
* каждый шаг, который что-то меняет, помечен ``needs_confirmation`` — агент
  обязан спросить человека и показать ``impact``/``reversible`` до запуска;
  шаги ``human_only`` (подписка) агент не выполняет даже с согласия.

Шаги и их метаданные продублированы в ``docs/support/contract.json``
(секция ``setup``); тест сверяет оба источника.
"""

from __future__ import annotations

import os
import shutil
import stat as stat_mod
import time
from datetime import datetime, timezone
from pathlib import Path
from typing import Any

from . import config, paths, presets
from .state import STATE_SCHEMA
from .support import STATE_STALE_AFTER, _read_json_ro

__all__ = [
    "PLUGIN_ID",
    "SETUP_STEPS",
    "STEP_SPECS",
    "LEVELS",
    "PLAN_SCHEMA",
    "collect",
    "plan",
    "summary",
]

PLAN_SCHEMA = 1
PLUGIN_ID = "io.github.blazeeers.omavpn"
AGENT_UNIT = "omavpn-agent.service"
_SUB_CACHE = "sub.json"

#: Порядок шагов. Дорабатывать план можно только вместе с контрактом.
SETUP_STEPS: tuple[str, ...] = (
    "preflight",
    "install",
    "agent",
    "subscription",
    "scenario",
    "profile",
    "vpn",
    "internet",
    "discord",
)

#: Метаданные шагов. ``command`` — что именно запускать; ``verification`` —
#: поле отчёта ``omavpnctl report``, которое подтверждает успех; ``on_failure``
#: — следующий шаг при сбое; ``human_if`` — когда агент останавливается и зовёт
#: человека. ``status`` и ``note`` добавляются по текущему состоянию.
STEP_SPECS: dict[str, dict[str, Any]] = {
    "preflight": {
        "title": "Проверить систему",
        "reason": "без python3, curl, jq, user-systemd и Omarchy установка и панель не заработают",
        "command": (
            'command -v python3 curl jq && systemctl --user is-system-running '
            '&& test -d "$HOME/.config/omarchy"'
        ),
        "needs_confirmation": False,
        "level": "read_only",
        "ask": "",
        "impact": "ничего не меняет: только чтение версий и путей",
        "reversible": "не применимо — действий нет",
        "prerequisites": [],
        "verification": "report.setup.steps[id=preflight].status == 'done'",
        "on_failure": (
            "нет jq/curl — попроси человека поставить пакеты; "
            "systemctl --user не отвечает — нет user-сессии systemd, зови человека"
        ),
        "human_if": "systemd --user отвечает ошибкой или Omarchy установлен не через Hyprland",
    },
    "install": {
        "title": "Установить bypass-omarchy",
        "reason": "без библиотеки и бинарей нет ни агента, ни панели; установщик сам просит sudo один раз — root-owned бинари, setcap, хуки и polkit",
        "command": "./install.sh",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "ask": (
            "Установить bypass-omarchy из этого репозитория? Установщик попросит "
            "пароль sudo один раз: скопирует omavpn и sing-box в "
            "/usr/local/libexec/omavpn (root-owned), поставит setcap на root-owned "
            "sing-box, два системных хука и polkit-правило; файлы появятся в ~/.local "
            "и ~/.config/omarchy/plugins. Ядро Xray ставится только в "
            "~/.local/share/omavpn/bin (вместе с geosite.dat и geoip.dat), legacy "
            "root-копия /usr/local/libexec/omavpn/xray при этом удаляется."
        ),
        "impact": (
            "копируются lib, CLI, агент, юниты и панель; Xray и его гео-базы живут в "
            "~/.local/share/omavpn/bin; включаются таймеры; root нужен только для "
            "root-owned CLI и sing-box, setcap, хуков NetworkManager/sleep и "
            "polkit-правила"
        ),
        "reversible": "uninstall.sh из того же репозитория (удаляет установленное)",
        "prerequisites": ["preflight"],
        "verification": (
            "report.program.installed_present == true и report.paths.plugin.exists == true"
        ),
        "on_failure": (
            "установщик вернул 1 — смотри его вывод (AGENT_FAIL/PANEL_FAIL); "
            "агент не поднялся — шаг agent; нет прав root — предложи человеку "
            "только ./install.sh --plugin-only (панель без VPN), это не рабочий VPN"
        ),
        "human_if": "нет root и человек не готов его дать, либо установщик падает на скачивании",
    },
    "agent": {
        "title": "Запустить агент и проверить сокет",
        "reason": "панель и omavpnctl читают состояние только через агент; без сокета отчёт не покажет свежий state",
        "command": "systemctl --user enable --now omavpn-agent.service",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "ask": "Запустить omavpn-agent.service и включить автозапуск? VPN от этого не поднимется.",
        "impact": "агент начнёт писать state.json и держать unix-сокет; VPN останется как был",
        "reversible": "systemctl --user disable --now omavpn-agent.service",
        "prerequisites": ["install"],
        "verification": (
            "report.socket.exists == true и report.socket.is_socket == true "
            "и report.services.units['omavpn-agent.service'].active == 'active'"
        ),
        "on_failure": (
            "systemctl --user status omavpn-agent.service и "
            "journalctl --user -u omavpn-agent.service -n 50 --no-pager; "
            "юнит failed — omavpnctl restart-agent (после «да»)"
        ),
        "human_if": "юнит failed после перезапуска или в логе traceback",
    },
    "subscription": {
        "title": "Задать подписку (делает человек)",
        "reason": "без URL подписки нет серверов и профилей; ссылка — секрет, агент её не читает и не печатает",
        "command": "omavpn subscription set '<URL>'",
        "needs_confirmation": True,
        "level": "human_only",
        "ask": (
            "Есть ссылка подписки от провайдера? Вставьте её сами в команду — "
            "агенту её знать не нужно. Без подписки VPN не поднять."
        ),
        "impact": "в ~/.config/omavpn/subscription появится URL (файл 0600); серверы ещё не скачаны",
        "reversible": "заменить URL другой подпиской; удаление файла — только человек",
        "prerequisites": ["agent"],
        "verification": (
            "report.setup.steps[id=subscription].status == 'done' "
            "(файл существует; URL в отчёт не попадает)"
        ),
        "on_failure": (
            "omavpn update вернул ошибку — проверь сеть и срок действия подписки "
            "у человека; файл есть, но профилей нет — шаг profile"
        ),
        "human_if": "ссылки нет или провайдер её отозвал — дальше идти нельзя",
    },
    "scenario": {
        "title": "Выбрать сценарий",
        "reason": "«Просто работает» и «Максимум» по-разному ведут трафик; без выбора остаются умолчания, которые человек не подтверждал",
        "command": "omavpnctl action preset.apply '{\"id\":\"just\"}'",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "command_alt": "omavpnctl action preset.apply '{\"id\":\"max\"}'",
        "ask": (
            "Какой сценарий? «Просто работает» (just): обычный трафик напрямую, "
            "проблемное — через обход DPI, VPN как запасной путь. "
            "«Максимум» (max): весь трафик через VPN, Discord через VPN, kill switch."
        ),
        "impact": (
            "меняются только routing_mode/youtube_via_vpn/blocked_list_enabled/"
            "discord_via/strict_route в settings.json; профили и подписка не трогаются"
        ),
        "reversible": "повторный preset.apply с другим id или ручная правка настроек",
        "prerequisites": ["install"],
        "verification": "report.setup.steps[id=scenario].status == 'done'",
        "on_failure": (
            "агент не отвечает — шаг agent; id не из just/max — команда вернёт ошибку, "
            "переспроси человека"
        ),
        "human_if": "человек не может выбрать между сценариями — объясни разницу и остановись",
    },
    "profile": {
        "title": "Загрузить подписку и выбрать профиль/страну",
        "reason": "без кэша подписки нет ни одного профиля; выбор региона задаёт сервер, через который пойдёт трафик",
        "command": "omavpn update && omavpn profiles",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "command_alt": "omavpnctl action vpn.select '{\"profile_index\":0}'",
        "ask": (
            "Скачать подписку и показать профили? Это запрос к серверу провайдера. "
            "Затем выбери страну/регион из списка (по умолчанию первый)."
        ),
        "impact": (
            "кэш подписки в ~/.cache/omavpn/sub.json обновится; выбранный профиль "
            "применится при следующем включении VPN"
        ),
        "reversible": "выбрать другой profile_index или оставить авто (первый)",
        "prerequisites": ["subscription"],
        "verification": "report.setup.steps[id=profile].status == 'done'",
        "on_failure": (
            "omavpn update падает — проверь сеть/URL (шаг subscription); "
            "профилей нет — подписка пустая, зови человека"
        ),
        "human_if": "провайдер отдаёт пустой список профилей или все серверы недоступны",
    },
    "vpn": {
        "title": "Включить VPN",
        "reason": "это и есть рабочий VPN; до включения туннеля проверять интернет и Discord бессмысленно",
        "command": "omavpnctl action vpn.on",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "ask": (
            "Включить VPN? Трафик пойдёт через выбранный сервер; текущие "
            "соединения через туннель перезапустятся."
        ),
        "impact": "поднимется туннель (TUN) на выбранном профиле; маршруты изменятся согласно сценарию",
        "reversible": "omavpnctl action vpn.off",
        "prerequisites": ["profile"],
        "verification": "report.state.snapshot.vpn.state == 'on' и report.state.status == 'fresh'",
        "on_failure": (
            "report.suggestions с vpn.restart — перезапуск после «да»; "
            "vpn.caps_ok == false или needs_privileges == true — права TUN, зови человека; "
            "last_error непустой — покажи человеку и остановись"
        ),
        "human_if": "caps_ok == false, needs_privileges == true или ошибка повторяется после перезапуска",
    },
    "internet": {
        "title": "Проверить интернет",
        "reason": "туннель может быть поднят, а выхода в сеть не быть; это первое, что ломается",
        "command": "omavpn check && omavpnctl report --output /tmp/omavpn-setup-report.json",
        "needs_confirmation": True,
        "level": "needs_confirmation",
        "ask": "Проверить внешний IP и свежесть health? Команда ходит в сеть, ничего не меняет.",
        "impact": "только сетевой запрос и чтение состояния",
        "reversible": "не применимо — действий нет",
        "prerequisites": ["vpn"],
        "verification": (
            "report.state.health.stale == false и report.state.health.level != 'down'"
        ),
        "on_failure": (
            "health down при vpn.state == on — vpn.restart после «да», затем повтори; "
            "не помогло — panic.disable_all только по отдельному согласию, потом зови человека"
        ),
        "human_if": "health down после перезапуска или паника уже применялась",
    },
    "discord": {
        "title": "Проверить Discord",
        "reason": "Discord — самая частая жалоба после установки; его путь зависит от сценария (zapret или VPN)",
        "command": "omavpnctl report --output /tmp/omavpn-setup-report.json",
        "needs_confirmation": False,
        "level": "read_only",
        "ask": "",
        "impact": "ничего не меняет: читает health агента (обновляется каждые 10 минут)",
        "reversible": "не применимо — действий нет",
        "prerequisites": ["internet"],
        "verification": "report.state.health.items[id=discord].state == 'ok'",
        "on_failure": (
            "discord bad при discord_via == 'zapret' — zapret.start/rescan после «да»; "
            "при discord_via == 'vpn' — vpn.restart; health устарел — подожди 10 минут "
            "или попроси человека обновить панель"
        ),
        "human_if": "Discord не работает после обхода и VPN, или zapret.failed == true",
    },
}

#: Уровни шагов: read-only можно всегда, changing — только после «да»,
#: human_only (подписка) агент не выполняет вовсе.
LEVELS = ("read_only", "needs_confirmation", "human_only")


def _is_socket(path: Path) -> bool:
    try:
        return stat_mod.S_ISSOCK(path.stat().st_mode)
    except OSError:
        return False


def _nonempty(path: Path) -> bool:
    """Файл существует и не пуст. Содержимое не читается (подписка!)."""
    try:
        return path.is_file() and path.stat().st_size > 0
    except OSError:
        return False


def _state_facts(root: str | os.PathLike[str] | None, now: float | None = None) -> dict[str, Any]:
    """Свежесть state.json и безопасные факты из него. Только чтение."""
    raw, error, missing = _read_json_ro(paths.state_path(root))
    if missing:
        return {"status": "missing", "vpn": "", "health": {}}
    if error or not isinstance(raw, dict):
        return {"status": "corrupt", "vpn": "", "health": {}}
    if raw.get("schema") != STATE_SCHEMA:
        return {"status": "stale_schema", "vpn": "", "health": {}}
    moment = time.time() if now is None else float(now)
    try:
        updated = float(raw.get("updated", 0) or 0)
    except (TypeError, ValueError):
        updated = 0.0
    age = max(0.0, moment - updated) if updated > 0 else None
    status = "fresh" if age is not None and age <= STATE_STALE_AFTER else "stale"
    vpn = raw.get("vpn") if isinstance(raw.get("vpn"), dict) else {}
    health = raw.get("health") if isinstance(raw.get("health"), dict) else {}
    return {
        "status": status,
        "age_seconds": None if age is None else round(age, 1),
        "vpn": str(vpn.get("state", "")),
        "health": health,
    }


def _health_item(health: dict[str, Any], item_id: str) -> str:
    items = health.get("items") if isinstance(health.get("items"), list) else []
    for item in items:
        if isinstance(item, dict) and str(item.get("id", "")) == item_id:
            return str(item.get("state", ""))
    return ""


def collect(
    root: str | os.PathLike[str] | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Факты о текущем состоянии установки. Без сети, подпроцессов и секретов."""
    base = paths.root(root)
    settings_raw, settings_error, settings_missing = _read_json_ro(paths.settings_path(root))
    settings = config.normalize_settings(settings_raw if isinstance(settings_raw, dict) else {})
    scenario = presets.active(settings)
    state = _state_facts(root, now=now)
    health = state.get("health") if isinstance(state.get("health"), dict) else {}
    health_fresh = state["status"] == "fresh" and not bool(health.get("stale", True))

    socket_path = paths.runtime_dir(root) / "agent.sock"
    lib_ok = (base / ".local" / "lib" / "omavpn_core" / "__init__.py").is_file()
    ctl_ok = (base / ".local" / "bin" / "omavpnctl").is_file()
    agent_bin = (base / ".local" / "bin" / "omavpn-agent").is_file()

    return {
        "root": base,
        "tools": {
            name: bool(shutil.which(name)) for name in ("python3", "curl", "jq")
        },
        "omarchy": (base / ".config" / "omarchy").is_dir(),
        "systemd_user": bool(os.environ.get("XDG_RUNTIME_DIR"))
        and (Path(os.environ["XDG_RUNTIME_DIR"]) / "systemd").is_dir(),
        "installed_lib": lib_ok,
        "installed_bins": ctl_ok and agent_bin,
        "plugin": (base / ".config" / "omarchy" / "plugins" / PLUGIN_ID).is_dir(),
        "socket": _is_socket(socket_path),
        "subscription": _nonempty(paths.subscription_path(root)),
        "profiles_cache": _nonempty(paths.cache_dir(root) / _SUB_CACHE),
        "settings_error": settings_error
        or ("" if isinstance(settings_raw, dict) or settings_missing else "ожидался объект JSON"),
        "scenario": str(scenario.get("id", "")),
        "scenario_active": bool(scenario.get("active", False)),
        "state": state,
        "health_fresh": health_fresh,
        "health_level": str(health.get("level", "unknown")),
        "discord_state": _health_item(health, "discord"),
    }


def _status_for(step_id: str, facts: dict[str, Any]) -> tuple[bool, str]:
    """``(done, note)`` — что известно о шаге по фактам, без догадок."""
    if step_id == "preflight":
        missing = [name for name, ok in facts["tools"].items() if not ok]
        notes = [f"нет: {', '.join(missing)}"] if missing else []
        if not facts["systemd_user"]:
            notes.append("нет user-сессии systemd (XDG_RUNTIME_DIR/systemd)")
        if not facts["omarchy"]:
            notes.append("нет ~/.config/omarchy")
        return (not notes, "; ".join(notes) or "python3/curl/jq, user-systemd и Omarchy на месте")
    if step_id == "install":
        notes = []
        if not facts["installed_lib"]:
            notes.append("нет ~/.local/lib/omavpn_core")
        if not facts["installed_bins"]:
            notes.append("нет ~/.local/bin/omavpnctl или omavpn-agent")
        note = "; ".join(notes) or "библиотека и бинари на месте"
        if not facts["plugin"]:
            note += "; панель не установлена"
        return (not notes, note)
    if step_id == "agent":
        return (facts["socket"], "сокет агента есть" if facts["socket"] else "сокета агента нет")
    if step_id == "subscription":
        return (
            facts["subscription"],
            "файл подписки существует (содержимое не читалось)"
            if facts["subscription"]
            else "файла подписки нет",
        )
    if step_id == "scenario":
        if facts["settings_error"]:
            return False, f"settings.json: {facts['settings_error']}"
        return (
            facts["scenario_active"],
            f"сценарий: {facts['scenario']}" if facts["scenario_active"] else "сценарий не выбран",
        )
    if step_id == "profile":
        return (
            facts["profiles_cache"],
            "кэш подписки есть, профили загружены"
            if facts["profiles_cache"]
            else "кэша подписки нет — нужен omavpn update",
        )
    if step_id == "vpn":
        if facts["state"]["status"] != "fresh":
            return False, f"state.json: {facts['state']['status']} — статус VPN не подтверждён"
        if facts["state"]["vpn"] == "on":
            return True, "state.json: vpn.state == on"
        return False, f"state.json: vpn.state == {facts['state']['vpn'] or '?'}"
    if step_id == "internet":
        if not facts["health_fresh"]:
            return False, "health устарел или отсутствует — нужен свежий замер"
        level = facts["health_level"]
        return (level in ("ok", "degraded"), f"health.level == {level}")
    if step_id == "discord":
        if not facts["health_fresh"]:
            return False, "health устарел — Discord не подтверждён"
        item = facts["discord_state"]
        return (item == "ok", f"health.items[discord].state == {item or 'нет пункта'}")
    raise KeyError(step_id)


def plan(
    root: str | os.PathLike[str] | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Упорядоченный план для текущего состояния. Ничего не выполняет."""
    facts = collect(root, now=now)
    steps: list[dict[str, Any]] = []
    next_step: str | None = None
    for order, step_id in enumerate(SETUP_STEPS, start=1):
        spec = STEP_SPECS[step_id]
        done, note = _status_for(step_id, facts)
        step: dict[str, Any] = {
            "id": step_id,
            "order": order,
            "title": spec["title"],
            "status": "done" if done else "missing",
            "done": done,
            "note": note,
            "command": spec["command"],
            "needs_confirmation": spec["needs_confirmation"],
            "level": spec["level"],
            "reason": spec["reason"],
            "ask": spec.get("ask", ""),
            "impact": spec["impact"],
            "reversible": spec["reversible"],
            "prerequisites": list(spec["prerequisites"]),
            "verification": spec["verification"],
            "on_failure": spec["on_failure"],
            "human_if": spec["human_if"],
        }
        if spec.get("command_alt"):
            step["command_alt"] = spec["command_alt"]
        steps.append(step)
        if not done and next_step is None:
            next_step = step_id

    state = facts["state"]
    return {
        "schema": PLAN_SCHEMA,
        "kind": "omavpn-setup-plan",
        "generated_at": datetime.now(tz=timezone.utc).isoformat(),
        "read_only": True,
        "agent_required": False,
        "network": False,
        "root": _short_root(facts["root"]),
        "doc": "docs/support/setup.md",
        "contract": "docs/support/contract.json#setup",
        "state": {
            "status": state["status"],
            "vpn": state.get("vpn", "") or "unknown",
            "health": facts["health_level"],
        },
        "facts": {
            "tools": dict(facts["tools"]),
            "omarchy": facts["omarchy"],
            "systemd_user": facts["systemd_user"],
            "installed_lib": facts["installed_lib"],
            "installed_bins": facts["installed_bins"],
            "plugin": facts["plugin"],
            "agent_socket": facts["socket"],
            "subscription": facts["subscription"],
            "profiles_cached": facts["profiles_cache"],
            "scenario": facts["scenario"] if facts["scenario_active"] else "",
            "vpn_state": state.get("vpn", "") or "unknown",
        },
        "steps": steps,
        "next": next_step,
        "done": sum(1 for step in steps if step["done"]),
        "total": len(steps),
        "ready": next_step is None,
    }


def summary(
    root: str | os.PathLike[str] | None = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Короткий статус шагов для отчёта поддержки: без команд и секретов."""
    facts = collect(root, now=now)
    rows = []
    next_step: str | None = None
    for step_id in SETUP_STEPS:
        done, note = _status_for(step_id, facts)
        rows.append(
            {
                "id": step_id,
                "title": STEP_SPECS[step_id]["title"],
                "status": "done" if done else "missing",
                "note": note,
            }
        )
        if not done and next_step is None:
            next_step = step_id
    return {
        "schema": PLAN_SCHEMA,
        "doc": "docs/support/setup.md",
        "plan_command": "omavpnctl setup-plan",
        "ready": next_step is None,
        "next": next_step,
        "done": sum(1 for row in rows if row["status"] == "done"),
        "total": len(rows),
        "steps": rows,
    }


def _short_root(base: Path) -> str:
    home = os.path.expanduser("~")
    text = str(base)
    if home and text == home:
        return "~"
    if home and text.startswith(home + os.sep):
        return "~/" + text[len(home) + 1 :]
    return text
