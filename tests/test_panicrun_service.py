"""Panic: движок аварийного выключения (фаза 5, подшаг 5D.3, хвост D-033).

Тесты с фейковыми часами/пробой/прогрессом (PLAN §9). Паттерны — tray
``disable_all`` (отчёт по шагам, изоляция, прогресс, проба в конце) +
omarchy ``_run_guard``/``_needs_privileges``/``_probe_step`` (честный
skipped, отказ прав, проба не валит отчёт) + дедлайн 200 с (PLAN §4/§9).
"""

from __future__ import annotations

from bypass_manager.core.services.panicrun import (
    PANIC_DEADLINE_SECONDS,
    PanicRunner,
)


class FakeClock:
    def __init__(self, start: float = 1000.0) -> None:
        self.t = start

    def now(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds

    def advance(self, seconds: float) -> None:
        self.t += seconds


def _ok_handler(name: str):
    def handler():
        return {"ok": True, "reason": f"{name} погашен"}
    return handler


_UNSET = object()


def _runner(clock=None, probe=_UNSET, **kwargs) -> PanicRunner:
    # probe:callable — шов как есть; probe:bool/None — обёртка; не задан — True
    if probe is _UNSET:
        probe = True
    probe_fn = probe if callable(probe) else (lambda: probe)
    return PanicRunner(clock=clock or FakeClock(), probe=probe_fn, **kwargs)


STEPS = (("vpn", "VPN", _ok_handler("vpn")),
         ("tgws", "TG-WS-Proxy", _ok_handler("tgws")))


# ------------------------------------------------------------- основной путь

def test_all_ok_and_probe_true() -> None:
    clock = FakeClock()
    report = _runner(clock).disable_all(STEPS)
    assert report["ok"] is True
    assert [step["result"] for step in report["steps"]] == ["ok", "ok"]
    assert report["steps"][0]["reason"] == "vpn погашен"
    assert report["internet_direct"] is True
    assert report["internet_note"] == "прямой интернет есть"
    assert report["deadline"] == PANIC_DEADLINE_SECONDS == 200.0
    assert report["elapsed"] == 0.0


def test_report_shape() -> None:
    report = _runner().disable_all(STEPS)
    assert set(report) == {"ok", "steps", "internet_direct",
                           "internet_note", "deadline", "elapsed"}
    for step in report["steps"]:
        assert set(step) == {"id", "title", "result", "reason"}
    assert [step["id"] for step in report["steps"]] == ["vpn", "tgws"]


# ---------------------------------------------------------------- изоляция

def test_step_exception_isolated() -> None:
    def broken():
        raise RuntimeError("упал")
    steps = (("vpn", "VPN", broken), ("tgws", "TG-WS", _ok_handler("tgws")))
    report = _runner().disable_all(steps)
    # один шаг не роняет остальные (семантика tray/omarchy)
    assert report["steps"][0]["result"] == "error"
    assert report["steps"][0]["reason"] == "RuntimeError: упал"
    assert report["steps"][1]["result"] == "ok"
    assert report["ok"] is False  # упавший шаг портит итог


def test_no_handler_is_honest_skipped() -> None:
    report = _runner().disable_all((("vpn", "VPN", None),))
    assert report["steps"][0]["result"] == "skipped"
    assert report["steps"][0]["reason"] == \
        "нет обработчика: действие не подключено"
    assert report["ok"] is True  # пропуск — не сбой


def test_needs_privileges_is_skipped() -> None:
    # отказ прав в любом виде (копия omarchy _needs_privileges/_reason:
    # причина берётся из reason/message/error; «нужны права» — фолбэк)
    cases = [
        ({"ok": False, "error": "needs_privileges"}, "needs_privileges"),
        ({"ok": False, "needs_privileges": True}, "нужны права"),
        ({"ok": False, "needs_privileges": True, "reason": "polkit отказал"},
         "polkit отказал"),
        ("needs_privileges", "нужны права"),
    ]
    for outcome, expected in cases:
        report = _runner().disable_all(
            (("zapret", "Zapret", lambda outcome=outcome: outcome),))
        step = report["steps"][0]
        assert step["result"] == "skipped", outcome
        assert step["reason"] == expected, outcome
        assert report["ok"] is True  # отказ прав — не сбой


def test_reason_priority() -> None:
    # приоритет omarchy _reason: reason > message > error
    cases = [
        ({"ok": False, "reason": "r", "message": "m", "error": "e"}, "r"),
        ({"ok": False, "message": "m", "error": "e"}, "m"),
        ({"ok": False, "error": "e"}, "e"),
        ({"ok": False}, "обработчик вернул ошибку"),
    ]
    for outcome, expected in cases:
        report = _runner().disable_all(
            (("x", "X", lambda outcome=outcome: outcome),))
        assert report["steps"][0]["reason"] == expected, outcome
        assert report["steps"][0]["result"] == "error"


def test_outcome_shapes() -> None:
    # False — ошибка; True/None/пустота без словаря — мягкий успех omarchy
    report = _runner().disable_all((
        ("a", "A", lambda: False),
        ("b", "B", lambda: True),
        ("c", "C", lambda: None),
        ("d", "D", lambda: {}),
    ))
    results = [step["result"] for step in report["steps"]]
    assert results == ["error", "ok", "ok", "error"]
    assert report["steps"][0]["reason"] == "обработчик вернул ошибку"
    assert report["steps"][1]["reason"] == ""
    assert report["steps"][3]["reason"] == "обработчик вернул ошибку"


# -------------------------------------------------------------------- проба

def test_probe_false_knocks_report() -> None:
    report = _runner(probe=False).disable_all(STEPS)
    assert report["internet_direct"] is False
    assert report["internet_note"] == "прямой интернет не отвечает"
    assert report["ok"] is False  # интернет не ответил ошибкой — итог провал


def test_probe_none_is_not_failure() -> None:
    report = _runner(probe=None).disable_all(STEPS)
    # None — «проверить не вышло», провалом не считается (семантика tray)
    assert report["internet_direct"] is None
    assert report["internet_note"] == "проверить прямой интернет не удалось"
    assert report["ok"] is True


def test_probe_exception_does_not_break_report() -> None:
    def broken_probe():
        raise ValueError("нет сети")
    report = _runner(probe=broken_probe).disable_all(STEPS)
    assert report["internet_direct"] is None
    assert report["internet_note"] == "проба не удалась: ValueError: нет сети"
    assert report["ok"] is True  # проба не валит отчёт (omarchy _probe_step)


def test_probe_seam_missing_is_honest() -> None:
    report = PanicRunner(clock=FakeClock()).disable_all(STEPS)
    assert report["internet_direct"] is None
    assert report["internet_note"] == \
        "проба прямого интернета не подключена (шов)"
    assert report["ok"] is True


# ----------------------------------------------------------------- дедлайн

def test_deadline_gates_subsequent_steps() -> None:
    clock = FakeClock()

    def slow_handler():
        clock.advance(250)  # шаг «съел» бюджет
        return {"ok": True}

    report = _runner(clock).disable_all(
        (("a", "A", slow_handler), ("b", "B", _ok_handler("b"))))
    assert report["steps"][0]["result"] == "ok"
    # второй шаг начат после исчерпания бюджета — честный skipped
    assert report["steps"][1]["result"] == "skipped"
    assert report["steps"][1]["reason"] == "дедлайн 200 с выдержан"
    assert report["elapsed"] >= 200.0
    assert report["ok"] is True  # дедлайн-пропуск — не сбой


def test_deadline_zero_skips_everything() -> None:
    report = _runner(deadline=0.0).disable_all(STEPS)
    assert [step["result"] for step in report["steps"]] == ["skipped",
                                                            "skipped"]
    assert report["ok"] is True
    # проба при нулевом дедлайне всё равно выполняется (это проверка)
    assert report["internet_direct"] is True


# ----------------------------------------------------------------- прогресс

def test_on_progress_sequence() -> None:
    progress: list[tuple[int, int, dict]] = []
    _runner(on_progress=lambda d, t, item: progress.append((d, t, item))) \
        .disable_all(STEPS)
    assert [entry[0] for entry in progress] == [1, 2]
    assert all(entry[1] == 2 for entry in progress)
    assert [entry[2]["id"] for entry in progress] == ["vpn", "tgws"]


def test_empty_steps_report() -> None:
    # пустой план шагов — отчёт без шагов; проба выполняется
    report = _runner().disable_all(())
    assert report["steps"] == []
    assert report["ok"] is True
    assert report["internet_direct"] is True


def test_garbage_ids_titles_are_stringified() -> None:
    report = _runner().disable_all(((None, None, lambda: {"ok": True}),))
    step = report["steps"][0]
    assert step["id"] == "None" and step["title"] == "None"
    assert step["result"] == "ok"


def test_probe_non_bool_is_not_verdict() -> None:
    # строгая проверка `is`: истина/лесть не-булево — «не удалось проверить»
    report = _runner(probe=1).disable_all(STEPS)
    assert report["internet_direct"] is None
    assert report["internet_note"] == "проверить прямой интернет не удалось"
    assert report["ok"] is True  # проверить не вышло — провалом не считается


def test_on_progress_exception_swallowed() -> None:
    def broken_progress(done, total, item):
        raise RuntimeError("панель лёг")
    report = _runner(on_progress=broken_progress).disable_all(STEPS)
    # выключение не срывается багом прогресс-колбэка (семантика tray _notify)
    assert report["ok"] is True
    assert len(report["steps"]) == 2
