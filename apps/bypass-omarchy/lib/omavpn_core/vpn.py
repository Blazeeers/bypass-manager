"""VPN и серверы: обёртка ``bin/omavpn`` для агента (Ф2a).

Модуль — тонкий слой между API агента и уже отлаженным CLI. Никакой
собственной логики маршрутизации здесь нет: чтения вызывают пассивные
``--json``-команды, действия запускают ``bin/omavpn`` отдельным процессом.

Правила:

* **Чтения** (``profiles``, ``nodes``, ``probe``, ``best``) — только
  ``omavpn --json …``; результат нормализуется и не роняет вызывающего на
  неожиданном JSON.
* **Действия** (``on``/``off``/``restart``/``select``/``mode``/``strict``/
  ``update``) — отдельный процесс ``bin/omavpn``; в тестах ``run_omavpn``
  подменяется, реальный VPN тесты не трогают.
* **Подписка** (``subscription_get``/``subscription_set``) читается и
  пишется файлом ``paths.subscription_path()``: атомарно, 0600, URL
  проверяется до записи. Сам URL нельзя писать в логи и сообщения об ошибках.
* Путь к CLI — параметр ``path``, по умолчанию ``<repo>/bin/omavpn``, а не
  ``~/.local/bin``: агент из исходников должен работать с той копией, что
  лежит рядом.
"""

from __future__ import annotations

import json
import os
import subprocess
import urllib.parse
from pathlib import Path
from typing import Any

from . import jobs, paths, status as status_mod, store

__all__ = [
    "DEFAULT_TIMEOUT",
    "ACTION_TIMEOUT",
    "LONG_TIMEOUT",
    "SUB_SCHEMES",
    "default_omavpn_path",
    "run_omavpn",
    "status",
    "profiles",
    "nodes",
    "probe",
    "best",
    "on",
    "off",
    "restart",
    "select",
    "mode",
    "strict",
    "update",
    "subscription_get",
    "subscription_set",
    "valid_subscription_url",
    "probe_task",
    "best_task",
]

#: Таймаут пассивного JSON-чтения: сеть не нужна, но CLI читает подписку.
DEFAULT_TIMEOUT = 15.0
#: Таймаут действия (on/off/restart/select/mode/strict): spawn + ожидание порта.
ACTION_TIMEOUT = 120.0
#: Таймаут длинных задач: probe/best/update ходят в сеть и поднимают Xray.
LONG_TIMEOUT = 1800.0

#: Разрешённые схемы URL подписки.
SUB_SCHEMES = ("http", "https")

#: Файл подписки — секрет: права задаём сами, а не наследуем от umask.
_SECRET_MODE = 0o600


# --------------------------------------------------------------------------- #
# Запуск CLI
# --------------------------------------------------------------------------- #

def default_omavpn_path(repo_root: str | os.PathLike[str] | None = None) -> str:
    """Путь к CLI по умолчанию: ``<repo>/bin/omavpn``, не ``~/.local/bin``."""
    base = Path(repo_root) if repo_root is not None else Path(__file__).resolve().parents[2]
    return str(base / "bin" / "omavpn")


def run_omavpn(
    args: list[str],
    timeout: float = DEFAULT_TIMEOUT,
    *,
    path: str | os.PathLike[str] | None = None,
) -> tuple[int, str, str]:
    """Запустить ``bin/omavpn`` с аргументами. Никогда не бросает.

    Возвращает ``(rc, stdout, stderr)``. Отсутствие файла и таймаут — тоже
    результат (rc=127 / rc=124), а не исключение: вызывающий решает, как
    показать сбой.
    """
    command = [str(path) if path is not None else default_omavpn_path()]
    command.extend(str(item) for item in args)
    try:
        proc = subprocess.run(
            command,
            capture_output=True,
            text=True,
            timeout=max(0.1, float(timeout)),
        )
    except subprocess.TimeoutExpired:
        return 124, "", f"таймаут {timeout:g} с: {Path(command[0]).name}"
    except (OSError, subprocess.SubprocessError, ValueError) as exc:
        return 127, "", f"{type(exc).__name__}: {exc}"
    return proc.returncode, proc.stdout or "", proc.stderr or ""


def _parse_json(text: str) -> dict | None:
    """Достать JSON-объект из вывода: весь вывод или последняя строка."""
    body = (text or "").strip()
    if not body:
        return None
    candidates = [body]
    last_line = body.splitlines()[-1].strip()
    if last_line and last_line != body:
        candidates.append(last_line)
    for candidate in candidates:
        try:
            data = json.loads(candidate)
        except (ValueError, TypeError):
            continue
        if isinstance(data, dict):
            return data
    return None


def _call_json(
    args: list[str],
    timeout: float,
    *,
    path: str | os.PathLike[str] | None = None,
) -> tuple[dict | None, str]:
    """Вызов CLI с JSON-ответом. ``(None, причина)`` — без исключений."""
    rc, stdout, stderr = run_omavpn(args, timeout=timeout, path=path)
    data = _parse_json(stdout)
    if data is not None:
        return data, ""
    if not (stdout or "").strip():
        reason = "пустой вывод"
    else:
        reason = "вывод не JSON-объект"
    tail = (stderr or "").strip().splitlines()
    if tail:
        reason += f": {tail[0][:200]}"
    if rc != 0:
        reason += f" (rc={rc})"
    return None, reason


# --------------------------------------------------------------------------- #
# Терпимый разбор полей
# --------------------------------------------------------------------------- #

def _dict(value: Any) -> dict:
    return value if isinstance(value, dict) else {}


def _list(value: Any) -> list:
    return value if isinstance(value, list) else []


def _int(value: Any, default: int = 0) -> int:
    if isinstance(value, bool):
        return default
    try:
        return int(value)
    except (TypeError, ValueError):
        return default


def _num(value: Any) -> float | None:
    """Число или ``None``: пустая задержка важна как «нет данных»."""
    if isinstance(value, bool) or value is None:
        return None
    try:
        number = float(value)
    except (TypeError, ValueError):
        return None
    return number if number >= 0 else None


def _str(value: Any) -> str:
    return "" if value is None else str(value)


def _ok(data: dict, fallback_error: str = "") -> tuple[bool, str]:
    ok = bool(data.get("ok", False))
    error = _str(data.get("error", "")) or ("" if ok else fallback_error)
    return ok, error


# --------------------------------------------------------------------------- #
# Пассивные чтения
# --------------------------------------------------------------------------- #

def status(
    *,
    root: str | os.PathLike[str] | None = None,
    scripts: dict[str, Any] | None = None,
    timeout: float = DEFAULT_TIMEOUT,
) -> dict[str, Any]:
    """VPN-секция статуса — через :func:`status.collect_state`, без копипаста.

    Здесь намеренно нет своего разбора ``omavpn status``: статус уже собирает
    Ф1, и второй парсер разошёлся бы с первым. ``ok`` — «удалось прочитать»,
    а не «VPN включён»: выключенный VPN не ошибка чтения.
    """
    collected = status_mod.collect_state(
        {}, root=root, scripts=scripts, timeout=timeout
    )
    section = _dict(collected.get("vpn"))
    result: dict[str, Any] = dict(section)
    degraded = [str(item) for item in _list(collected.get("degraded"))]
    result["ok"] = "vpn_cli" not in degraded
    if degraded:
        result["degraded"] = degraded
        result["error"] = "источник vpn_cli недоступен"
    return result


def _profile_item(item: dict, position: int) -> dict:
    out: dict[str, Any] = {
        "index": _int(item.get("index"), position),
        "name": _str(item.get("name")),
    }
    servers = item.get("servers", item.get("node_count"))
    if servers is not None:
        out["servers"] = _int(servers)
    return out


def _node_item(item: dict, position: int) -> dict:
    """Строка сервера: ``name`` — то, что CLI зовёт ``tag``."""
    out: dict[str, Any] = {
        "index": _int(item.get("index"), position),
        "name": _str(item.get("tag", item.get("name"))),
    }
    detail = _str(item.get("detail", ""))
    if detail:
        out["detail"] = detail
    if "dead" in item:
        out["alive"] = not bool(item.get("dead"))
    delay = _num(item.get("delay", item.get("med")))
    if delay is not None:
        out["delay"] = delay
    return out


def _best_item(raw: Any, profile_index: Any = None) -> dict:
    """Лучшая пара в единой форме; пустой словарь, если её нет."""
    if not isinstance(raw, dict):
        return {}
    best: dict[str, Any] = {
        "profile_index": _int(raw.get("profile_index", profile_index), -1),
        "node_index": _int(raw.get("node_index", raw.get("index")), -1),
    }
    name = _str(raw.get("tag", raw.get("name")))
    if name:
        best["name"] = name
    delay = _num(raw.get("delay", raw.get("med")))
    if delay is not None:
        best["delay"] = delay
    return best


def _progress_fields(data: dict) -> dict:
    done = data.get("nodes_done")
    total = data.get("nodes_total")
    if done is None or total is None:
        return {}
    done_int, total_int = _int(done), _int(total)
    if total_int <= 0:
        return {}
    return {
        "done": done_int,
        "total": total_int,
        "progress": round(min(1.0, max(0.0, done_int / total_int)), 4),
    }


def profiles(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = DEFAULT_TIMEOUT,
) -> dict[str, Any]:
    """Список регионов (профилей) подписки: ``omavpn --json profiles``."""
    data, error = _call_json(["--json", "profiles"], timeout, path=path)
    if data is None:
        return {"ok": False, "profiles": [], "error": error}
    items = [
        _profile_item(item, position)
        for position, item in enumerate(_list(data.get("profiles")))
        if isinstance(item, dict)
    ]
    ok, reason = _ok(data, "omavpn profiles вернул ok=false")
    result: dict[str, Any] = {"ok": ok, "profiles": items}
    if reason:
        result["error"] = reason
    return result


def nodes(
    profile_index: int | None = None,
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = DEFAULT_TIMEOUT,
) -> dict[str, Any]:
    """Серверы профиля: ``omavpn --json nodes [--profile-index N]``.

    Без ``profile_index`` — серверы текущего профиля; с индексом CLI отдаёт
    серверы указанного профиля (индекс не меняет настройки).
    """
    args = ["--json", "nodes"]
    if profile_index is not None:
        args.extend(["--profile-index", str(_int(profile_index))])
    data, error = _call_json(args, timeout, path=path)
    if data is None:
        return {"ok": False, "nodes": [], "error": error}
    items = [
        _node_item(item, position)
        for position, item in enumerate(_list(data.get("nodes")))
        if isinstance(item, dict)
    ]
    ok, reason = _ok(data, "omavpn nodes вернул ok=false")
    result: dict[str, Any] = {"ok": ok, "nodes": items}
    if profile_index is not None:
        result["profile_index"] = _int(profile_index)
    if reason:
        result["error"] = reason
    return result


def probe(
    profile_index: int | None = None,
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = LONG_TIMEOUT,
) -> dict[str, Any]:
    """Проба серверов профиля: ``omavpn --json probe`` (действие, сеть)."""
    args = ["--json", "probe"]
    if profile_index is not None:
        args.extend(["--profile", str(_int(profile_index))])
    data, error = _call_json(args, timeout, path=path)
    if data is None:
        return {"ok": False, "nodes": [], "best": {}, "error": error}
    items = [
        _node_item(item, position)
        for position, item in enumerate(_list(data.get("results")))
        if isinstance(item, dict)
    ]
    ok, reason = _ok(data, "omavpn probe вернул ok=false")
    result: dict[str, Any] = {
        "ok": ok,
        "nodes": items,
        "best": _best_item(data.get("best"), data.get("profile")),
    }
    if profile_index is not None:
        result["profile_index"] = _int(profile_index)
    result.update(_progress_fields(data))
    if reason:
        result["error"] = reason
    return result


def best(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = LONG_TIMEOUT,
) -> dict[str, Any]:
    """Подбор лучшей пары регион+сервер: ``omavpn --json best`` (действие)."""
    data, error = _call_json(["--json", "best"], timeout, path=path)
    if data is None:
        return {"ok": False, "nodes": [], "best": {}, "error": error}
    items = [
        _node_item(item, position)
        for position, item in enumerate(_list(data.get("results")))
        if isinstance(item, dict)
    ]
    ok, reason = _ok(data, "omavpn best вернул ok=false")
    result: dict[str, Any] = {
        "ok": ok,
        "nodes": items,
        "best": _best_item(data.get("best")),
        "applied": bool(data.get("applied", False)),
    }
    result.update(_progress_fields(data))
    if not result["best"] and ok:
        # CLI пишет ok=true и пустой best, если ни одна нода не ответила.
        result["ok"] = False
        ok = False
        reason = reason or "лучшая нода не найдена"
    if reason:
        result["error"] = reason
    return result


# --------------------------------------------------------------------------- #
# Действия (в тестах run_omavpn подменяется)
# --------------------------------------------------------------------------- #

def _action(
    args: list[str],
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """Выполнить действие и вернуть разобранный ответ CLI."""
    data, error = _call_json(args, timeout, path=path)
    if data is None:
        return {"ok": False, "error": error}
    ok, reason = _ok(data, "omavpn вернул ok=false")
    result: dict[str, Any] = dict(data)
    result["ok"] = ok
    if reason:
        result["error"] = reason
    return result


def on(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
    expect_session: str | None = None,
    expect_profile: int | None = None,
    expect_node: int | None = None,
    expect_mode: str | None = None,
) -> dict[str, Any]:
    """Поднять VPN: ``omavpn --json on``.

    ``expect_*`` — условный старт для локального восстановления. Проверку
    делает сам CLI под ``ctrl.lock``: если сессия уже off/заменена или
    профиль/нода/режим изменились, старт отменяется без выбора другого #0.
    """
    args = ["--json", "on"]
    if expect_session is not None:
        args.extend(["--expect-session", str(expect_session)])
    if expect_profile is not None:
        args.extend(["--expect-profile", str(int(expect_profile))])
    if expect_node is not None:
        args.extend(["--expect-node", str(int(expect_node))])
    if expect_mode is not None:
        args.extend(["--expect-mode", str(expect_mode)])
    return _action(args, path=path, timeout=timeout)


def off(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """Остановить VPN: ``omavpn --json off``."""
    return _action(["--json", "off"], path=path, timeout=timeout)


def restart(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """Перезапустить VPN: ``omavpn --json restart``."""
    return _action(["--json", "restart"], path=path, timeout=timeout)


def select(
    profile_index: int | None = None,
    node_index: int | None = None,
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """Выбрать регион и/или сервер.

    В CLI это две команды: ``profile N`` (сбрасывает сервер в «авто») и
    ``node M``. Порядок важен — сначала профиль, потом сервер, иначе сервер
    проверялся бы в старом профиле.
    """
    if profile_index is None and node_index is None:
        return {"ok": False, "error": "нужен profile_index и/или node_index"}
    calls: list[list[str]] = []
    if profile_index is not None:
        profile = _int(profile_index, -1)
        if profile < 0:
            return {"ok": False, "error": "profile_index должен быть >= 0"}
        calls.append(["--json", "profile", str(profile)])
    if node_index is not None:
        node = _int(node_index, -2)
        if node < -1:
            return {"ok": False, "error": "node_index должен быть >= -1"}
        calls.append(["--json", "node", str(node)])

    merged: dict[str, Any] = {"ok": True}
    for args in calls:
        data, error = _call_json(args, timeout, path=path)
        if data is None:
            return {"ok": False, "error": error, "failed_step": args[1]}
        ok, reason = _ok(data, f"omavpn {args[1]} вернул ok=false")
        merged.update(data)
        if not ok:
            merged["ok"] = False
            merged["failed_step"] = args[1]
            if reason:
                merged["error"] = reason
            return merged
    merged["ok"] = True
    if profile_index is not None:
        merged["profile_index"] = _int(profile_index)
    if node_index is not None:
        merged["node_index"] = _int(node_index)
    return merged


def mode(
    value: str,
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """Режим туннеля: ``omavpn --json mode tun|proxy``."""
    text = _str(value).strip().lower()
    if text not in ("tun", "proxy"):
        return {"ok": False, "error": "режим должен быть tun или proxy"}
    return _action(["--json", "mode", text], path=path, timeout=timeout)


def _coerce_bool(value: Any) -> bool | None:
    """bool/число/строка → True/False; мусор → None (не угадываем)."""
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        text = value.strip().lower()
        if text in ("1", "true", "yes", "on", "да"):
            return True
        if text in ("0", "false", "no", "off", "нет"):
            return False
    return None


def strict(
    value: Any,
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = ACTION_TIMEOUT,
) -> dict[str, Any]:
    """strict_route: ``omavpn --json strict on|off``."""
    flag = _coerce_bool(value)
    if flag is None:
        return {"ok": False, "error": "strict должен быть true/false"}
    return _action(["--json", "strict", "on" if flag else "off"], path=path, timeout=timeout)


def update(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = LONG_TIMEOUT,
) -> dict[str, Any]:
    """Обновить подписку: ``omavpn --json update`` (действие, сеть)."""
    return _action(["--json", "update"], path=path, timeout=timeout)


# --------------------------------------------------------------------------- #
# Подписка (файл, не CLI)
# --------------------------------------------------------------------------- #

def valid_subscription_url(url: Any) -> str:
    """Проверить URL подписки до записи; бросить ``ValueError`` с причиной.

    Тот же набор правил, что у CLI: http(s), непустой хост, без пробелов.
    Мусор в этом файле ломает и ``update``, и автозапуск.
    """
    text = _str(url).strip()
    if not text:
        raise ValueError("пустой URL подписки")
    if any(ch.isspace() for ch in text):
        raise ValueError("в URL подписки пробел — проверь строку")
    try:
        parts = urllib.parse.urlsplit(text)
        host = parts.hostname
    except ValueError as exc:
        raise ValueError(f"URL подписки не разбирается: {exc}") from exc
    if parts.scheme not in SUB_SCHEMES:
        raise ValueError(
            "URL подписки должен начинаться с http:// или https:// "
            f"(сейчас: {parts.scheme or 'без схемы'})"
        )
    if not host:
        raise ValueError("в URL подписки нет хоста")
    return text


def subscription_get(*, root: str | os.PathLike[str] | None = None) -> dict[str, Any]:
    """Текущий URL подписки. Сам URL в логи не пишется, только возвращается."""
    env = os.environ.get("OMAVPN_SUB_URL", "").strip()
    file_path = paths.subscription_path(root)
    if env:
        return {"ok": True, "url": env, "file": str(file_path), "source": "env"}
    try:
        text = file_path.read_text(encoding="utf-8").strip()
    except FileNotFoundError:
        return {"ok": True, "url": "", "file": str(file_path), "source": ""}
    except UnicodeDecodeError as exc:
        # Битая кодировка — такая же порча, как нечитаемый файл: не роняем
        # экспорт настроек, а честно сообщаем, что подписки нет.
        return {
            "ok": False,
            "url": "",
            "file": str(file_path),
            "error": f"файл подписки не в UTF-8: {exc}",
        }
    except OSError as exc:
        return {"ok": False, "url": "", "file": str(file_path), "error": f"не читается: {exc}"}
    return {"ok": True, "url": text, "file": str(file_path), "source": "file" if text else ""}


def subscription_set(
    url: Any,
    *,
    root: str | os.PathLike[str] | None = None,
) -> dict[str, Any]:
    """Заменить URL подписки атомарно (0600). Плохой URL файл не трогает.

    В отличие от CLI здесь нет загрузки и перезапуска: файл меняется, а
    применить его — отдельное действие (``update``/``on``), которое делает
    агент. Если URL переопределён ``OMAVPN_SUB_URL``, менять файл бессмысленно.
    """
    if os.environ.get("OMAVPN_SUB_URL", "").strip():
        return {
            "ok": False,
            "error": "URL подписки переопределён переменной OMAVPN_SUB_URL — "
            "файл не меняю",
        }
    try:
        new_url = valid_subscription_url(url)
    except ValueError as exc:
        return {"ok": False, "error": str(exc)}
    file_path = paths.subscription_path(root)
    try:
        previous = file_path.read_text(encoding="utf-8").strip()
    except FileNotFoundError:
        previous = ""
    except UnicodeDecodeError:
        # Файл был испорчен (не UTF-8): валидный URL из файла переноса его
        # чинит, а не блокирует импорт. «changed» будет True, как и должно.
        previous = ""
    except OSError as exc:
        return {"ok": False, "error": f"не читается файл подписки: {exc}"}
    if new_url == previous:
        return {
            "ok": True,
            "url": new_url,
            "previous": previous,
            "changed": False,
            "file": str(file_path),
        }
    try:
        store.atomic_write(file_path, new_url + "\n", mode=_SECRET_MODE)
    except OSError as exc:
        return {"ok": False, "error": f"не удалось записать файл подписки: {exc}"}
    return {
        "ok": True,
        "url": new_url,
        "previous": previous,
        "changed": True,
        "file": str(file_path),
    }


# --------------------------------------------------------------------------- #
# Длинные задачи (JobManager)
# --------------------------------------------------------------------------- #

def _notice(bus: Any, kind: str, result: dict[str, Any]) -> None:
    """Тост о результате длинной задачи: только текст, без URL и ключей."""
    if bus is None:
        return
    if not result.get("ok"):
        text = f"{kind}: {result.get('error') or 'не удалось'}"
    else:
        chosen = result.get("best") or {}
        if chosen.get("node_index", -1) >= 0:
            text = (
                f"{kind}: профиль {chosen.get('profile_index')}, "
                f"сервер {chosen.get('node_index')}"
            )
            if chosen.get("name"):
                text += f" ({chosen['name']})"
        else:
            text = f"{kind}: готово"
    try:
        bus.emit({"type": "notice", "text": text})
    except Exception:  # шина не должна ронять задачу
        pass


def _progress_note(kind: str, result: dict[str, Any]) -> str:
    if not result.get("ok"):
        return str(result.get("error") or "сбой")[:160]
    if result.get("total"):
        return f"{kind}: {result.get('done', 0)} из {result.get('total')}"
    return f"{kind}: готово"


def probe_task(
    *,
    profile_index: int | None = None,
    path: str | os.PathLike[str] | None = None,
    timeout: float = LONG_TIMEOUT,
    bus: Any = None,
) -> dict[str, Any]:
    """Тело job ``vpn.probe``: синхронная проба + прогресс по числу серверов."""
    ctx = jobs.context()
    ctx.progress(0.01, "проба серверов…")
    result = probe(profile_index, path=path, timeout=timeout)
    if result.get("progress") is not None:
        ctx.progress(result["progress"], _progress_note("probe", result))
    _notice(bus, "проба", result)
    return result


def best_task(
    *,
    path: str | os.PathLike[str] | None = None,
    timeout: float = LONG_TIMEOUT,
    bus: Any = None,
) -> dict[str, Any]:
    """Тело job ``vpn.best``: подбор лучшей пары + прогресс по числу серверов."""
    ctx = jobs.context()
    ctx.progress(0.01, "подбор лучшей пары…")
    result = best(path=path, timeout=timeout)
    if result.get("progress") is not None:
        ctx.progress(result["progress"], _progress_note("best", result))
    _notice(bus, "подбор сервера", result)
    return result
