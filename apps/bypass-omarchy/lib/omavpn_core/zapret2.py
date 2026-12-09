"""Состояние установки zapret2: root-state и пользовательский кэш.

Читает два файла, которые пишут shell-часть (``zapret/zapret2-state.sh``,
``bin/omavpn-zapret2-install``, ``zapret/zapret2-migrate.sh``):

* ``/etc/omavpn/zapret2.install-state`` — системная фаза миграции
  (``key=value``, root:root 0644). Переживает перезагрузку и обновление пакета;
* ``~/.cache/omavpn/zapret2-install.json`` — попытки, отложенность, cooldown и
  сверка с upstream. Пишется от пользователя, доступна панели без root.

Модуль только читает: ни процессов, ни сети, ни записи. Битый или отсутствующий
файл — пустое состояние, а не исключение: панель не должна падать из-за
полузаписанного файла.

Пути:

* ``ZAPRET2_STATE_DIR`` (если задан) — каталог системного состояния, как в
  shell-части (тесты и нестандартная установка);
* в песочнице (``root=`` или ``OMAVPN_ROOT``) системный файл живёт под
  ``<root>/etc/omavpn`` — иначе тесты читали бы настоящий ``/etc``;
* иначе ``/etc/omavpn``;
* кэш — всегда :func:`omavpn_core.paths.cache_dir`, то есть XDG/песочница.
"""

from __future__ import annotations

import json
import os
from pathlib import Path
from typing import Any

from . import paths

__all__ = [
    "PHASES",
    "status",
    "describe",
    "state_path",
    "cache_path",
    "marker_path",
    "dir",
    "legacy_dir",
]

#: Допустимые фазы миграции — те же, что в ``zapret2-state.sh``.
PHASES: tuple[str, ...] = ("pending", "installed", "adopted", "migrated", "failed", "foreign")

#: Ключи системного файла состояния; лишние строки игнорируются.
STATE_KEYS = ("phase", "reason", "package", "version", "ts", "backup", "rollback")

#: Фазы, в которых zapret2 считается нашим и рабочим для панели.
ACTIVE_PHASES = ("installed", "adopted", "migrated")

_DEFAULT_STATE_DIR = "/etc/omavpn"

#: Каталоги установок по умолчанию — те же, что у ``zapret2-state.sh``.
_DEFAULT_DIR = "/opt/zapret2"
_DEFAULT_LEGACY_DIR = "/opt/zapret"

#: Понятные подсказки вместо машинных reason из shell-части.
_REASON_HINTS = {
    "no_helper": "нужен AUR-хелпер (paru/yay)",
    "needs-root-migration": "нужен root: запустите install.sh из терминала",
    "package-installed": "пакет установлен, миграция не завершена",
    "unmanaged-zapret2": "чужая установка: не управляется omavpn",
    "already-managed": "уже под управлением omavpn",
    "fresh-install-adopted": "свежая установка принята",
    "migrated-from-zapret1": "zapret1 переведён на zapret2",
    "manual-rollback": "выполнен ручной откат",
    "manual-rollback-failed": "ручной откат не удался",
}


def _sandboxed(root: str | os.PathLike[str] | None) -> bool:
    return root is not None or bool(os.environ.get("OMAVPN_ROOT", "").strip())


def state_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Путь системного файла состояния (без создания каталогов)."""
    override = os.environ.get("ZAPRET2_STATE_DIR", "").strip()
    if override:
        return Path(override).expanduser() / "zapret2.install-state"
    base = paths.root(root) / "etc" / "omavpn" if _sandboxed(root) else Path(_DEFAULT_STATE_DIR)
    return base / "zapret2.install-state"


def marker_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Marker нашего конфига zapret2 — сосед файла состояния."""
    return state_path(root).parent / "zapret2.managed"


def cache_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Пользовательский кэш попыток установки."""
    return paths.cache_dir(root) / "zapret2-install.json"


def _install_dir(
    env_name: str,
    default: str,
    sandbox_name: str,
    root: str | os.PathLike[str] | None,
) -> Path:
    """Каталог установки: override → песочница ``<root>/opt/...`` → реальный /opt."""
    override = os.environ.get(env_name, "").strip()
    if override:
        return Path(override).expanduser()
    if _sandboxed(root):
        return paths.root(root) / "opt" / sandbox_name
    return Path(default)


def dir(root: str | os.PathLike[str] | None = None) -> Path:
    """Каталог zapret2 (без проверки существования).

    ``ZAPRET2_DIR_OVERRIDE`` — тот же override, что у shell-части. В песочнице
    путь лежит под ``<root>/opt``, чтобы тесты и API не читали настоящий /opt.
    """
    return _install_dir("ZAPRET2_DIR_OVERRIDE", _DEFAULT_DIR, "zapret2", root)


def legacy_dir(root: str | os.PathLike[str] | None = None) -> Path:
    """Каталог legacy zapret1; ``ZAPRET_DIR_OVERRIDE`` — как в shell-части."""
    return _install_dir("ZAPRET_DIR_OVERRIDE", _DEFAULT_LEGACY_DIR, "zapret", root)


def _read_text(path: Path) -> str:
    try:
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def _read_state(path: Path) -> dict[str, str]:
    """Разбор ``key=value``; битые строки и неизвестные ключи — мимо."""
    state: dict[str, str] = {}
    for line in _read_text(path).splitlines():
        key, sep, value = line.partition("=")
        if not sep:
            continue
        key = key.strip()
        if key in STATE_KEYS:
            state[key] = value.strip()
    return state


def _read_cache(path: Path) -> dict[str, Any]:
    """JSON-кэш; не словарь/битый файл — пусто."""
    try:
        data = json.loads(_read_text(path) or "{}")
    except ValueError:
        return {}
    return data if isinstance(data, dict) else {}


def _short_version(value: str) -> str:
    """``1:1.0.8-1`` → ``1.0.8``: в панели нужна версия, не pkgver."""
    text = str(value or "").split(":", 1)[-1]
    return text.rsplit("-", 1)[0] if text.count("-") else text


def status(root: str | os.PathLike[str] | None = None) -> dict[str, Any]:
    """Снимок состояния zapret2. Никогда не бросает и ничего не пишет."""
    state_file = state_path(root)
    cache_file = cache_path(root)
    state = _read_state(state_file)
    cache = _read_cache(cache_file)
    phase = state.get("phase", "")
    if phase not in PHASES:
        # Неизвестная фаза — это «неизвестно», а не повод показывать мусор.
        phase = ""
    return {
        "phase": phase,
        "reason": state.get("reason", "") if phase else "",
        "package": state.get("package", ""),
        "version": state.get("version", ""),
        "backup": state.get("backup", ""),
        "rollback": state.get("rollback", ""),
        "deferred": bool(cache.get("deferred")),
        "needs_user": bool(cache.get("needs_user")),
        "upstream_version": str(cache.get("upstream_version") or ""),
        "upstream_status": str(cache.get("upstream_status") or ""),
        "state_path": str(state_file),
        "cache_path": str(cache_file),
    }


def _reason_hint(reason: str) -> str:
    if reason in _REASON_HINTS:
        return _REASON_HINTS[reason]
    for prefix in ("deferred-aur-", "no-terminal-aur-"):
        if reason.startswith(prefix):
            return "нужен пароль: установка через AUR-хелпер"
    for prefix in ("deferred-repo-", "no-terminal-repo-"):
        if reason.startswith(prefix):
            return "нужен пароль: установка пакета из репозитория"
    return reason


def describe(state: dict[str, Any] | None) -> str:
    """Короткая строка для панели и итога установки. Без эмодзи."""
    state = state if isinstance(state, dict) else {}
    phase = str(state.get("phase") or "")
    version = _short_version(str(state.get("version") or ""))
    with_version = f", {version}" if version else ""
    if phase == "adopted":
        return "zapret2: принят" + with_version
    if phase == "migrated":
        return "zapret2: zapret1 переведён на zapret2" + with_version
    if phase == "installed":
        return "zapret2: пакет установлен" + with_version + ", миграция не завершена"
    if phase == "pending":
        hint = _reason_hint(str(state.get("reason") or ""))
        return "zapret2: отложено" + (f" — {hint}" if hint else "")
    if phase == "failed":
        backup = str(state.get("backup") or "")
        text = "zapret2: провал"
        if str(state.get("rollback") or "") == "failed":
            text += ", откат не удался"
        return text + (f", бэкап {backup}" if backup else "")
    if phase == "foreign":
        return "zapret2: чужой, не управляется omavpn"
    if state.get("deferred") or state.get("needs_user"):
        return "zapret2: не установлен, установка отложена"
    return "zapret2: не установлен"
