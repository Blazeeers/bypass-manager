"""Оркестрация health-проб (PLAN.md §7/§9, фаза 5, подшаг 5D.1, хвост D-032).

Сервис — I/O-слой проб поверх портов (Net/Http/Clock): решения принимает
домен (``core/domain/health.py``, 4C), сервис выполняет ввод-вывод.
Встроенные пробы (YouTube-видео, TLS и т.п. — tray ``health.py``,
переплетены с живыми пробами) внедряются швом ``builtin_probes`` на
внедрении (D-032: «пробы через порты Net/Http/Process + внедрение»);
проба через прокси — шов ``via_proxy`` (порт Http — только напрямую).
Раннер оркестрирует исполнение: кламп таймаута и нормализацию записей
(домен), именование ошибок (домен ``why``/``custom_item_state``),
агрегацию (домен ``verdict``), отчёт об отброшенных записях.

Честность: проба без подключения (вшитая — шов не внедрён; ``via=proxy``
без шва) — ``warn`` с точной причиной, а не тихий «ok»; неизвестный вид
проверки не доходит сюда (нормализация отбрасывает), но и здесь сервис
не падает.
"""

from __future__ import annotations

from collections.abc import Callable

from bypass_manager.core.domain import health as core_health
from bypass_manager.core.services.ports import Clock, Http, Net

#: Состояния пунктов дашборда (домен ``health_item``).
STATES = ("ok", "warn", "bad")

#: Честный ответ на встроенную пробу без подключения (шов не внедрён).
PROBE_NOT_CONNECTED = "проба не подключена"
#: Честный ответ на пробу через прокси без шва ``via_proxy``.
PROXY_NOT_CONNECTED = "проба через прокси не подключена"


class HealthProbeRunner:
    """Пробы проверок сервисов поверх портов Net/Http + Clock.

    ``builtin_probes`` — карта имя пробы → функция ``(record, timeout)``
    с результатом ``{"state": ok|warn|bad, "detail": str}`` (исключение
    пробы — отказ проверки по правилу домена ``custom_item_state``).
    ``via_proxy`` — функция ``(url, timeout)`` с результатом вида
    ``{"status": код, "body": bytes|str}`` (или ``{"error": имя}``) —
    проба через прокси для ``via=proxy/auto``.
    """

    def __init__(self, *, net: Net, http: Http, clock: Clock,
                 builtin_probes: dict[str, Callable[[dict, int], dict]] | None = None,
                 via_proxy: Callable[[str, float], dict] | None = None) -> None:
        self._net = net
        self._http = http
        self._clock = clock
        self._builtin_probes = dict(builtin_probes or {})
        self._via_proxy = via_proxy

    def run(self, cfg: dict | None = None,
            items: list | None = None) -> dict:
        """Прогнать проверки: отчёт ``{"items", "verdict", "checked", "problems"}``.

        ``items`` — явный список (иначе из ``cfg["health_items"]``; нет —
        встроенные по умолчанию, домен). Записи ``check=False`` не
        пробуются и в отчёт не попадают (флаг видимости/участия единый —
        нормализация 4C). ``problems`` — отчёт нормализации об отброшенных
        записях.
        """
        raw = items if items is not None else (
            cfg.get("health_items") if isinstance(cfg, dict) else None)
        records, problems = core_health.normalise_health_items(raw)
        report: list[dict] = []
        for record in records:
            if not record.get("check", True):
                continue
            try:
                report.append(self._run_item(record))
            except Exception as exc:  # noqa: BLE001 — изоляция проверки
                # issue #3 ревью, H03: отказ ОДНОЙ проверки (нестандартный
                # порт Net/Http, поднявший исключение вместо результата,
                # некорректный результат пробы) не должен обрывать весь
                # отчёт — остальные проверки выполняются, а этой записи
                # достаётся честное состояние отказа.
                report.append(core_health.health_item(
                    str(record.get("id") or ""),
                    str(record.get("title") or ""),
                    core_health.custom_item_state(record, False),
                    f"{type(exc).__name__}: {exc}", 0))
        return {"items": report,
                "verdict": core_health.verdict(report),
                "checked": float(self._clock.now()),
                "problems": problems}

    # ------------------------------------------------------------- проба

    def _run_item(self, record: dict) -> dict:
        kind = str(record.get("kind") or "")
        started = self._clock.now()
        if kind == "builtin":
            result = self._run_builtin(record)
        elif kind == "https":
            result = self._run_https(record)
        elif kind == "tcp":
            result = self._run_tcp(record)
        else:  # нормализация отбрасывает неизвестные виды — сервис честен
            result = {"state": "warn", "detail": f"неизвестный вид проверки: {kind}"}
        ms = int(max(0.0, (self._clock.now() - started) * 1000))
        return core_health.health_item(
            str(record.get("id") or ""), str(record.get("title") or ""),
            str(result.get("state") or "warn"),
            str(result.get("detail") or ""), ms)

    def _run_builtin(self, record: dict) -> dict:
        probe = str(record.get("probe") or "")
        timeout = int(record.get("timeout")
                      or core_health.HEALTH_TIMEOUT_DEFAULT)
        function = self._builtin_probes.get(probe)
        if function is None:
            return {"state": "warn", "detail": PROBE_NOT_CONNECTED}
        try:
            result = function(record, timeout)
        except Exception as exc:  # noqa: BLE001 — отказ пробы — по правилу домена
            return {"state": core_health.custom_item_state(record, False),
                    "detail": f"{type(exc).__name__}: {exc}"}
        if not isinstance(result, dict):
            return {"state": "warn", "detail": "некорректный результат пробы"}
        state = str(result.get("state") or "")
        if state not in STATES:
            return {"state": "warn", "detail": "некорректное состояние пробы"}
        detail = core_health.health_text(result.get("detail"), 200)
        return {"state": state, "detail": detail}

    def _run_https(self, record: dict) -> dict:
        target = str(record.get("target") or "")
        timeout = float(record.get("timeout")
                        or core_health.HEALTH_TIMEOUT_DEFAULT)
        expect = record.get("expect")
        expect = expect if isinstance(expect, dict) else {}
        via = str(record.get("via") or "auto")
        if via == "proxy":
            if self._via_proxy is None:
                return {"state": "warn", "detail": PROXY_NOT_CONNECTED}
            proxied = self._proxy_attempt(target, timeout)
            if self._expect_ok(proxied, expect):
                return {"state": "ok", "detail": ""}
            return self._https_fail(record, proxied)
        direct = self._http_attempt(target, timeout)
        if self._expect_ok(direct, expect):
            return {"state": "ok", "detail": ""}
        if via == "direct":
            return self._https_fail(record, direct)
        if self._via_proxy is None:
            # auto без шва прокси: результат напрямую остаётся честным
            return self._https_fail(record, direct)
        proxied = self._proxy_attempt(target, timeout)
        if self._expect_ok(proxied, expect):
            return {"state": "ok", "detail": ""}
        # оба варианта отказали — сообщаем прямой (ближе к настроению)
        return self._https_fail(record, direct)

    def _run_tcp(self, record: dict) -> dict:
        target = str(record.get("target") or "")
        timeout = float(record.get("timeout")
                        or core_health.HEALTH_TIMEOUT_DEFAULT)
        # Аудит c2dbaa8, I09: TCP-проверка с via=proxy раньше игнорировала
        # выбор пути и зондировала НАПРЯМУЮ (даже без подключённого прокси).
        # Прокси-путь для TCP не реализован (tcp_probe — прямой), поэтому
        # режим отклоняется без сетевого действия — ноль прямых вызовов.
        via = str(record.get("via") or "auto")
        if via == "proxy":
            if self._via_proxy is None:
                return {"state": "warn", "detail": PROXY_NOT_CONNECTED}
            return {"state": "warn",
                    "detail": "TCP через прокси не поддерживается"}
        host, separator, port_text = target.rpartition(":")
        try:
            port = int(port_text) if separator else 0
        except ValueError:
            port = 0  # нормализация гарантировала валидность — сервис честен
        delay = self._net.tcp_probe(host, port, timeout=timeout)
        if delay is not None and int(delay) >= 0:
            return {"state": "ok", "detail": ""}
        return {"state": core_health.custom_item_state(record, False),
                "detail": "нет ответа"}

    # ------------------------------------------------------- примитивы I/O

    def _http_attempt(self, url: str, timeout: float) -> dict:
        """Результат для доменного ``why``: ``{"status", "body"}`` или ``{"error"}``."""
        try:
            code, body = self._http.get(url, timeout=timeout)
            status = int(code)
        except OSError as exc:
            return {"error": type(exc).__name__}
        except (TypeError, ValueError):
            return {"error": "некорректный ответ порта"}
        return {"status": status, "body": body}

    def _proxy_attempt(self, url: str, timeout: float) -> dict:
        """Результат прокси-шва с честной валидацией: словарь с ``error``
        или числовым ``status``; мусор — честный отказ (не «ok»)."""
        try:
            result = self._via_proxy(url, timeout)  # type: ignore[misc]
        except OSError as exc:
            return {"error": type(exc).__name__}
        if not isinstance(result, dict):
            return {"error": "некорректный результат прокси"}
        if "error" in result:
            return {"error": str(result["error"])}
        if "status" not in result:
            return {"error": "некорректный результат прокси"}
        try:
            int(result["status"])
        except (TypeError, ValueError):
            return {"error": "некорректный результат прокси"}
        return result

    @staticmethod
    def _expect_ok(result: dict, expect: dict) -> bool:
        """Ожидание домена ``normalise_expect``: any/2xx/число + подстрока."""
        if result.get("error"):
            return False
        try:
            status = int(result.get("status") or 0)
        except (TypeError, ValueError):
            return False
        want = expect.get("status", "any")
        if want == "any":
            ok = True  # «любой код» — сервер ответил (достижимость)
        elif want == "2xx":
            ok = 200 <= status < 300
        else:
            try:
                ok = status == int(want)
            except (TypeError, ValueError):
                ok = False
        if not ok:
            return False
        contains = str(expect.get("contains") or "")
        if not contains:
            return True
        body = result.get("body")
        if isinstance(body, bytes):
            body = body.decode("utf-8", errors="replace")
        return contains in str(body or "")

    @staticmethod
    def _https_fail(record: dict, result: dict) -> dict:
        """Отказ своей проверки: причина — доменное ``why``, состояние —
        доменное правило (критичная — bad, второстепенная — warn)."""
        return {"state": core_health.custom_item_state(record, False),
                "detail": core_health.why(result)}
