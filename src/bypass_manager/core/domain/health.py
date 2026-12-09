"""Чистое ядро health-вердиктов (PLAN.md фаза 4, подшаг 4C, D-032).

База — чистые функции bypass-tray v2.0.3.1 (``health.py``/``config.py``):
агрегация вердикта, конструкторы пунктов, правила своей проверки, флаги
маршрута YouTube/Discord, нормализация ``health_items`` — копии без
переписывания (публичные имена без ``_``-префикса). Атом omarchy —
``liveness_changed`` (детект изменения наблюдаемого состояния).

Что НЕ перенесено и почему (фаза 5): per-service вердикт-машины
(``_check_youtube/_check_discord/_check_zapret/_check_tun/_check_vpn/
_check_tgws``/своя проверка) переплетены с живыми пробами (HTTP/TCP/
YouTube-video/TLS/``tun.status()``) — пробы через порты Net/Http/Process
(адаптеры фазы 5) + внедрение. Здесь — только чистая логика без I/O.

Расхождения сторон (D-032): tray health — дашборд сервисов (пункты,
вердикты, свои проверки); omarchy liveness — наблюдаемое состояние VPN/
zapret (процесс-основа, ``/proc``) с детектом изменения. Это разные
понятия «health»; ядро несёт чистое ядро каждого, слияние — фаза 5.
"""

from __future__ import annotations

import urllib.parse
from collections.abc import Mapping

from bypass_manager.core.domain.config import normalise_routing_mode

# ---------------------------------------------------------------- вердикты

def verdict(items: list[dict]) -> str:
    """Итог по пунктам: fail — есть bad, warn — есть warn, иначе ok.

    Пустой отчёт — ``warn``: «проверок не было» ничем не лучше найденной
    проблемы, а зелёный «ok» на пустых данных прямо врёт пользователю.
    """
    states = {str(item.get("state") or "")
              for item in (items or []) if isinstance(item, dict)}
    if not states:
        return "warn"
    if "bad" in states:
        return "fail"
    if "warn" in states:
        return "warn"
    return "ok"


def health_item(item_id: str, title: str, state: str, detail: str,
                ms: int = 0) -> dict:
    """Пункт дашборда: id/заголовок/состояние/подробности/время (копия tray)."""
    return {
        "id": item_id,
        "title": title,
        "state": state,
        "detail": detail,
        "ms": int(ms or 0),
    }


def why(result: dict) -> str:
    """Причина отказа пробы: ошибка или HTTP-код (копия tray ``_why``)."""
    if result.get("error"):
        return f"нет ответа ({result['error']})"
    return f"HTTP {result.get('status') or '?'}"


def custom_item_state(record: dict, ok: bool) -> str:
    """Состояние своей проверки: отказ — ``warn``, у критичной — ``bad``."""
    if ok:
        return "ok"
    return "bad" if str(record.get("level") or "") == "critical" else "warn"


def proxied_groups(cfg: dict, proxy: dict) -> tuple[bool, bool]:
    """Фактический маршрут YouTube и Discord: (YouTube?, Discord?) через VPN.

    Флаги берутся из статуса ядра (``youtube_proxy``/``discord_proxy``).
    Старая запись состояния знает только общий ``stream``: для Discord он
    означает резервный режим, а не включённый пользователем YouTube.
    """
    cfg = cfg or {}
    proxy = proxy or {}
    mode = str(proxy.get("routing_mode") or cfg.get("routing_mode") or "")
    if normalise_routing_mode(mode) == "all":
        return True, True
    stream = bool(proxy.get("stream"))
    fallback = stream and not bool(cfg.get("youtube_via_vpn"))
    youtube = (bool(proxy.get("youtube_proxy", stream))
               or bool(cfg.get("youtube_via_vpn")))
    discord = bool(proxy.get("discord_proxy", fallback))
    return youtube, discord


# ------------------------------------------------- нормализация health_items

#: Виды проверок сервисов. ``builtin`` — встроенная проба по имени ``probe``;
#: ``https``/``tcp`` — своя проверка адреса или порта.
HEALTH_KINDS = ("builtin", "https", "tcp")
#: Откуда ходить проверке: ``auto`` — напрямую, при отказе через прокси.
HEALTH_VIA = ("auto", "proxy", "direct")
HEALTH_LEVELS = ("critical", "minor")
#: Встроенные пробы, которые допустимы в поле ``probe``.
HEALTH_BUILTIN_PROBES = ("zapret", "youtube", "discord", "deepseek",
                         "telegram", "tgwsproxy", "vpn", "tun")
#: Встроенные проверки, отказ которых считается критичным.
HEALTH_CRITICAL_BUILTINS = ("zapret", "youtube", "discord", "deepseek", "vpn")
#: Предел своих проверок: больше — уже не дашборд, а мониторинг.
HEALTH_MAX_CUSTOM = 10
HEALTH_TIMEOUT_DEFAULT = 5.0
HEALTH_TIMEOUT_MIN = 1.0
HEALTH_TIMEOUT_MAX = 15.0


def default_health_items() -> list[dict]:
    """Встроенные проверки в порядке дашборда.

    Возвращает новые словари: ``DEFAULTS`` не должен делиться изменяемыми
    записями с конфигом, иначе правка настроек задним числом меняла бы
    умолчания.
    """
    def record(item_id: str, title: str, level: str) -> dict:
        return {
            "id": item_id,
            "title": title,
            "kind": "builtin",
            "probe": item_id,
            "target": "",
            "expect": {},
            "via": "auto",
            "level": level,
            "check": True,
            "show": True,
            "timeout": 5,
        }

    return [
        record("zapret", "zapret · обход DPI", "critical"),
        record("youtube", "YouTube", "critical"),
        record("discord", "Discord", "critical"),
        record("deepseek", "DeepSeek API", "critical"),
        record("telegram", "Telegram", "minor"),
        record("tgwsproxy", "tg-ws-proxy", "minor"),
        record("vpn", "VPN", "critical"),
    ]


def health_text(value, limit: int) -> str:
    text = str(value or "").strip()
    return text[:limit]


def health_bool(value, default: bool = True) -> bool:
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    return default


def health_timeout(value) -> int:
    try:
        seconds = float(value)
    except (TypeError, ValueError):
        seconds = HEALTH_TIMEOUT_DEFAULT
    seconds = min(HEALTH_TIMEOUT_MAX, max(HEALTH_TIMEOUT_MIN, seconds))
    return int(round(seconds))


def health_via(value) -> str:
    via = str(value or "").strip().lower()
    return via if via in HEALTH_VIA else "auto"


def health_level(item_id: str, value, kind: str) -> str:
    level = str(value or "").strip().lower()
    if level in HEALTH_LEVELS:
        return level
    if kind == "builtin":
        return "critical" if item_id in HEALTH_CRITICAL_BUILTINS else "minor"
    # Своя проверка по умолчанию второстепенная: один упавший сайт ещё не
    # повод красить весь обход в красный.
    return "minor"


def valid_https_target(target: str) -> bool:
    try:
        parts = urllib.parse.urlsplit(target)
    except ValueError:
        return False
    return parts.scheme in ("http", "https") and bool(parts.hostname)


def valid_tcp_target(target: str) -> bool:
    host, separator, port = target.rpartition(":")
    if not separator or not host:
        return False
    try:
        number = int(port)
    except ValueError:
        return False
    return 1 <= number <= 65535


def normalise_expect(value) -> dict:
    """Ожидание ответа: код (``any``/``2xx``/число) и подстрока тела."""
    expect = {"status": "any", "contains": ""}
    if not isinstance(value, dict):
        return expect
    status = value.get("status")
    if isinstance(status, bool):
        status = None
    elif isinstance(status, int):
        status = status if 100 <= status <= 599 else None
    elif isinstance(status, str):
        text = status.strip().lower()
        if text in ("any", "2xx"):
            status = text
        elif text.isdigit() and 100 <= int(text) <= 599:
            status = int(text)
        else:
            status = None
    else:
        status = None
    expect["status"] = status if status is not None else "any"
    contains = value.get("contains")
    if isinstance(contains, str):
        expect["contains"] = contains[:200]
    return expect


def normalise_health_items(value) -> tuple[list[dict], list[str]]:
    """Проверки сервисов из конфига: годные записи и отчёт об отброшенном.

    Мусор (нет ``id``/``title``, неизвестный ``kind``, битый ``target``,
    повтор ``id``) отбрасывается, а не роняет чтение конфига: испорченный
    вручную ``config.json`` не должен оставить пользователя без проверок.
    Своих проверок не больше ``HEALTH_MAX_CUSTOM``.
    """
    if not isinstance(value, (list, tuple)):
        problems = [] if value is None else ["health_items: ожидался список"]
        return default_health_items(), problems
    items: list[dict] = []
    problems: list[str] = []
    seen: set[str] = set()
    custom = 0
    for index, raw in enumerate(value, start=1):
        if not isinstance(raw, dict):
            problems.append(f"#{index}: не запись")
            continue
        item_id = health_text(raw.get("id"), 64)
        title = health_text(raw.get("title"), 80)
        if not item_id or not title:
            problems.append(f"#{index}: нет id или title")
            continue
        if item_id in seen:
            problems.append(f"#{index}: повтор id {item_id}")
            continue
        kind = str(raw.get("kind") or "").strip().lower()
        if kind not in HEALTH_KINDS:
            problems.append(f"#{index} ({item_id}): неизвестный kind")
            continue
        probe = health_text(raw.get("probe"), 32) if kind == "builtin" else ""
        target = health_text(raw.get("target"), 300) if kind != "builtin" else ""
        if kind == "builtin":
            if probe not in HEALTH_BUILTIN_PROBES:
                # перенос под лимит 88 (в tray config.py строка 90 — apps
                # repo-ruff не проверяет); смысл тот же
                problems.append(
                    f"#{index} ({item_id}): неизвестная проба {probe or '—'}")
                continue
        elif kind == "https":
            if not valid_https_target(target):
                problems.append(f"#{index} ({item_id}): битый адрес https")
                continue
        elif not valid_tcp_target(target):
            problems.append(f"#{index} ({item_id}): битый адрес tcp")
            continue
        if kind != "builtin":
            custom += 1
            if custom > HEALTH_MAX_CUSTOM:
                problems.append(f"#{index} ({item_id}): больше "
                                f"{HEALTH_MAX_CUSTOM} своих проверок")
                continue
        # Видимость и участие в проверке — одно поле: на панели одна
        # колонка «Показывать». Старый конфиг мог хранить их порознь (и даже
        # show=false/check=true), поэтому приводим к согласованности здесь:
        # иначе остались бы записи «скрыта, но проверяется».
        flag = health_bool(raw.get("show"), True)
        if "show" not in raw and "check" in raw:
            # Запись, где задан только ``check``: это и было намерение.
            flag = health_bool(raw.get("check"), True)
        items.append({
            "id": item_id,
            "title": title,
            "kind": kind,
            "probe": probe,
            "target": target,
            "expect": normalise_expect(raw.get("expect")) if kind == "https" else {},
            "via": health_via(raw.get("via")),
            "level": health_level(item_id, raw.get("level"), kind),
            "check": flag,
            "show": flag,
            "timeout": health_timeout(raw.get("timeout")),
        })
        seen.add(item_id)
    if not items:
        problems.append("health_items: ни одной годной записи — взяты встроенные")
        return default_health_items(), problems
    return items, problems


# ---------------------------------------------------------------- omarchy

#: Ключи наблюдаемого состояния liveness (omavpn ``changed``): время
#: (``checked_wall``/``mono``) сравнение не участвует — иначе снапшот рос бы
#: ``rev`` на каждом тике из-за одного времени.
LIVENESS_CHANGED_KEYS = (
    "vpn",
    "vpn_reason",
    "vpn_confident",
    "vpn_mode",
    "vpn_tun",
    "zapret",
    "zapret_reason",
    "zapret_intent",
)


def liveness_changed(previous, current) -> bool:
    """Изменилось ли наблюдаемое состояние (копия omavpn ``changed``).

    Нужно, чтобы снапшот не рос ``rev`` на каждом тике из-за одного времени.
    """
    if not isinstance(previous, Mapping):
        return True
    return any(previous.get(key) != current.get(key)
               for key in LIVENESS_CHANGED_KEYS)
