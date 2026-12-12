"""Panic: движок аварийного выключения с дедлайном (5D.3, хвост D-033).

Источники — вендоренные ``panic.py`` обеих сторон:
* tray ``disable_all`` — порядок шагов, изоляция (один шаг не роняет
  остальные), прогресс-колбэк, итоговая проба прямого интернета, отчёт
  по шагам;
* omarchy ``_run_guard``/``_needs_privileges``/``_probe_step`` — словарь
  обработчиков (отсутствие обработчика — честный ``skipped``), отказ прав
  — ``skipped`` с причиной, проба не валит отчёт.

**Дедлайн 200 с** (PLAN §4/§9: «panic с дедлайном 200 с», «LINUX:
дедлайн 200 с»): бюджет ЗАПУСКА шагов — зависший обработчик вытеснить
нельзя, собственные таймауты шаги несут сами (швы). Шаг, начатый после
исчерпания бюджета, — честный ``skipped`` с причиной.

**Лексика результата**: tray ``ok``/``error``/``skipped`` (канон);
значения omarchy ``done``/``failed`` отображаются в ``ok``/``error`` на
внедрении. Порядок шагов — дело вызывающего (стороны различаются: tray
proxy→tun→vpn→zapret→droute→tgws — TUN до VPN ради маршрутов; omarchy
vpn→tgws→zapret→настройки). Механизмы остановки (kill по точному пути,
systemctl, реестр) — адаптеры платформ (5B/5C) и швы.
"""

from __future__ import annotations

from collections.abc import Callable, Sequence
from typing import Any

from bypass_manager.core.services.ports import Clock

#: Дедлайн аварийного выключения (PLAN §4/§9: «дедлайн 200 с»).
PANIC_DEADLINE_SECONDS = 200.0

#: Итоги шага (канон tray; omarchy done/failed → ok/error на внедрении).
RESULTS = ("ok", "error", "skipped")


class PanicRunner:
    """Аварийное выключение: изолированные шаги + дедлайн + проба.

    ``steps`` — упорядоченный кортеж ``(id, title, handler | None)``;
    ``handler`` — функция без аргументов с результатом-словарём
    (``{"ok", "reason"/"message"/"error", "needs_privileges"}``) или
    ``True``/``False``. ``skipped`` — итог ШАГА (нет обработчика, отказ
    прав, дедлайн), а не ключ результата обработчика. ``probe`` — проба
    прямого интернета
    (``True``/``False``/``None``); шов не задан — честное «не удалось
    проверить». ``on_progress(done, total, item)`` — прогресс (баг
    колбэка не рвёт выключение — семантика tray ``_notify``).
    """

    def __init__(self, *, clock: Clock,
                 probe: Callable[[], Any] | None = None,
                 deadline: float = PANIC_DEADLINE_SECONDS,
                 on_progress: Callable[[int, int, dict], None] | None = None) -> None:
        self._clock = clock
        self._probe = probe
        self._deadline = max(0.0, float(deadline))
        self._on_progress = on_progress

    def disable_all(self, steps: Sequence[tuple[str, str, Any]]) -> dict:
        """Погасить обходы по порядку, вернуть отчёт.

        Отчёт: ``{"ok", "steps", "internet_direct", "internet_note",
        "deadline", "elapsed"}``. ``ok`` — ни один шаг не упал и прямой
        интернет не ответил ошибкой (``None`` — проверить не вышло,
        провалом не считается). Пропуск (чужой прокси, отказ прав,
        нет обработчика, дедлайн) — не сбой: итог не портит.
        """
        started = self._clock.now()
        results: list[dict] = []
        total = len(steps)
        for index, step in enumerate(steps, start=1):
            step_id, title, handler = step
            item = {"id": str(step_id), "title": str(title)}
            elapsed = self._clock.now() - started
            if elapsed >= self._deadline:
                item = {**item, "result": "skipped",
                        "reason": f"дедлайн {self._deadline:.0f} с выдержан"}
            else:
                item = {**item, **self._run_step(handler)}
            results.append(item)
            self._notify(index, total, item)
        note, internet = self._probe_run()
        ok = (not any(item.get("result") == "error" for item in results)
              and internet is not False)
        return {"ok": bool(ok), "steps": results,
                "internet_direct": internet, "internet_note": note,
                "deadline": self._deadline,
                "elapsed": self._clock.now() - started}

    # ---------------------------------------------------------------- шаг

    def _run_step(self, handler: Any) -> dict:
        """Один шаг гашения (копия omarchy ``_run_guard`` + лексика tray)."""
        if handler is None:
            return {"result": "skipped",
                    "reason": "нет обработчика: действие не подключено"}
        try:
            outcome = handler()
        except Exception as exc:  # noqa: BLE001 — шаг изолирован
            return {"result": "error", "reason": f"{type(exc).__name__}: {exc}"}
        if self._needs_privileges(outcome):
            return {"result": "skipped",
                    "reason": self._reason(outcome) or "нужны права"}
        if isinstance(outcome, dict) and not outcome.get("ok", False):
            return {"result": "error",
                    "reason": self._reason(outcome) or "обработчик вернул ошибку"}
        if outcome is False:
            return {"result": "error", "reason": "обработчик вернул ошибку"}
        # True/пустой результат без словаря — успех (мягкость omarchy;
        # tray на ``True`` ронял шаг на ``.get`` — здесь мягче и честнее)
        return {"result": "ok", "reason": self._reason(outcome)}

    @staticmethod
    def _needs_privileges(outcome: Any) -> bool:
        """Отказ прав в любом виде: флаг ``needs_privileges`` или ``error``
        (копия omarchy ``_needs_privileges`` — ``actions.zapret`` возвращает
        ``{"ok": False, "error": "needs_privileges"}``)."""
        if isinstance(outcome, dict):
            return bool(outcome.get("needs_privileges")) or (
                outcome.get("error") == "needs_privileges")
        return str(outcome or "") == "needs_privileges"

    @staticmethod
    def _reason(outcome: Any) -> str:
        """Причина из результата (копия omarchy ``_reason``: приоритет
        reason > message > error)."""
        if isinstance(outcome, dict):
            return str(outcome.get("reason") or outcome.get("message")
                       or outcome.get("error") or "")
        return ""

    # -------------------------------------------------------------- проба

    def _probe_run(self) -> tuple[str, bool | None]:
        """Прямой интернет без прокси (копия omarchy ``_probe_step``)."""
        if self._probe is None:
            return "проба прямого интернета не подключена (шов)", None
        try:
            answer = self._probe()
        except Exception as exc:  # noqa: BLE001 — проба не валит отчёт
            return f"проба не удалась: {type(exc).__name__}: {exc}", None
        if answer is True:
            return "прямой интернет есть", True
        if answer is False:
            return "прямой интернет не отвечает", False
        return "проверить прямой интернет не удалось", None

    # ------------------------------------------------------------ прогресс

    def _notify(self, done: int, total: int, item: dict) -> None:
        """Прогресс без риска сорвать выключение (копия tray ``_notify``).

        issue #3 ревью, W06: колбэк получает КОПИЮ записи — мутация
        переданного словаря (например, подмена ``result`` на ``ok``) не
        должна менять итог (``ok``) отчёта; отчёт считается по своим
        записям, а не по данным, которые увидел получатель прогресса.
        """
        if self._on_progress is None:
            return
        try:
            self._on_progress(done, total, dict(item))
        except Exception:  # noqa: BLE001
            pass
