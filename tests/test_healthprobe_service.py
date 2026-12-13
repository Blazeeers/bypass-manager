"""Оркестрация health-проб (фаза 5, подшаг 5D.1, хвост D-032).

Контрактные тесты сервиса поверх фейковых портов (PLAN §9: «тесты ядра
подсовывают фейковые порты/адаптеры»). Решения проверяются на домене
(4C goldens), здесь — I/O-оркестрация: маршрутизация via/direct/proxy,
ожидания expect, именование ошибок, кламп таймаута, честные ответы на
неподключённые пробы, агрегация вердикта.
"""

from __future__ import annotations

import pytest

from bypass_manager.core.domain import health as core_health
from bypass_manager.core.services.healthprobe import (
    PROBE_NOT_CONNECTED,
    PROXY_NOT_CONNECTED,
    HealthProbeRunner,
)


class FakeClock:
    """Часы с фиксированным шагом: ms пунктов детерминированы.

    start=0.0 — плавающая точка точна: (0.0+0.05)*1000 = 50 ровно.
    """

    def __init__(self, delta: float = 0.05, start: float = 0.0) -> None:
        self.t = start
        self.delta = delta

    def now(self) -> float:
        value = self.t
        self.t += self.delta
        return value

    def sleep(self, seconds: float) -> None:
        self.t += seconds


class FakeNet:
    def __init__(self, responses: dict[tuple[str, int], int] | None = None,
                 default: int = -1) -> None:
        self._responses = responses or {}
        self._default = default
        self.calls: list[tuple[str, int, float]] = []

    def tcp_probe(self, host: str, port: int, *, timeout: float = 5.0) -> int:
        self.calls.append((host, port, timeout))
        return self._responses.get((host, port), self._default)

    def default_gateway(self):
        return None


class FakeHttp:
    def __init__(self, responses: dict[str, tuple[int, bytes]] | None = None,
                 default=(200, b"ok"), errors: set[str] | None = None) -> None:
        self._responses = responses or {}
        self._default = default
        self._errors = errors or set()
        self.calls: list[tuple[str, dict]] = []

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        self.calls.append((url, {"timeout": timeout}))
        if url in self._errors:
            raise OSError("сеть недоступна")
        return self._responses.get(url, self._default)


def _runner(http=None, net=None, clock=None, **kwargs) -> HealthProbeRunner:
    return HealthProbeRunner(http=http or FakeHttp(), net=net or FakeNet(),
                             clock=clock or FakeClock(), **kwargs)


def _https_item(target: str = "https://example.com/check", **extra) -> dict:
    item = {"id": "site", "title": "Сайт", "kind": "https", "probe": "",
            "target": target, "expect": {}, "via": "auto", "level": "minor",
            "check": True, "show": True, "timeout": 5}
    item.update(extra)
    return item


def _tcp_item(target: str = "127.0.0.1:8080", **extra) -> dict:
    item = {"id": "port", "title": "Порт", "kind": "tcp", "probe": "",
            "target": target, "expect": {}, "via": "auto", "level": "minor",
            "check": True, "show": True, "timeout": 5}
    item.update(extra)
    return item


def _builtin_item(probe: str = "youtube", **extra) -> dict:
    item = {"id": probe, "title": probe, "kind": "builtin", "probe": probe,
            "target": "", "expect": {}, "via": "auto",
            "level": "critical" if probe in core_health.HEALTH_CRITICAL_BUILTINS
            else "minor",
            "check": True, "show": True, "timeout": 5}
    item.update(extra)
    return item


# ------------------------------------------------------------- вердикты

def test_verdict_assembly() -> None:
    probes = {"youtube": lambda rec, timeout: {"state": "ok", "detail": ""}}
    items = [_builtin_item("youtube"), _builtin_item("discord")]
    report = _runner(builtin_probes=probes).run(items=items)
    assert report["verdict"] == "warn"  # discord без пробы — warn
    probes["discord"] = lambda rec, timeout: {"state": "bad", "detail": "нет"}
    report = _runner(builtin_probes=probes).run(items=items)
    assert report["verdict"] == "fail"  # есть bad
    probes["discord"] = lambda rec, timeout: {"state": "warn", "detail": ""}
    probes["youtube"] = lambda rec, timeout: {"state": "warn", "detail": ""}
    report = _runner(builtin_probes=probes).run(items=items)
    assert report["verdict"] == "warn"
    probes["youtube"] = lambda rec, timeout: {"state": "ok", "detail": ""}
    probes["discord"] = lambda rec, timeout: {"state": "ok", "detail": ""}
    report = _runner(builtin_probes=probes).run(items=items)
    assert report["verdict"] == "ok"


def test_empty_report_is_warn() -> None:
    # все проверки выключены — отчёт пуст: доменный вердикт «warn»
    items = [_https_item(show=False, check=False)]
    report = _runner().run(items=items)
    assert report["items"] == []
    assert report["verdict"] == "warn"


# ----------------------------------------------------------- https-пробы

def test_https_ok_direct() -> None:
    http = FakeHttp(responses={"https://example.com/check": (200, b"ok")})
    report = _runner(http=http).run(items=[_https_item()])
    item = report["items"][0]
    assert item["state"] == "ok" and item["detail"] == ""
    assert item["ms"] == 50  # FakeClock: шаг 0.05 с на пункт
    assert http.calls[0][0] == "https://example.com/check"


def test_http_error_naming() -> None:
    http = FakeHttp(errors={"https://example.com/check"})
    report = _runner(http=http).run(items=[_https_item()])
    item = report["items"][0]
    # именование ошибки — доменное why(): «нет ответа (OSError)»
    assert item["detail"] == "нет ответа (OSError)"
    assert item["state"] == "warn"  # своя проверка minor по умолчанию


def test_expect_status_rules() -> None:
    http = FakeHttp(responses={"https://x.invalid/a": (404, b"nf")})
    # 2xx при 404 — отказ
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/a",
                           expect={"status": "2xx", "contains": ""})])
    assert report["items"][0]["state"] == "warn"
    assert report["items"][0]["detail"] == "HTTP 404"
    # точный код
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/a", expect={"status": 404})])
    assert report["items"][0]["state"] == "ok"
    # any — сервер ответил любым кодом
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/a", expect={"status": "any"})])
    assert report["items"][0]["state"] == "ok"


def test_expect_contains() -> None:
    http = FakeHttp(responses={"https://x.invalid/b": (200, b"hello world")})
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/b",
                           expect={"status": "2xx", "contains": "world"})])
    assert report["items"][0]["state"] == "ok"
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/b",
                           expect={"status": "2xx", "contains": "нет"})])
    assert report["items"][0]["state"] == "warn"
    assert report["items"][0]["detail"] == "HTTP 200"


def test_critical_custom_item_is_bad() -> None:
    http = FakeHttp(errors={"https://x.invalid/c"})
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/c", level="critical")])
    # правило домена: у критичной своя проверка отказ — bad
    assert report["items"][0]["state"] == "bad"
    assert report["verdict"] == "fail"


# ------------------------------------------------------------- via-швы

def test_via_proxy_without_seam_is_honest() -> None:
    report = _runner().run(
        items=[_https_item(via="proxy")])
    item = report["items"][0]
    assert item["state"] == "warn" and item["detail"] == PROXY_NOT_CONNECTED


def test_i09_tcp_via_proxy_no_direct_call() -> None:
    # Аудит c2dbaa8, I09: TCP-проверка с via=proxy без шва прокси —
    # ноль прямых вызовов зонда, режим отклоняется.
    net = FakeNet(responses={("foo.test", 1234): 5})
    report = _runner(net=net).run(
        items=[_tcp_item("foo.test:1234", via="proxy")])
    item = report["items"][0]
    assert item["state"] == "warn"
    assert item["detail"] == PROXY_NOT_CONNECTED
    assert net.calls == []  # ноль прямых вызовов


def test_i09_tcp_via_proxy_with_seam_rejected() -> None:
    # Даже с подключённым швом прокси TCP-через-прокси не реализован —
    # отклонение без сетевого действия (ноль прямых вызовов).
    net = FakeNet(responses={("foo.test", 1234): 5})

    def via_proxy(url, timeout):
        return {"status": 200, "body": b""}

    report = _runner(net=net, via_proxy=via_proxy).run(
        items=[_tcp_item("foo.test:1234", via="proxy")])
    item = report["items"][0]
    assert item["state"] == "warn"
    assert net.calls == []  # ноль прямых вызовов


def test_i09_tcp_via_auto_still_probes_direct() -> None:
    # Контроль: via=auto/direct для TCP зондирует напрямую (как прежде).
    net = FakeNet(responses={("foo.test", 1234): 7})
    report = _runner(net=net).run(
        items=[_tcp_item("foo.test:1234", via="auto")])
    assert report["items"][0]["state"] == "ok"
    assert net.calls == [("foo.test", 1234, 5)]


def test_via_proxy_seam_success() -> None:
    def via_proxy(url, timeout):
        return {"status": 200, "body": b"through proxy"}
    report = _runner(via_proxy=via_proxy).run(
        items=[_https_item(via="proxy",
                           expect={"status": "2xx", "contains": "proxy"})])
    assert report["items"][0]["state"] == "ok"


def test_via_auto_fallback_to_proxy() -> None:
    http = FakeHttp(errors={"https://x.invalid/d"})

    def via_proxy(url, timeout):
        return {"status": 200, "body": b"ok"}

    report = _runner(http=http, via_proxy=via_proxy).run(
        items=[_https_item("https://x.invalid/d", via="auto")])
    # прямой отказал, через прокси успешно — ok
    assert report["items"][0]["state"] == "ok"


def test_via_auto_without_proxy_seam_keeps_direct() -> None:
    http = FakeHttp(responses={"https://x.invalid/e": (500, b"err")})
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/e", via="auto",
                           expect={"status": "2xx"})])
    # шва прокси нет — честный результат прямого отказа
    assert report["items"][0]["state"] == "warn"
    assert report["items"][0]["detail"] == "HTTP 500"


def test_via_auto_both_fail_reports_direct() -> None:
    http = FakeHttp(responses={"https://x.invalid/f": (500, b"")})

    def via_proxy(url, timeout):
        return {"status": 502, "body": b""}

    report = _runner(http=http, via_proxy=via_proxy).run(
        items=[_https_item("https://x.invalid/f", via="auto",
                           expect={"status": "2xx"})])
    assert report["items"][0]["detail"] == "HTTP 500"  # прямой ближе


def test_via_proxy_seam_error() -> None:
    def via_proxy(url, timeout):
        raise OSError("прокси лёг")
    report = _runner(via_proxy=via_proxy).run(items=[_https_item(via="proxy")])
    assert report["items"][0]["detail"] == "нет ответа (OSError)"


def test_via_proxy_seam_garbage_is_honest_fail() -> None:
    # мусор от шва — честный отказ, а не «ok» при expect=any
    cases = [
        lambda url, timeout: "мусор",
        lambda url, timeout: {"body": "без статуса".encode("utf-8")},
        lambda url, timeout: {"status": "abc", "body": b""},
    ]
    for function in cases:
        report = _runner(via_proxy=function).run(
            items=[_https_item(via="proxy")])
        item = report["items"][0]
        assert item["state"] == "warn", function
        assert item["detail"] == "нет ответа (некорректный результат прокси)"


def test_http_port_bad_code_is_honest() -> None:
    class BadCodeHttp(FakeHttp):
        def get(self, url, *, timeout=25.0, max_bytes=512 * 1024):
            return ("abc", b"")  # код не-число — мусор порта
    report = _runner(http=BadCodeHttp()).run(items=[_https_item()])
    item = report["items"][0]
    assert item["state"] == "warn"
    assert item["detail"] == "нет ответа (некорректный ответ порта)"


def test_run_with_garbage_cfg_does_not_crash() -> None:
    # cfg не-словарь — как «нет health_items»: встроенные по умолчанию
    report = _runner().run(cfg="мусор")
    assert len(report["items"]) == 7
    assert report["problems"] == []


def test_via_direct_never_touches_proxy_seam() -> None:
    calls: list[str] = []

    def via_proxy(url, timeout):
        calls.append(url)
        return {"status": 200, "body": b""}

    http = FakeHttp(responses={"https://x.invalid/g": (200, b"ok")})
    report = _runner(http=http, via_proxy=via_proxy).run(
        items=[_https_item("https://x.invalid/g", via="direct")])
    assert report["items"][0]["state"] == "ok"
    assert calls == []  # прокси-шов при via=direct не звали


# ---------------------------------------------------------------- tcp

def test_tcp_item_ok_and_fail() -> None:
    net = FakeNet(responses={("127.0.0.1", 8080): 42})
    report = _runner(net=net).run(items=[_tcp_item()])
    assert report["items"][0]["state"] == "ok"
    assert net.calls[0] == ("127.0.0.1", 8080, 5.0)
    # отказ (дефолт -1): minor → warn
    report = _runner(net=FakeNet()).run(items=[_tcp_item()])
    assert report["items"][0]["state"] == "warn"
    assert report["items"][0]["detail"] == "нет ответа"
    # критичная → bad
    report = _runner(net=FakeNet()).run(items=[_tcp_item(level="critical")])
    assert report["items"][0]["state"] == "bad"


# ------------------------------------------------------------ builtin-шов

def test_builtin_probe_receives_record_and_timeout() -> None:
    seen: list[tuple[dict, int]] = []

    def probe(record, timeout):
        seen.append((record, timeout))
        return {"state": "ok", "detail": "yt ok"}

    report = _runner(builtin_probes={"youtube": probe}).run(
        items=[_builtin_item("youtube", timeout=7)])
    assert report["items"][0]["state"] == "ok"
    assert report["items"][0]["detail"] == "yt ok"
    assert seen[0][1] == 7  # таймаут дошёл до пробы


def test_builtin_detail_stripped_and_truncated() -> None:
    # доменный health_text: пробелы по краям срезаны, длина ≤ 200
    def probe(record, timeout):
        return {"state": "ok", "detail": "  " + "ы" * 300 + "  "}
    report = _runner(builtin_probes={"youtube": probe}).run(
        items=[_builtin_item("youtube")])
    detail = report["items"][0]["detail"]
    assert detail == "ы" * 200


def test_builtin_probe_failure_follows_domain_rule() -> None:
    def broken(record, timeout):
        raise RuntimeError("проба упала")
    report = _runner(builtin_probes={"youtube": broken}).run(
        items=[_builtin_item("youtube")])
    # критичная встроенная проба: отказ — bad (правило custom_item_state)
    assert report["items"][0]["state"] == "bad"
    assert "RuntimeError" in report["items"][0]["detail"]
    minor = _runner(builtin_probes={"telegram": broken}).run(
        items=[_builtin_item("telegram")])
    assert minor["items"][0]["state"] == "warn"  # второстепенная — warn


def test_builtin_invalid_results_are_warn() -> None:
    cases = [
        (lambda rec, timeout: "не словарь", "некорректный результат пробы"),
        (lambda rec, timeout: {"state": "мусор", "detail": ""},
         "некорректное состояние пробы"),
        (lambda rec, timeout: {"detail": "без состояния"},
         "некорректное состояние пробы"),
    ]
    for function, expected_detail in cases:
        report = _runner(builtin_probes={"youtube": function}).run(
            items=[_builtin_item("youtube")])
        item = report["items"][0]
        assert item["state"] == "warn", function
        assert item["detail"] == expected_detail


def test_builtin_not_connected_is_warn() -> None:
    report = _runner().run(items=[_builtin_item("youtube")])
    item = report["items"][0]
    assert item["state"] == "warn"
    assert item["detail"] == PROBE_NOT_CONNECTED


# ------------------------------------------------- нормализация и cfg-путь

def test_problems_from_normalisation() -> None:
    items = [
        {"id": "a"},                                   # нет title/kind
        _https_item("https://x.invalid/h", id="b"),
        {"id": "c", "title": "C", "kind": "ftp", "target": "x"},
        _https_item("https://x.invalid/h", id="b"),    # повтор id
        _tcp_item("битый-адрес"),
    ]
    report = _runner().run(items=items)
    problems = " ".join(report["problems"])
    assert "нет id или title" in problems
    assert "неизвестный kind" in problems
    assert "повтор id" in problems
    assert "битый адрес tcp" in problems
    # годная запись выполнена
    assert [item["id"] for item in report["items"]] == ["b"]


def test_check_false_is_not_probed() -> None:
    http = FakeHttp()
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/i", id="off1",
                           show=False, check=False),
               _https_item("https://x.invalid/j", id="on1")])
    assert [item["id"] for item in report["items"]] == ["on1"]
    assert len(http.calls) == 1  # выключенная не пробовалась


def test_cfg_health_items_path() -> None:
    cfg = {"health_items": [_https_item("https://x.invalid/k")]}
    report = _runner().run(cfg=cfg)
    assert report["items"][0]["id"] == "site"
    # явный список важнее cfg
    report = _runner().run(cfg=cfg, items=[_tcp_item()])
    assert report["items"][0]["id"] == "port"


def test_defaults_when_nothing_given() -> None:
    # нет ни списка, ни cfg — встроенные проверки (домен)
    report = _runner().run()
    ids = [item["id"] for item in report["items"]]
    assert ids == list(core_health.HEALTH_BUILTIN_PROBES)[:7]
    assert all(item["detail"] == PROBE_NOT_CONNECTED
               for item in report["items"])
    assert report["verdict"] == "warn"
    assert report["problems"] == []  # встроенные — не «отброшенные»


def test_empty_list_falls_back_to_defaults_with_problem() -> None:
    report = _runner().run(items=[])
    assert "ни одной годной записи" in " ".join(report["problems"])
    assert len(report["items"]) == 7  # встроенные по умолчанию


def test_timeout_clamped_and_passed() -> None:
    http = FakeHttp()
    report = _runner(http=http).run(
        items=[_https_item("https://x.invalid/l", timeout=100)])
    # кламп домена: max 15 с — дошёл до порта
    assert http.calls[0][1]["timeout"] == 15.0
    assert report["items"][0]["state"] == "ok"


def test_checked_timestamp_from_clock() -> None:
    clock = FakeClock(start=5000.0)
    report = _runner(clock=clock).run(items=[_https_item()])
    # run: now() на пункт (2 вызова) + now() на checked — детерминировано
    assert report["checked"] == pytest.approx(5000.0 + 2 * 0.05)


def test_runner_is_protocol_honest_on_unknown_kind() -> None:
    # нормализация отбрасывает неизвестный kind, но прямой вызов _run_item
    # с мусором не падает (сервис честен даже вне нормализации)
    runner = _runner()
    item = runner._run_item({"id": "x", "title": "X", "kind": "сказочный"})
    assert item["state"] == "warn"
    assert "неизвестный вид" in item["detail"]
