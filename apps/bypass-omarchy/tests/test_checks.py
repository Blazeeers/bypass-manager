"""Свои https/tcp-проверки: валидация, порядок, запуск на фейковом prober."""

from __future__ import annotations

import types

import pytest

from omavpn_core import checks


def _https(**overrides) -> dict:
    row = {"id": "site", "kind": "https", "target": "https://example.com/health"}
    row.update(overrides)
    return row


def _tcp(**overrides) -> dict:
    row = {"id": "socks", "kind": "tcp", "target": "127.0.0.1:10808"}
    row.update(overrides)
    return row


def test_validate_https_defaults():
    row = checks.validate_check(_https())

    assert row["name"] == "site"
    assert row["expect_status"] is None
    assert row["expect_substring"] is None
    assert row["route"] == "auto"
    assert row["important"] is False
    assert row["timeout"] == checks.DEFAULT_TIMEOUT
    assert row["order"] == 0
    assert row["show"] is True


def test_validate_tcp_and_explicit_fields():
    row = checks.validate_check(
        _tcp(
            name="SOCKS",
            expect_status="200",  # для tcp не используется, но числом станет
            route="direct",
            important="true",
            timeout="1.5",
            order=3,
            show=False,
        ),
        index=7,
    )

    assert row["kind"] == "tcp"
    assert row["name"] == "SOCKS"
    assert row["expect_status"] == 200
    assert row["route"] == "direct"
    assert row["important"] is True
    assert row["timeout"] == 1.5
    assert row["order"] == 3
    assert row["show"] is False


@pytest.mark.parametrize(
    "raw",
    [
        "не объект",
        {},
        {"id": "", "kind": "https", "target": "https://example.com"},
        {"id": "x", "kind": "udp", "target": "1.2.3.4:53"},
        {"id": "x", "kind": "https", "target": "ftp://example.com"},
        {"id": "x", "kind": "https", "target": "example.com"},
        {"id": "x", "kind": "tcp", "target": "127.0.0.1"},
        {"id": "x", "kind": "tcp", "target": "127.0.0.1:70000"},
        {"id": "x", "kind": "https", "target": "https://e.com", "expect_status": 99},
        {"id": "x", "kind": "https", "target": "https://e.com", "route": "vpn"},
        {"id": "x", "kind": "https", "target": "https://e.com", "timeout": 0.1},
        {"id": "x", "kind": "https", "target": "https://e.com", "timeout": 31},
        {"id": "x", "kind": "https", "target": "https://e.com", "order": -1},
    ],
)
def test_validate_rejects_bad_schema(raw):
    with pytest.raises(checks.CheckError):
        checks.validate_check(raw)


def test_validate_checks_limit_and_unique_ids():
    many = [_tcp(id=f"c{index}") for index in range(checks.MAX_CHECKS)]
    assert len(checks.validate_checks(many)) == checks.MAX_CHECKS

    with pytest.raises(checks.CheckError):
        checks.validate_checks(many + [_tcp(id="extra")])
    with pytest.raises(checks.CheckError):
        checks.validate_checks([_tcp(id="same"), _tcp(id="same")])


def test_normalize_checks_drops_garbage_sorts_and_limits():
    raw = [
        _tcp(id="b", order=2),
        "мусор",
        _tcp(id="a", order=1),
        _tcp(id="broken", target="без порта"),
        _tcp(id="a", order=9),  # дубль id — отбрасывается
    ]
    raw += [_tcp(id=f"x{index}", order=10 + index) for index in range(checks.MAX_CHECKS)]

    rows = checks.normalize_checks(raw)

    assert len(rows) == checks.MAX_CHECKS
    assert [row["id"] for row in rows[:2]] == ["a", "b"]
    assert checks.normalize_check("мусор") is None


class Prober:
    """Фейковая сеть: ответ по target, вызовы запоминаются."""

    def __init__(self, answers: dict[str, dict], *, fail: bool = False) -> None:
        self.answers = answers
        self.fail = fail
        self.calls: list[tuple[str, str, float, str]] = []

    def __call__(self, kind, target, *, timeout, route):
        self.calls.append((kind, target, timeout, route))
        if self.fail:
            raise RuntimeError("сеть недоступна")
        return self.answers[target]


def _answer(status=None, body="", error="", ms=12) -> dict:
    return {"status": status, "body": body, "error": error, "ms": ms}


def test_run_judges_ok_warn_bad_and_unknown_without_network():
    rows = [
        _tcp(id="tcp-ok", target="127.0.0.1:10808"),
        _tcp(id="tcp-bad", target="127.0.0.1:9"),
        _https(
            id="https-ok",
            target="https://ok.example/",
            expect_status=200,
            expect_substring="работает",
        ),
        _https(id="https-substr", target="https://substr.example/", expect_substring="нет"),
        _https(id="https-code", target="https://code.example/", expect_status=201),
        _https(id="https-warn", target="https://warn.example/"),
        {"id": "broken", "kind": "https", "target": "не-url"},
    ]
    prober = Prober(
        {
            "127.0.0.1:10808": _answer(),
            "127.0.0.1:9": _answer(error="ConnectionRefusedError: refused"),
            "https://ok.example/": _answer(200, "всё работает"),
            "https://substr.example/": _answer(200, "другое"),
            "https://code.example/": _answer(404, "nope"),
            "https://warn.example/": _answer(500, "boom"),
        }
    )

    results = checks.run(rows, prober=prober)
    by_id = {row["id"]: row for row in results}

    assert by_id["tcp-ok"]["state"] == "ok"
    assert by_id["tcp-bad"]["state"] == "bad"
    assert "refused" in by_id["tcp-bad"]["detail"]
    assert by_id["https-ok"]["state"] == "ok"
    assert by_id["https-substr"]["state"] == "bad"
    assert "подстроки" in by_id["https-substr"]["detail"]
    assert by_id["https-code"]["state"] == "bad"
    assert by_id["https-warn"]["state"] == "warn"
    assert by_id["broken"]["state"] == "unknown"
    assert by_id["https-ok"]["ms"] == 12
    # Некорректная запись до сети не дошла.
    assert all(target != "не-url" for _, target, _, _ in prober.calls)


def test_run_unknown_when_prober_raises():
    prober = Prober({}, fail=True)

    result = checks.run([_https(id="site")], prober=prober)

    assert result == [
        {"id": "site", "state": "unknown", "detail": "проба упала: RuntimeError", "ms": 0}
    ]


def test_run_passes_timeout_and_route():
    calls: list[tuple] = []

    def prober(kind, target, *, timeout, route):
        calls.append((kind, target, timeout, route))
        return _answer(200, "ok")

    checks.run(
        [
            _https(id="site", route="proxy", timeout=2.5),
            _tcp(id="port", route="direct", timeout=1),
        ],
        prober=prober,
    )

    assert calls[0] == ("https", "https://example.com/health", 2.5, "proxy")
    assert calls[1] == ("tcp", "127.0.0.1:10808", 1.0, "direct")


def test_run_handles_non_list_and_non_dict_answer():
    assert checks.run("нет списка") == []
    result = checks.run([_tcp(id="x")], prober=lambda *a, **kw: "строка")
    assert result[0]["state"] == "unknown"


def test_level_degrades_on_problem():
    assert checks.level([]) == "ok"
    assert checks.level([{"state": "ok"}]) == "ok"
    assert checks.level([{"state": "warn"}]) == "degraded"
    assert checks.level([{"state": "bad"}]) == "degraded"
    assert checks.level([{"state": "unknown"}]) == "degraded"


class _FakeConn:
    """Соединение-заглушка: копит отправленное, отдаёт заранее готовые ответы."""

    def __init__(self, replies: list[bytes], seen: dict) -> None:
        self.replies = replies
        self.seen = seen

    def sendall(self, data: bytes) -> None:
        self.seen["sent"] += data

    def recv(self, size: int) -> bytes:
        return self.replies.pop(0) if self.replies else b""

    def close(self) -> None:
        self.seen["closed"] = True

    def __enter__(self) -> "_FakeConn":
        return self

    def __exit__(self, *exc: object) -> bool:
        self.close()
        return False


def _fake_socket(*replies: bytes) -> tuple[types.SimpleNamespace, dict]:
    seen: dict = {"address": None, "sent": b"", "closed": False}

    def create_connection(address, timeout=None):
        seen["address"] = address
        return _FakeConn(list(replies), seen)

    return types.SimpleNamespace(create_connection=create_connection), seen


def test_probe_tcp_proxy_uses_http_connect(monkeypatch):
    fake_module, seen = _fake_socket(b"HTTP/1.1 200 Connection established\r\n\r\n")
    monkeypatch.setattr(checks, "socket", fake_module)

    result = checks.probe_tcp("example.com:443", route="proxy", timeout=0.1)

    assert seen["address"] == ("127.0.0.1", 10809)
    assert b"CONNECT example.com:443 HTTP/1.1" in seen["sent"]
    assert result["error"] == ""
    assert result["status"] is None
    assert isinstance(result["ms"], (int, float))


def test_probe_tcp_proxy_reports_non_200(monkeypatch):
    fake_module, _ = _fake_socket(b"HTTP/1.1 403 Forbidden\r\n\r\n")
    monkeypatch.setattr(checks, "socket", fake_module)

    result = checks.probe_tcp("example.com:443", route="proxy", timeout=0.1)

    assert result["error"] != ""
    assert "403" in result["error"] or "прокси" in result["error"]


@pytest.mark.parametrize("route", ["direct", "auto"])
def test_probe_tcp_direct_connects_target(monkeypatch, route):
    fake_module, seen = _fake_socket()
    monkeypatch.setattr(checks, "socket", fake_module)

    result = checks.probe_tcp("example.com:443", route=route, timeout=0.1)

    assert seen["address"] == ("example.com", 443)
    assert result["error"] == ""
