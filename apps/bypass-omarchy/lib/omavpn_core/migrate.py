"""Миграция данных omavpn 3.x → схема 2 (``settings.json`` / ``state.json``).

Миграция читает старые файлы, но никогда их не удаляет. Новый ``state.json``
пишется только при реальном изменении содержимого, а существующий перед
записью копируется в ``state.json.bak-<ts>``. Повторный запуск на тех же
данных возвращает ``written=False`` и не двигает ``rev``.

Секреты не копируются и не печатаются: файл ``subscription`` проверяется
только на существование, его содержимое не читается.
"""

from __future__ import annotations

import json
import os
import time
from pathlib import Path
from typing import Any

from . import paths
from .config import normalize_settings
from .state import STATE_SCHEMA, _fill_missing, initial_state, merge_intent, save_state
from .store import backup_file, load_json, save_json

__all__ = ["migrate_legacy"]

_DIRECT_FILES = ("direct_domains.txt", "direct_cidrs.txt", "direct_processes.txt")


def _truthy(value: Any) -> bool:
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        return value.strip().lower() in {"1", "true", "yes", "on", "да"}
    return False


def _as_int(value: Any, default: int = 0) -> int:
    try:
        return int(value)
    except (TypeError, ValueError):
        return default


def _as_float(value: Any, default: float = 0.0) -> float:
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def _json_norm(value: Any) -> str:
    return json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":"))


def _state_body(state: dict) -> str:
    body = {key: value for key, value in state.items() if key not in ("rev", "updated")}
    return _json_norm(body)


def _count_entries(path: Path, notes: list[str]) -> int:
    """Строк-записей в direct-списке: без пустых и комментариев (в т.ч. в конце)."""
    try:
        text = path.read_text(encoding="utf-8")
    except FileNotFoundError:
        return 0
    except OSError as exc:
        notes.append(f"{path.name}: не читается ({exc}) — пропущен")
        return 0
    count = 0
    for line in text.splitlines():
        entry = line.split("#", 1)[0].strip()
        if entry:
            count += 1
    return count


def _norm_domain(value: Any) -> str:
    return str(value or "").strip().lower().rstrip(".")


def _route_overrides(raw: Any, notes: list[str]) -> list[dict]:
    """Старый ``route_overrides.json`` → список записей ``state.routes.overrides``."""
    if not isinstance(raw, dict):
        return []
    result: list[dict] = []
    for domain, value in raw.items():
        name = _norm_domain(domain)
        if not name:
            continue
        if isinstance(value, str):
            value = {"path": value}
        if not isinstance(value, dict):
            notes.append(f"route_overrides.json: запись {name} не объект — пропущена")
            continue
        path = str(value.get("path") or "").strip().lower()
        if path not in ("direct", "proxy"):
            notes.append(f"route_overrides.json: у {name} неизвестный путь {path!r} — пропущена")
            continue
        result.append(
            {
                "domain": name,
                "path": path,
                "reason": str(value.get("reason") or "").strip(),
                "since": _as_int(value.get("ts"), 0),
            }
        )
    result.sort(key=lambda item: item["domain"])
    return result


def _telegram_summary(probe: dict) -> dict:
    return {
        "probed": _truthy(probe.get("probed")),
        "direct_ok": _truthy(probe.get("direct_ok")),
        "net": str(probe.get("net") or ""),
        "ts": _as_float(probe.get("ts"), 0.0),
        "reason": str(probe.get("reason") or ""),
    }


def _refilter_info(root: Path, settings: dict, notes: list[str]) -> dict:
    directory = paths.refilter_dir(root)
    loaded = False
    updated = 0
    if directory.is_dir():
        for item in directory.glob("*.srs"):
            try:
                stat = item.stat()
            except OSError:
                continue
            if stat.st_size > 0:
                loaded = True
            updated = max(updated, int(stat.st_mtime))
    elif settings.get("blocked_list_enabled"):
        notes.append("refilter/: каталога нет — список Re:filter ещё не загружен")
    return {
        "enabled": bool(settings.get("blocked_list_enabled", True)),
        "loaded": loaded,
        "updated": updated,
    }


def _apply_legacy_state(
    state: dict,
    legacy: dict,
    settings: dict,
    notes: list[str],
) -> None:
    """Перенести поля ``state.json`` v1 в секции схемы 2."""
    vpn = state["vpn"]
    running = _truthy(legacy.get("running"))
    vpn["state"] = "on" if running else "off"
    mode = legacy.get("mode")
    vpn["mode"] = mode if mode in ("tun", "proxy") else settings["mode"]
    vpn["stack"] = settings["stack"]
    vpn["strict_route"] = bool(settings["strict_route"])
    if "profile_index" in legacy:
        vpn["profile_index"] = _as_int(legacy["profile_index"], settings["profile_index"])
    else:
        vpn["profile_index"] = settings["profile_index"]
    if "node_index" in legacy:
        vpn["node_index"] = _as_int(legacy["node_index"], settings["node_index"])
    else:
        vpn["node_index"] = settings["node_index"]
    vpn["started_at"] = _as_float(legacy.get("started_at"), 0.0)
    vpn["last_error"] = str(legacy.get("last_error") or "")
    state["ok"] = running

    last_heal = _as_float(legacy.get("last_heal"), 0.0)
    if last_heal > 0:
        actions = legacy.get("last_heal_actions")
        if isinstance(actions, list):
            actions_text = ", ".join(str(item) for item in actions if str(item).strip())
        else:
            actions_text = str(actions or "").strip()
        text = f"автолечение: {actions_text}" if actions_text else "автолечение"
        state["activity"].append({"ts": int(last_heal), "kind": "heal", "text": text})
        notes.append("state.json v1: last_heal перенесён в activity")

    notes.append(f"state.json v1 → v2: vpn.state={vpn['state']}, mode={vpn['mode']}")


def migrate_legacy(
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Перенести старые данные в схемы 2 и вернуть отчёт.

    Отчёт: ``written`` — было ли что записано, ``backups`` — пути копий,
    ``notes`` — что сделано и что не удалось прочитать. Ошибки разбора не
    бросают исключение, а попадают в ``notes``: миграция обязана доехать до
    конца даже с одним битым файлом.
    """
    root_path = paths.root(root)
    report: dict[str, Any] = {"written": False, "backups": [], "notes": []}
    backups: list[str] = report["backups"]
    notes: list[str] = report["notes"]

    # ---------------------------------------------------------------- settings
    settings_path = paths.settings_path(root)
    settings_loaded = load_json(settings_path, default=None)
    if settings_loaded.backup is not None:
        backups.append(str(settings_loaded.backup))
        notes.append(f"settings.json: {settings_loaded.error}")
    if settings_loaded.missing:
        notes.append("settings.json нет — создаю умолчания v2")
    elif not settings_loaded.ok:
        notes.append("settings.json: беру умолчания v2")
    elif not isinstance(settings_loaded.data, dict):
        notes.append("settings.json: ожидался объект — беру умолчания v2")

    settings = normalize_settings(
        settings_loaded.data if isinstance(settings_loaded.data, dict) else None
    )
    settings_changed = (
        settings_loaded.missing
        or not settings_loaded.ok
        or not isinstance(settings_loaded.data, dict)
        or _json_norm(settings_loaded.data) != _json_norm(settings)
    )
    settings_written = False
    if settings_changed:
        if not settings_loaded.missing and settings_loaded.ok:
            backup = backup_file(settings_path)
            backups.append(str(backup))
            notes.append(f"settings.json: копия {backup.name}")
        save_json(settings_path, settings)
        settings_written = True
        if not settings_loaded.missing and settings_loaded.ok:
            notes.append("settings.json: обновлён до схемы 2")

    # ---------------------------------------------------------------- state v1
    state_path = paths.state_path(root)
    state_loaded = load_json(state_path, default=None)
    if state_loaded.backup is not None:
        backups.append(str(state_loaded.backup))
        notes.append(f"state.json: {state_loaded.error}")
    if state_loaded.missing:
        notes.append("state.json нет — создаю пустой снапшот v2")
    elif not state_loaded.ok:
        notes.append("state.json: беру пустой снапшот v2")
    existing = state_loaded.data if isinstance(state_loaded.data, dict) else None
    is_v2 = bool(existing and existing.get("schema") == STATE_SCHEMA)
    legacy = existing if existing and not is_v2 else None
    existing_body = _state_body(existing) if is_v2 and existing is not None else ""
    if isinstance(state_loaded.data, dict) and not is_v2:
        notes.append("state.json: найдена схема v1 — переношу поля")
    elif state_loaded.ok and not state_loaded.missing and existing is None:
        notes.append("state.json: ожидался объект — беру пустой снапшот v2")

    # ------------------------------------------------------- config-файлы v1
    overrides_loaded = load_json(paths.route_overrides_path(root), default=None)
    if overrides_loaded.backup is not None:
        backups.append(str(overrides_loaded.backup))
        notes.append(f"route_overrides.json: {overrides_loaded.error}")
    overrides = _route_overrides(overrides_loaded.data, notes)
    if overrides:
        notes.append(f"route_overrides.json: перенесено записей — {len(overrides)}")

    direct_counts = {
        name: _count_entries(paths.config_dir(root) / name, notes) for name in _DIRECT_FILES
    }
    notes.append(
        "direct-списки: "
        + ", ".join(f"{name.split('.')[0]}={count}" for name, count in direct_counts.items())
    )

    if paths.subscription_path(root).exists():
        notes.append("subscription: файл на месте (не читается и не копируется)")
    else:
        notes.append("subscription: файла нет")

    # ------------------------------------------------------- кэши состояния v1
    telegram_loaded = load_json(paths.state_dir(root) / "telegram_probe.json", default=None)
    if telegram_loaded.backup is not None:
        backups.append(str(telegram_loaded.backup))
        notes.append(f"telegram_probe.json: {telegram_loaded.error}")
    telegram = (
        _telegram_summary(telegram_loaded.data)
        if isinstance(telegram_loaded.data, dict)
        else None
    )
    if telegram is not None:
        notes.append("telegram_probe.json: перенесён в tgwsproxy.telegram")

    youtube_loaded = load_json(paths.state_dir(root) / "youtube_media.json", default=None)
    if youtube_loaded.backup is not None:
        backups.append(str(youtube_loaded.backup))
        notes.append(f"youtube_media.json: {youtube_loaded.error}")
    if not youtube_loaded.missing:
        notes.append("youtube_media.json: кэш не переносится — пересоздастся пробой")

    # ------------------------------------------------------------- сборка v2
    desired = initial_state()
    merge_intent(desired, settings)
    desired["routes"]["overrides"] = overrides
    desired["routes"]["direct_count"] = direct_counts["direct_domains.txt"]
    desired["refilter"] = _refilter_info(root_path, settings, notes)
    if telegram is not None:
        desired["tgwsproxy"]["telegram"] = telegram
    if legacy is not None:
        _apply_legacy_state(desired, legacy, settings, notes)

    if is_v2 and existing is not None:
        target = existing
        # Новые секции добавим, живые данные агента оставим как есть.
        _fill_missing(target, desired)
        merge_intent(target, settings)
    else:
        target = desired

    needs_state_write = (
        state_loaded.missing
        or not state_loaded.ok
        or not is_v2
        or existing_body != _state_body(target)
    )
    state_written = False
    if needs_state_write:
        if not state_loaded.missing and state_loaded.ok:
            backup = backup_file(state_path)
            backups.append(str(backup))
            notes.append(f"state.json: копия {backup.name}")
        state_written = save_state(target, root)
        if state_written:
            notes.append(f"state.json: записан v2 (rev={target.get('rev')})")

    report["written"] = bool(settings_written or state_written)
    return report
