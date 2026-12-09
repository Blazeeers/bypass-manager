"""Пути omavpn.

Единственная точка, где решается, куда писать конфиг, состояние, кэш и
рантайм-файлы. Все остальные модули пакета берут пути только отсюда — тогда
``OMAVPN_ROOT`` действительно изолирует запуск.

Правила:

* ``OMAVPN_ROOT`` задан (окружение или аргумент ``root=``) — *все* каталоги
  лежат внутри него, а XDG-переменные игнорируются. Иначе тест с
  ``XDG_CONFIG_HOME`` в окружении мог бы незаметно записать в рабочий конфиг.
* ``OMAVPN_ROOT`` не задан — используются XDG-переменные с обычными
  умолчаниями (``~/.config``, ``~/.local/state``, ``~/.cache``,
  ``$XDG_RUNTIME_DIR``).

Каталоги создаются с режимом 0700: в них лежит подписка и параметры серверов.
"""

from __future__ import annotations

import os
from pathlib import Path

__all__ = [
    "root",
    "config_dir",
    "state_dir",
    "cache_dir",
    "runtime_dir",
    "ensure_dir",
    "settings_path",
    "state_path",
    "history_path",
    "route_overrides_path",
    "subscription_path",
    "refilter_dir",
]

APP_DIR_NAME = "omavpn"
_DIR_MODE = 0o700


def _env_root() -> str:
    return os.environ.get("OMAVPN_ROOT", "").strip()


def root(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Корень песочницы: ``root=`` либо ``OMAVPN_ROOT``, иначе домашний каталог."""
    if root_dir is not None:
        return Path(root_dir).expanduser()
    env = _env_root()
    if env:
        return Path(env).expanduser()
    return Path(os.path.expanduser("~"))


def _is_sandbox(root_dir: str | os.PathLike[str] | None) -> bool:
    return root_dir is not None or bool(_env_root())


def _xdg_dir(
    env_name: str,
    home_suffix: Path,
    root_dir: str | os.PathLike[str] | None,
    sandbox_suffix: Path,
) -> Path:
    """XDG-каталог с суффиксом ``omavpn``; в песочнице — строго под ``root``."""
    if _is_sandbox(root_dir):
        return root(root_dir) / sandbox_suffix / APP_DIR_NAME
    value = os.environ.get(env_name, "").strip()
    base = Path(value).expanduser() if value else Path(os.path.expanduser("~")) / home_suffix
    return base / APP_DIR_NAME


def config_dir(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Каталог настроек: ``<root>/.config/omavpn`` или ``$XDG_CONFIG_HOME/omavpn``."""
    return _xdg_dir("XDG_CONFIG_HOME", Path(".config"), root_dir, Path(".config"))


def state_dir(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Каталог состояния: ``<root>/.local/state/omavpn``."""
    return _xdg_dir("XDG_STATE_HOME", Path(".local/state"), root_dir, Path(".local/state"))


def cache_dir(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Каталог кэшей: ``<root>/.cache/omavpn``."""
    return _xdg_dir("XDG_CACHE_HOME", Path(".cache"), root_dir, Path(".cache"))


def runtime_dir(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Рантайм-каталог (сокет агента).

    В песочнице — ``<root>/.run/omavpn``, чтобы тесты не создавали каталог в
    настоящем ``$XDG_RUNTIME_DIR``. Обычно —
    ``$XDG_RUNTIME_DIR/omavpn``, без него — ``<state>/run``.
    """
    if _is_sandbox(root_dir):
        return root(root_dir) / ".run" / APP_DIR_NAME
    value = os.environ.get("XDG_RUNTIME_DIR", "").strip()
    if value:
        return Path(value).expanduser() / APP_DIR_NAME
    return state_dir(root_dir) / "run"


def ensure_dir(path: str | os.PathLike[str]) -> Path:
    """Создаёт каталог с режимом 0700; существующий — по возможности чинит.

    ``chmod`` может не сработать на чужой ФС (например, sshfs) — это не повод
    падать: каталог уже создан, а права проверит тот, кому они важны.
    """
    target = Path(path)
    target.mkdir(parents=True, exist_ok=True)
    try:
        os.chmod(target, _DIR_MODE)
    except OSError:
        pass
    return target


def settings_path(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """``settings.json`` — только декларация намерения пользователя."""
    return config_dir(root_dir) / "settings.json"


def state_path(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """``state.json`` — единственный рантайм-источник, его пишет агент."""
    return state_dir(root_dir) / "state.json"


def history_path(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """``history.json`` — компактная летопись отчётов, отдельно от ``state.json``."""
    return state_dir(root_dir) / "history.json"


def route_overrides_path(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """``route_overrides.json`` — ручные оверрайды маршрутов доменов."""
    return config_dir(root_dir) / "route_overrides.json"


def subscription_path(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Файл с URL подписки. Секрет: читать только коду, который его использует."""
    return config_dir(root_dir) / "subscription"


def refilter_dir(root_dir: str | os.PathLike[str] | None = None) -> Path:
    """Каталог локальных rule-set'ов Re:filter (``*.srs``)."""
    return state_dir(root_dir) / "refilter"
