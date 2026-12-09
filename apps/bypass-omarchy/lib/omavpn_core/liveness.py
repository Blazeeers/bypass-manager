"""Дешёвая локальная доступность VPN и zapret (без процессов и сети).

Этот модуль отвечает на один вопрос: «живы ли локальные процессы, которые
должны работать, и что об этом говорит уже собранный снапшот». Он **ничего не
запускает и не меняет**: только читает pid-файлы, ``/proc/<pid>/cmdline`` и
``/sys/class/net``. Полный аудит (сеть, health, route audit) сюда не входит и
вызывается отдельно — с прежней частотой.

Зачем отдельный probe: тяжёлый ``status.collect_state`` запускает несколько
процессов (``bypass-status``, ``omavpn status``, ``systemctl``). Дёргать его
каждые 5 секунд расточительно, а быстрый контроль нужен именно на этой сетке.
Здесь стоимость — несколько чтений файлов, ни одного ``fork``/``exec``.

Правила:

* PID проверяется по ``/proc/<pid>/cmdline`` с тем же маркером, что у CLI
  (``xray``/``sing-box``): чужой процесс с переиспользованным PID не считается
  нашим.
* В режиме ``tun`` живым считается только полный набор: оба процесса и
  интерфейс. В ``proxy`` достаточно xray.
* «Мёртв» и «часть жива» — разные вердикты: частичный статус переходный и не
  даёт права на восстановление.
* Для zapret отдельного намерения пользователя нет, поэтому ``intent`` всегда
  ``unknown``, а ``action`` — ``None``: модуль не запускает zapret и не выдаёт
  предположение за факт. ``failed`` (авария) и ``inactive`` (возможно, ручное
  выключение/переход) различаются по уже собранному ``systemctl is-active``;
  тип юнита и MainPID не предполагаются.
* Время: ``mono`` — для расписания и длительностей, ``wall`` — только для
  человека и ``state.json``. Монотонные значения в снапшот не пишутся.
"""

from __future__ import annotations

import json
import os
import time
from contextlib import contextmanager
from pathlib import Path
from typing import Any, Iterator, Mapping

try:  # POSIX; без fcntl межпроцессная гарантия деградирует, но код работает
    import fcntl
except ImportError:  # pragma: no cover - Windows/нестандартная сборка
    fcntl = None

from . import paths

__all__ = [
    "PROBE_VERSION",
    "DEFAULT_FRESHNESS",
    "guard_lock_path",
    "guard_lock",
    "read_session",
    "probe",
    "changed",
]

#: Версия формы ответа: снапшот читают панель и тесты.
PROBE_VERSION = 1
#: Насколько старым может быть кэш zapret из ``state.json``, чтобы ему верить.
#: При статусе раз в 30 с это три пропущенных сбора подряд.
DEFAULT_FRESHNESS = 90.0

#: Маркеры командной строки — те же, что в ``bin/omavpn`` (``process_alive``).
_MARKERS = {"xray": "xray", "sing-box": "sing-box"}

#: Отдельный файл разрешённой сессии (пишет только CLI под ``ctrl.lock``).
SESSION_FILE = "liveness-session.json"


def read_session(root: str | os.PathLike[str] | None = None) -> dict[str, Any]:
    """Прочитать доказательство сессии. Нет файла/мусор — пустой словарь.

    Это не намерение пользователя и не кэш статуса: файл пишет сам CLI после
    успешного ``on`` и переводит в ``off`` при ``off``. Старые установки без
    файла трактуются как «сессии нет» — восстановление только наблюдает.
    """
    # CLI (`bin/omavpn`) жёстко пишет в ``$HOME/.local/state/omavpn`` и не
    # смотрит на ``XDG_STATE_HOME``. Чтобы не разойтись, в реальном режиме
    # читаем тот же путь; в песочнице — под ``root``.
    if root is not None or os.environ.get("OMAVPN_ROOT", "").strip():
        base = paths.state_dir(root)
    else:
        base = Path(os.path.expanduser("~")) / ".local" / "state" / "omavpn"
    try:
        text = (base / SESSION_FILE).read_text(encoding="utf-8")
        data = json.loads(text)
    except (OSError, ValueError, TypeError):
        return {}
    return data if isinstance(data, dict) else {}


def _read_text(path: Path) -> str:
    """Прочитать маленький файл; любая ошибка — пустая строка (не падаем)."""
    try:
        return path.read_text(encoding="utf-8", errors="replace")
    except OSError:
        return ""


def _pid_from(path: Path) -> tuple[int, bool]:
    """``(pid, файл_был)``. Нечисловое/пустое содержимое — pid 0."""
    text = _read_text(path).strip()
    if not text:
        return 0, path.exists()
    try:
        value = int(text.splitlines()[0].strip())
    except (ValueError, IndexError):
        return 0, True
    return (value if value > 0 else 0), True


def _pid_alive(pidfile: Path, marker: str, proc_root: Path) -> dict[str, Any]:
    """Жив ли процесс из pid-файла. Без ``kill``/``pgrep`` — только ``/proc``."""
    pid, existed = _pid_from(pidfile)
    result: dict[str, Any] = {"pid": pid, "file": existed, "alive": False}
    if pid <= 0:
        result["reason"] = "нет pid" if not existed else "pid не число"
        return result
    process = proc_root / str(pid)
    if not process.is_dir():
        result["reason"] = "процесса нет"
        return result
    try:
        cmdline = (process / "cmdline").read_bytes().decode("utf-8", "replace")
    except OSError:
        result["reason"] = "cmdline не читается"
        return result
    if marker not in cmdline:
        result["reason"] = "чужой процесс"
        return result
    result["alive"] = True
    return result


def _safe_iface(value: Any, default: str = "omavpn0") -> str:
    """Имя интерфейса из снапшота: без ``/`` и ``..``, иначе умолчание."""
    name = str(value or "").strip()
    if not name or len(name) > 32:
        return default
    allowed = set("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_.-")
    if any(ch not in allowed for ch in name) or name in (".", ".."):
        return default
    return name


def _mode(value: Any, fallback: Any) -> str:
    for candidate in (value, fallback):
        text = str(candidate or "").strip().lower()
        if text in ("tun", "proxy"):
            return text
    return "tun"


def probe(
    root: str | os.PathLike[str] | None = None,
    *,
    snapshot: Mapping[str, Any] | None = None,
    settings: Mapping[str, Any] | None = None,
    proc_root: str | os.PathLike[str] = "/proc",
    sys_net: str | os.PathLike[str] = "/sys/class/net",
    cached_age: float | None = None,
    freshness: float = DEFAULT_FRESHNESS,
    now_wall: float | None = None,
    now_mono: float | None = None,
) -> dict[str, Any]:
    """Снять локальную доступность. Ничего не запускает и не пишет.

    ``cached_age`` — сколько секунд прошло с последнего успешного тяжёлого
    сбора (его считает supervisor по монотонным часам). ``None`` означает «кэша
    нет»: zapret тогда ``unknown``, а не «мёртв».
    """
    snap = snapshot if isinstance(snapshot, Mapping) else {}
    cfg = settings if isinstance(settings, Mapping) else {}
    vpn_cached = snap.get("vpn") if isinstance(snap.get("vpn"), Mapping) else {}
    zapret_cached = snap.get("zapret") if isinstance(snap.get("zapret"), Mapping) else {}

    moment_wall = time.time() if now_wall is None else float(now_wall)
    moment_mono = time.monotonic() if now_mono is None else float(now_mono)
    proc = Path(proc_root)
    net = Path(sys_net)
    state_dir = paths.state_dir(root)

    xray = _pid_alive(state_dir / "xray.pid", _MARKERS["xray"], proc)
    sbox = _pid_alive(state_dir / "singbox.pid", _MARKERS["sing-box"], proc)
    mode = _mode(cfg.get("mode"), vpn_cached.get("mode"))
    iface = _safe_iface(vpn_cached.get("tun_iface"))
    tun_present = (net / iface).is_dir()
    session = read_session(root)
    session_on = session.get("state") == "on"
    installed = (
        bool(vpn_cached.get("installed")) or xray["alive"] or sbox["alive"] or session_on
    )
    was_running = bool(
        vpn_cached.get("state") in ("on", "partial")
        or vpn_cached.get("xray_alive")
        or vpn_cached.get("sbox_alive")
        or session_on
    )
    # Уверенная мёртвость требует следа: pid-файл был, но процесса нет. Если
    # снапшот говорит «включён», а pid-файлов нет вовсе — это не доказательство
    # падения (могли не создать файл, другой рантайм, ручная чистка). Честнее
    # unknown, чем ложный рестарт.
    had_pid_file = bool(xray["file"] or sbox["file"])

    if mode == "tun":
        alive = bool(xray["alive"] and sbox["alive"] and tun_present)
        any_alive = bool(xray["alive"] or sbox["alive"])
    else:
        alive = bool(xray["alive"])
        any_alive = bool(xray["alive"])

    confident = False
    if not installed and not any_alive and not was_running:
        vpn_state = "unknown"
        reason = "VPN не установлен или о нём нет данных"
    elif alive:
        vpn_state = "ok"
        reason = "процессы живы" if mode == "proxy" else "процессы и TUN живы"
        confident = True
    elif any_alive:
        vpn_state = "partial"
        if mode == "tun" and xray["alive"] and sbox["alive"] and not tun_present:
            reason = f"процессы живы, интерфейса {iface} нет"
        else:
            reason = "жива только часть процессов — переходный статус"
    elif was_running and installed and had_pid_file:
        vpn_state = "dead"
        reason = "процессы VPN отсутствуют, хотя он был включён"
        confident = True
    elif was_running and installed and not had_pid_file:
        vpn_state = "unknown"
        reason = "снапшот говорит «включён», но pid-файлов нет — не уверен"
    elif was_running and not installed:
        vpn_state = "unknown"
        reason = "VPN был включён по снапшоту, но бинарей нет — не уверен"
    else:
        vpn_state = "off"
        reason = "VPN выключен по снапшоту"

    # --- zapret: только готовый кэш снапшота -------------------------------
    z_installed = bool(zapret_cached.get("installed"))
    z_active = bool(zapret_cached.get("active"))
    z_failed = bool(zapret_cached.get("failed")) or (
        str(zapret_cached.get("service", "")) == "failed"
    )
    age_ok = cached_age is not None and 0 <= float(cached_age) <= float(freshness)
    if not z_installed:
        zapret_state = "unknown"
        zapret_reason = "zapret не установлен или о нём нет данных"
    elif not age_ok:
        zapret_state = "unknown"
        zapret_reason = "кэш статуса zapret устарел — нужен обычный сбор"
    elif z_failed:
        # ``systemctl is-active`` уже вернул ``failed``; это не ручное
        # выключение. Отдельного intent у zapret нет, поэтому только факт.
        zapret_state = "failed"
        zapret_reason = "служба zapret в состоянии failed (аварийный выход)"
    elif z_active:
        zapret_state = "ok"
        zapret_reason = "служба zapret активна (по кэшу снапшота)"
    else:
        # inactive/activating/deactivating: это может быть ручное выключение
        # или переход. Не называем аварией и не стартуем.
        zapret_state = "inactive"
        zapret_reason = "служба zapret неактивна (не failed) — возможно, выключена вручную"

    return {
        "version": PROBE_VERSION,
        "vpn": vpn_state,
        "vpn_reason": reason,
        "vpn_confident": confident,
        "vpn_mode": mode,
        "vpn_tun": bool(tun_present),
        "vpn_pids": {"xray": xray, "sing-box": sbox},
        "zapret": zapret_state,
        "zapret_reason": zapret_reason,
        # Отдельного намерения «держать zapret включённым» в настройках нет:
        # честно unknown и никакого старта из этого модуля.
        "zapret_intent": "unknown",
        "zapret_action": None,
        "session": session,
        "checked_wall": moment_wall,
        "checked_mono": moment_mono,
    }


def changed(previous: Any, current: Mapping[str, Any]) -> bool:
    """Изменилось ли наблюдаемое состояние (без ``checked_wall``/``mono``).

    Нужно, чтобы снапшот не рос ``rev`` на каждом тике из-за одного времени.
    """
    if not isinstance(previous, Mapping):
        return True
    keys = (
        "vpn",
        "vpn_reason",
        "vpn_confident",
        "vpn_mode",
        "vpn_tun",
        "zapret",
        "zapret_reason",
        "zapret_intent",
    )
    return any(previous.get(key) != current.get(key) for key in keys)


def guard_lock_path(root: str | os.PathLike[str] | None = None) -> Path:
    """Тот же файл, на котором держит ``flock`` существующий ``omavpn-guard``.

    Shell-скрипт жёстко использует ``$HOME/.local/state/omavpn-guard/guard.lock``
    и **не** смотрит на ``XDG_STATE_HOME``. Поэтому в реальном режиме путь
    строится от ``$HOME``, а не от ``paths.state_dir()``: иначе при нестандартном
    ``XDG_STATE_HOME`` агент и guard взяли бы разные файлы. В песочнице
    (``root=``/``OMAVPN_ROOT``) путь, как и всё остальное, лежит под ``root``.
    """
    if root is not None or os.environ.get("OMAVPN_ROOT", "").strip():
        return paths.root(root) / ".local" / "state" / "omavpn-guard" / "guard.lock"
    return (
        Path(os.path.expanduser("~"))
        / ".local"
        / "state"
        / "omavpn-guard"
        / "guard.lock"
    )


@contextmanager
def guard_lock(root: str | os.PathLike[str] | None = None) -> Iterator[bool]:
    """Неблокирующий эксклюзивный lock guard'а. ``False`` — занят.

    Никакого ожидания: если идёт обычный прогон, быстрый путь просто
    пропускает тик. Без ``fcntl`` считается, что лок взят (деградация
    документирована, а не спрятана).
    """
    if fcntl is None:  # pragma: no cover - Windows
        yield True
        return
    path = guard_lock_path(root)
    try:
        path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        try:
            os.chmod(path.parent, 0o700)
        except OSError:
            pass
        fd = os.open(path, os.O_RDWR | os.O_CREAT, 0o600)
    except OSError:
        yield False
        return
    acquired = False
    try:
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            acquired = True
        except OSError:
            acquired = False
        yield acquired
    finally:
        if acquired:
            try:
                fcntl.flock(fd, fcntl.LOCK_UN)
            except OSError:
                pass
        os.close(fd)
