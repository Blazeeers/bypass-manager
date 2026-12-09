"""Пользовательские проверки доступности: свои https/tcp-цели (Ф6).

Пользователь добавляет до :data:`MAX_CHECKS` проверок в
``settings.health_checks[]``. Каждая — ``https`` (URL, ожидаемый код и/или
подстрока) либо ``tcp`` (``host:port``). Проверки не входят во встроенный
health агента: они запускаются по требованию и возвращают список результатов.

Сеть — только через инъектируемую функцию ``prober``: по умолчанию
``urllib``/``socket``, в тестах — фейк. Поэтому модуль можно проверять без
сети и без живого VPN.

Схема проверки::

    {
      "id": "yt",                 # уникальный непустой
      "name": "YouTube",          # подпись для UI (по умолчанию = id)
      "kind": "https",            # https | tcp
      "target": "https://...",    # URL либо host:port
      "expect_status": 200,       # только https; null — любой 2xx/3xx
      "expect_substring": "ok",   # только https; null — не проверять
      "route": "auto",            # auto | proxy | direct
      "important": false,         # важная: влияет на итоговый level
      "timeout": 5.0,             # секунды, 0.2..30
      "order": 0,                 # порядок показа; меньше — выше
      "show": true                # показывать в списке
    }
"""

from __future__ import annotations

import socket
from typing import Any, Callable
from urllib.parse import urlsplit

__all__ = [
    "MAX_CHECKS",
    "KINDS",
    "ROUTES",
    "DEFAULT_TIMEOUT",
    "CheckError",
    "validate_check",
    "normalize_check",
    "normalize_checks",
    "sorted_checks",
    "run",
    "level",
    "probe_https",
    "probe_tcp",
]

MAX_CHECKS = 10
KINDS = ("https", "tcp")
ROUTES = ("auto", "proxy", "direct")
DEFAULT_TIMEOUT = 5.0
MAX_TIMEOUT = 30.0
MIN_TIMEOUT = 0.2
#: Сколько тела ответа читаем для поиска подстроки: больше не нужно, а память
#: и время на больших страницах экономим.
_MAX_BODY = 64 * 1024
#: HTTP-прокси Xray (тот же, что в ``state.vpn.http_port``).
_PROXY_URL = "http://127.0.0.1:10809"


class CheckError(ValueError):
    """Проверка не прошла валидацию; настройки при этом не тронуты."""


# ---- валидация -------------------------------------------------------------


def _text(value: Any, default: str = "") -> str:
    if not isinstance(value, str):
        return default
    return value.strip()


def _is_bool(value: Any) -> bool:
    return isinstance(value, bool)


def _coerce_bool(value: Any, default: bool) -> bool:
    if isinstance(value, bool):
        return value
    if value is None:
        return default
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        text = value.strip().lower()
        if text in ("1", "true", "yes", "on", "да"):
            return True
        if text in ("0", "false", "no", "off", "нет"):
            return False
    return default


def _coerce_int(value: Any, default: int | None) -> int | None:
    if value is None or value == "":
        return default
    if isinstance(value, bool):
        raise CheckError("числовое поле получило true/false")
    try:
        return int(value)
    except (TypeError, ValueError):
        raise CheckError(f"{value!r}: ожидалось целое число") from None


def _coerce_timeout(value: Any) -> float:
    if value is None or value == "":
        return DEFAULT_TIMEOUT
    if isinstance(value, bool):
        raise CheckError("timeout должен быть числом")
    try:
        timeout = float(value)
    except (TypeError, ValueError):
        raise CheckError(f"timeout={value!r}: ожидалось число") from None
    if not MIN_TIMEOUT <= timeout <= MAX_TIMEOUT:
        raise CheckError(f"timeout={timeout}: допустимо {MIN_TIMEOUT}..{MAX_TIMEOUT}")
    return timeout


def _validate_target(kind: str, target: str) -> None:
    if not target or any(ch.isspace() for ch in target):
        raise CheckError("target не должен быть пустым или содержать пробелы")
    if kind == "https":
        parts = urlsplit(target)
        if parts.scheme not in ("http", "https") or not parts.netloc:
            raise CheckError("https-проверке нужен URL http(s)://host/...")
        return
    # tcp: host:port; порт отделяем справа — IPv6 в таком виде не поддерживаем.
    host, sep, port_text = target.rpartition(":")
    if not sep or not host:
        raise CheckError("tcp-проверке нужен target host:port")
    try:
        port = int(port_text)
    except ValueError:
        raise CheckError(f"tcp-порт {port_text!r}: ожидалось число") from None
    if not 1 <= port <= 65535:
        raise CheckError(f"tcp-порт {port}: допустимо 1..65535")


def validate_check(raw: Any, index: int = 0) -> dict:
    """Строгая проверка одной проверки; возвращает нормализованную копию."""
    if not isinstance(raw, dict):
        raise CheckError("проверка должна быть объектом")
    check_id = _text(raw.get("id"))
    if not check_id:
        raise CheckError("у проверки нужен непустой id")
    if len(check_id) > 64:
        raise CheckError("id длиннее 64 символов")
    kind = _text(raw.get("kind")).lower()
    if kind not in KINDS:
        raise CheckError(f"kind={raw.get('kind')!r}: нужно одно из {KINDS}")
    target = _text(raw.get("target"))
    _validate_target(kind, target)

    expect_status = _coerce_int(raw.get("expect_status"), None)
    if expect_status is not None and not 100 <= expect_status <= 599:
        raise CheckError(f"expect_status={expect_status}: допустимо 100..599")
    expect_substring = _text(raw.get("expect_substring")) or None
    if expect_substring is not None and len(expect_substring) > 200:
        raise CheckError("expect_substring длиннее 200 символов")

    route = _text(raw.get("route")).lower() or "auto"
    if route not in ROUTES:
        raise CheckError(f"route={raw.get('route')!r}: нужно одно из {ROUTES}")

    order_raw = _coerce_int(raw.get("order"), None)
    order = index if order_raw is None else order_raw
    if order < 0:
        raise CheckError("order должен быть >= 0")

    name = _text(raw.get("name")) or check_id
    return {
        "id": check_id,
        "name": name[:80],
        "kind": kind,
        "target": target,
        "expect_status": expect_status,
        "expect_substring": expect_substring,
        "route": route,
        "important": _coerce_bool(raw.get("important"), False),
        "timeout": _coerce_timeout(raw.get("timeout")),
        "order": order,
        "show": _coerce_bool(raw.get("show"), True),
    }


def normalize_check(raw: Any, index: int = 0) -> dict | None:
    """Терпимая нормализация: мусор — ``None`` (чтение настроек не падает)."""
    try:
        return validate_check(raw, index)
    except CheckError:
        return None


def sorted_checks(checks: list[dict]) -> list[dict]:
    """Стабильная сортировка по ``order`` (порядок в файле — второй ключ)."""
    return sorted(checks, key=lambda item: int(item.get("order", 0)))


def normalize_checks(raw: Any) -> list[dict]:
    """Список из настроек: валидные проверки, дедуп по id, лимит, сортировка."""
    if not isinstance(raw, list):
        return []
    out: list[dict] = []
    seen: set[str] = set()
    for item in raw:
        row = normalize_check(item, len(out))
        if row is None or row["id"] in seen:
            continue
        seen.add(row["id"])
        out.append(row)
        if len(out) >= MAX_CHECKS:
            break
    return sorted_checks(out)


def validate_checks(checks: Any) -> list[dict]:
    """Строгая проверка полного списка: тип, лимит, уникальность id."""
    if not isinstance(checks, list):
        raise CheckError("health_checks должно быть списком")
    if len(checks) > MAX_CHECKS:
        raise CheckError(f"проверок больше {MAX_CHECKS}")
    out: list[dict] = []
    seen: set[str] = set()
    for index, item in enumerate(checks):
        row = validate_check(item, index)
        if row["id"] in seen:
            raise CheckError(f"id проверки повторяется: {row['id']!r}")
        seen.add(row["id"])
        out.append(row)
    return sorted_checks(out)


# ---- сеть (по умолчанию; в тестах подменяется) -----------------------------


def _opener(route: str):
    """urllib-opener по маршруту проверки (proxy/direct/auto)."""
    import urllib.request

    if route == "proxy":
        return urllib.request.build_opener(
            urllib.request.ProxyHandler({"http": _PROXY_URL, "https": _PROXY_URL})
        )
    if route == "direct":
        return urllib.request.build_opener(urllib.request.ProxyHandler({}))
    return urllib.request.build_opener()


def probe_https(target: str, *, timeout: float = DEFAULT_TIMEOUT,
                route: str = "auto") -> dict:
    """GET-проба URL. Ошибка сети — ``error``, HTTP-ответ — ``status``/``body``."""
    import time
    import urllib.error

    started = time.monotonic()
    try:
        with _opener(route).open(target, timeout=timeout) as response:
            status = int(response.getcode() or 0)
            body = response.read(_MAX_BODY).decode("utf-8", errors="replace")
    except urllib.error.HTTPError as exc:
        # 4xx/5xx — это ответ, а не сбой сети: подстрому проверять можно.
        status = int(exc.code)
        try:
            body = exc.read(_MAX_BODY).decode("utf-8", errors="replace")
        except Exception:  # noqa: BLE001
            body = ""
    except Exception as exc:  # noqa: BLE001
        return {
            "status": None,
            "body": "",
            "error": f"{type(exc).__name__}: {exc}"[:160],
            "ms": int((time.monotonic() - started) * 1000),
        }
    return {
        "status": status,
        "body": body,
        "error": "",
        "ms": int((time.monotonic() - started) * 1000),
    }


def probe_tcp(target: str, *, timeout: float = DEFAULT_TIMEOUT,
              route: str = "auto") -> dict:
    """TCP-connect до ``host:port``.

    ``route="proxy"`` идёт через локальный HTTP-прокси (``CONNECT host:port``),
    то есть тем же путём, что и HTTPS-проба: проверка «через VPN» действительно
    проверяет туннель. ``auto``/``direct`` подключаются напрямую.
    """
    import time
    from urllib.parse import urlsplit

    started = time.monotonic()
    host, _, port_text = target.rpartition(":")
    try:
        port = int(port_text)
        if route == "proxy":
            proxy = urlsplit(_PROXY_URL)
            conn = socket.create_connection(
                (proxy.hostname or "127.0.0.1", proxy.port or 80), timeout=timeout
            )
            try:
                conn.sendall(
                    f"CONNECT {host}:{port} HTTP/1.1\r\n"
                    f"Host: {host}:{port}\r\n\r\n".encode("ascii", "replace")
                )
                head = b""
                while b"\r\n\r\n" not in head and len(head) < 8192:
                    chunk = conn.recv(1024)
                    if not chunk:
                        break
                    head += chunk
                status = head.split(b"\r\n", 1)[0].decode("latin-1", "replace")
                if " 200" not in status:
                    raise OSError(f"прокси ответил: {status[:80]}")
            finally:
                conn.close()
        else:
            with socket.create_connection((host, port), timeout=timeout):
                pass
    except Exception as exc:  # noqa: BLE001
        return {
            "status": None,
            "body": "",
            "error": f"{type(exc).__name__}: {exc}"[:160],
            "ms": int((time.monotonic() - started) * 1000),
        }
    return {
        "status": None,
        "body": "",
        "error": "",
        "ms": int((time.monotonic() - started) * 1000),
    }


def _dispatch(kind: str, target: str, timeout: float, route: str) -> dict:
    if kind == "tcp":
        return probe_tcp(target, timeout=timeout, route=route)
    return probe_https(target, timeout=timeout, route=route)


Prober = Callable[..., dict]


# ---- запуск ----------------------------------------------------------------


def _judge(check: dict, result: dict) -> tuple[str, str]:
    error = _text(result.get("error"))
    if error:
        return "bad", error
    status = result.get("status")
    if check["kind"] == "tcp":
        return "ok", "TCP открыт"

    expected = check.get("expect_status")
    try:
        code = int(status) if status is not None else 0
    except (TypeError, ValueError):
        code = 0
    if expected is not None:
        if code != int(expected):
            return "bad", f"HTTP {code or '—'}, ждали {int(expected)}"
    elif not 200 <= code < 400:
        return "warn", f"HTTP {code or '—'}"

    needle = check.get("expect_substring")
    if needle and needle not in str(result.get("body") or ""):
        return "bad", f"нет подстроки «{needle[:60]}»"
    return "ok", f"HTTP {code or '—'}"


def run(
    checks: Any,
    prober: Prober | None = None,
    *,
    now: float | None = None,
) -> list[dict]:
    """Выполнить проверки и вернуть результаты ``{id, state, detail, ms}``.

    ``prober(kind, target, timeout=..., route=...)`` возвращает словарь
    ``{status, body, error, ms}``. Без своей функции используется сетевой
    :func:`_dispatch`; тесты передают фейк и в сеть не ходят.

    Некорректная запись в списке не роняет остальные: она даёт
    ``state="unknown"`` с короткой причиной.
    """
    del now  # время пока не участвует: ms считает сам prober
    if not isinstance(checks, list):
        return []
    probe = prober or _dispatch
    results: list[dict] = []
    for index, raw in enumerate(checks[:MAX_CHECKS]):
        row = normalize_check(raw, index)
        if row is None:
            results.append(
                {
                    "id": _text(raw.get("id")) if isinstance(raw, dict) else "",
                    "state": "unknown",
                    "detail": "некорректная проверка",
                    "ms": 0,
                }
            )
            continue
        try:
            result = probe(
                row["kind"],
                row["target"],
                timeout=row["timeout"],
                route=row["route"],
            )
        except Exception as exc:  # noqa: BLE001
            results.append(
                {
                    "id": row["id"],
                    "state": "unknown",
                    "detail": f"проба упала: {type(exc).__name__}"[:120],
                    "ms": 0,
                }
            )
            continue
        if not isinstance(result, dict):
            results.append(
                {
                    "id": row["id"],
                    "state": "unknown",
                    "detail": "проба вернула не объект",
                    "ms": 0,
                }
            )
            continue
        state, detail = _judge(row, result)
        try:
            ms = int(result.get("ms", 0))
        except (TypeError, ValueError):
            ms = 0
        results.append(
            {
                "id": row["id"],
                "state": state,
                "detail": detail,
                "ms": max(0, ms),
            }
        )
    return results


def level(results: Any, checks: Any = None) -> str:
    """Итог по проверкам: ``ok``/``degraded``.

    Провал любой проверки — ``degraded``; важная проверка (``important``)
    отличается только severity в диагнозе, а не уровнем: список может быть
    пустым, и тогда итог остаётся за встроенным health.
    """
    del checks
    states = {
        _text(item.get("state"))
        for item in (results or [])
        if isinstance(item, dict)
    }
    if states & {"bad", "warn", "unknown"}:
        return "degraded"
    return "ok"
