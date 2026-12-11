"""Мастер первого запуска: восемь шагов и их разрешённые переходы (Ф5).

Здесь только состояние и переходы: шаги ``transfer → components → vpn →
telegram → profiles → strategy → verify → autostart → done``. Сами шаги
(перенос настроек, установка компонентов, подбор сервера, проверки,
автозапуск) выполняет вызывающий — ``api``/``jobs`` — и сообщает результат
через :func:`next`. Такое разделение позволяет тестировать мастер без сети,
подпроцессов и прав администратора.

Состояние живёт в ``state.json`` под ключом ``wizard``:

    {"needed": true, "step": "transfer", "done": [], "skipped": [],
     "done_at": 0, "snooze_until": 0}

``done`` — шаги, которые прошли; ``skipped`` — те, что пользователь пропустил.
Шаг ``strategy`` пропустить нельзя: без выбранной стратегии обход не работает,
и мастер обязан довести пользователя до неё. ``needed`` снимается только
явным :func:`finish` или прохождением последнего шага.

``snooze_until`` — до какого момента не открывать мастер автоматически
(кнопка «Позже»). Само состояние шага при этом не меняется: настройку можно
продолжить из «Настроек», а ``reset`` снимает отсрочку.

5G.2/D-058: логика FSM делегирована ядерным атомам (канонический FSM
omarchy — в ядре с 4H, поведение сверено golden-корпусом 58 кейсов;
обёртка-делегат по образцу presets 5G.2/5G.3). Ленивый импорт — паттерн 3E:
приложение не ломается на импорте без установленного ядра; ``WizardError`` —
PEP 562 ``__getattr__`` (идентичность класса с ядром — ``except`` в api.py
ловит тот же класс). Литералы ``STEPS``/``SKIPPABLE``/``SNOOZE_SECONDS`` —
прикладные константы (дрейф с ядром пиннится тестом).
"""

from __future__ import annotations

from typing import Any

__all__ = [
    "STEPS",
    "SKIPPABLE",
    "WizardError",  # noqa: F822 — PEP 562 __getattr__ (идентичность с ядром)
    "blank",
    "status",
    "next",
    "back",
    "skip",
    "finish",
    "later",
    "reset",
    "needs_run",
]


def _core():
    """Атомы FSM мастера — в ядре (канон omarchy, 4H; делегирование 5G.2/
    D-058). Ленивый импорт — паттерн 3E: приложение не ломается на импорте
    без установленного ядра; переходы без ядра всё равно не выполнимы,
    ImportError поднимется на первом вызове."""
    from bypass_manager.core.domain import wizard as core_wizard
    return core_wizard


def __getattr__(name: str) -> Any:
    # WizardError — идентичность класса с ядром (``except`` в api.py должен
    # ловить тот же класс, что поднимает ядро); модульный уровень — импорт
    # ядра сломал бы ленивость импорта.
    if name == "WizardError":
        return _core().WizardError
    raise AttributeError(f"module {__name__!r} has no attribute {name!r}")


#: Отсрочка по кнопке «Позже» — неделя. Пользователь уже настроил обход;
#: напоминать чаще нет смысла, а навязчивый экран раздражает.
SNOOZE_SECONDS = 7 * 24 * 60 * 60

#: Порядок шагов мастера (план п.30).
STEPS: tuple[str, ...] = (
    "transfer",
    "components",
    "vpn",
    "telegram",
    "profiles",
    "strategy",
    "verify",
    "autostart",
)

#: Что можно пропустить. Подбор стратегии — нельзя, остальное можно.
SKIPPABLE: tuple[str, ...] = tuple(step for step in STEPS if step != "strategy")


def blank() -> dict[str, Any]:
    """Чистое состояние мастера: первый шаг, ничего не пройдено."""
    return _core().blank()


def status(state: Any) -> dict[str, Any]:
    """Состояние мастера для панели: шаг, отчёт, признаки."""
    return _core().status(state)


def next(state: Any, step: str | None = None) -> dict[str, Any]:
    """Перейти к следующему шагу, отметив текущий пройденным.

    ``step``, если передан, должен совпадать с текущим: так панель не
    «перескочит» шаг из-за устаревшего снапшота. На ``done`` повторный
    вызов ничего не меняет.
    """
    return _core().next(state, step)


def back(state: Any, step: str | None = None) -> dict[str, Any]:
    """Вернуться на предыдущий шаг."""
    return _core().back(state, step)


def skip(state: Any, step: str | None = None) -> dict[str, Any]:
    """Пропустить шаг (``strategy`` пропустить нельзя)."""
    return _core().skip(state, step)


def finish(state: Any) -> dict[str, Any]:
    """Закрыть мастер с любого шага и снять признак «нужен мастер»."""
    return _core().finish(state)


def later(
    state: Any,
    seconds: Any = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Отложить автоматический показ мастера, не меняя шаг."""
    return _core().later(state, seconds, now)


def reset() -> dict[str, Any]:
    """Сбросить состояние мастера к чистому (снимает и отсрочку)."""
    return _core().reset()


def needs_run(
    settings: Any,
    state: Any,
    now: float | None = None,
) -> bool:
    """Нужно ли открывать мастер автоматически на этом профиле."""
    return _core().needs_run(settings, state, now)
