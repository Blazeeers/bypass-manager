"""Мастер первого запуска: конечный автомат шагов установки.

Здесь только переходы и их проверка: шаги ``transfer → components → vpn →
telegram → profiles → strategy → verify → autostart → done``. Сами шаги
(скачивание, подбор стратегии, проверки, автозапуск) выполняет вызывающий —
``api``/``jobs`` — и сообщает результат через :meth:`Wizard.advance`. Такое
разделение позволяет тестировать логику без сети и UAC.

Состояние живёт в ``state.json`` под ключом ``wizard``:

    {"schema": 2, "step": "transfer|components|vpn|telegram|profiles|strategy|
     verify|autostart|done|failed:<шаг>", "done_at": <время>,
     "skipped": [...], "results": {шаг: результат}, "notes": {шаг: текст}}

Схема 1 (старые установки) читается как есть: имена шагов ``components``,
``strategy``, ``verify``, ``autostart`` совпадают с новым кортежем, шаг и
результаты не сбрасываются, ``skipped`` чистится по новому списку, а
отсутствующие шаги в него не добавляются.
"""

from __future__ import annotations

from . import zapret_core

#: Порядок шагов мастера.
STEPS = ("transfer", "components", "vpn", "telegram", "profiles",
         "strategy", "verify", "autostart")

#: Что можно пропустить: подбор стратегии — нельзя, остальное можно.
SKIPPABLE = tuple(step for step in STEPS if step != "strategy")

SCHEMA = 2


def _core():
    """Атомы tray-мастера — в ядре (4J/5F: побайтовые копии сверены с
    вендоренным оригиналом живым сравнением). Ленивый импорт — паттерн 3E:
    приложение не ломается на импорте без установленного ядра; переходы без
    ядра всё равно не выполнимы, ImportError поднимется на первом вызове."""
    from bypass_manager.core.domain import wizard as core_wizard
    return core_wizard


def is_done(state: dict | None) -> bool:
    """Мастер пройден полностью."""
    return _core().tray_is_done(state)


def needs_run(state: dict | None, cfg: dict | None = None) -> bool:
    """Нужен ли мастер: он не пройден или компоненты не установлены.

    Даже при пройденном мастере отсутствие zapret/tg-ws-proxy (например,
    пользователь удалил папку) снова зовёт мастер: без них обход не работает.
    Засчитывается только ядро 2.0: старая 1.x — это ещё не рабочий обход.
    """
    if not is_done(state):
        return True
    try:
        from . import components

        installed = components.installed(cfg)
    except Exception:  # noqa: BLE001
        return True
    return not (installed.get("zapret") and installed.get("tgws")
                and installed.get("zapret_core") == zapret_core.CORE_V2)


class Wizard:
    """Состояние мастера и разрешённые переходы."""

    def __init__(self, data: dict | None = None) -> None:
        self.data = self._normalise(data)

    @staticmethod
    def _normalise(data: dict | None) -> dict:
        """Нормализация сохранённого состояния к схеме 2 (копия логики —
        ядро ``tray_normalise``; 4J/5F). Имена шагов схемы 1 есть в новом
        кортеже: шаг находится по имени, поэтому его индекс пересчитывается
        по ``STEPS``, а пройденное не рвётся."""
        return _core().tray_normalise(data)

    @classmethod
    def load(cls, state: dict | None) -> "Wizard":
        """Создать мастер из ``state.json`` (ключ ``wizard``) или его среза."""
        if isinstance(state, dict) and isinstance(state.get("wizard"), dict):
            raw = state["wizard"]
        else:
            raw = state
        return cls(raw)

    def current_step(self) -> str:
        """Текущий шаг без отметки ``failed:`` (копия логики — ядро, 4J/5F)."""
        return _core().tray_current_step(self.data)

    def to_state(self) -> dict:
        """Срез для записи: ``{"wizard": {...}}`` — смёржить в state.json."""
        return _core().tray_to_state(self.data)

    def can_back(self) -> bool:
        """Есть ли предыдущий шаг: с первого и с ``done`` — нет."""
        return _core().tray_can_back(self.data)

    def can_next(self) -> bool:
        """Есть ли следующий шаг; последний закрывает «Завершить»."""
        return _core().tray_can_next(self.data)

    def set_result(self, step, payload) -> str:
        """Запомнить результат шага, не двигая мастер (для шагов без перехода)."""
        return _core().tray_set_result(self.data, step, payload)

    def note(self, step, text) -> str:
        """Заметка шага для UI: чем закончился, что осталось."""
        return _core().tray_note(self.data, step, text)

    def reset(self) -> str:
        """Начать мастер заново: шаг, результаты, пропуски и заметки — пустые.

        Ядерный ``tray_reset`` затирает состояние на месте (оригинал заменял
        словарь новым): для класса это одно и то же — ``data`` живёт только
        внутри мастера, наружу уходит копия ``to_state``.
        """
        return _core().tray_reset(self.data)

    def advance(self, result=None) -> str:
        """Шаг пройден: запомнить результат и перейти дальше.

        Повторный вызов на ``done`` ничего не меняет. После неудачи
        (``failed:<шаг>``) успешный вызов стирает отметку и идёт дальше.
        """
        return _core().tray_advance(self.data, result)

    def next(self) -> str:
        """Перейти к следующему шагу, ничего не устанавливая («Далее»).

        Установку и подбор по-прежнему делает вызывающий; этот переход нужен,
        когда компоненты уже актуальны и повторная установка не требуется.
        """
        return _core().tray_next(self.data)

    def back(self) -> str:
        """Вернуться на предыдущий шаг; с первого шага и с ``done`` — отказ."""
        return _core().tray_back(self.data)

    def fail(self, step: str, error: str = "") -> str:
        """Шаг не удался: отметить ``failed:<шаг>`` и запомнить причину."""
        return _core().tray_fail(self.data, step, error)

    def clear_failure(self) -> str:
        """Снять отметку ``failed:``, оставшись на том же шаге.

        Нужна повторной проверке: новый прогон доказывает, что шаг жив, и
        «Далее» снова должна работать без обязательного «Назад».
        """
        return _core().tray_clear_failure(self.data)

    def skip(self, step: str | None = None) -> str:
        """Пропустить шаг. Подбор стратегии пропускать нельзя."""
        return _core().tray_skip(self.data, step)
