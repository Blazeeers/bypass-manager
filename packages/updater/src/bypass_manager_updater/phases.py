"""Фазы транзакции обновления и допустимые переходы (план §5).

Жизненный цикл установки::

    checking → staging → draining → backed_up → switching → verifying
             → committed

При сбое на любой стадии после ``draining`` — откат::

    ... → rolling_back → rolled_back

``checking`` и ``staging`` не затрагивают действующее ядро, поэтому откат
после них не нужен. Неделимая стадия публикации — ``switching``/``verifying``:
на ней обычная отмена пользователем недоступна (см. ``committing`` у заданий
демона). Переходы проверяются явно: недопустимый переход — ошибка, а не
тихая смена фазы.
"""

from __future__ import annotations

#: Фазы транзакции обновления.
PHASE_CHECKING = "checking"
PHASE_STAGING = "staging"
PHASE_DRAINING = "draining"
PHASE_BACKED_UP = "backed_up"
PHASE_SWITCHING = "switching"
PHASE_VERIFYING = "verifying"
PHASE_COMMITTED = "committed"
PHASE_ROLLING_BACK = "rolling_back"
PHASE_ROLLED_BACK = "rolled_back"
PHASE_FAILED = "failed"

#: Все фазы.
PHASES = (PHASE_CHECKING, PHASE_STAGING, PHASE_DRAINING, PHASE_BACKED_UP,
          PHASE_SWITCHING, PHASE_VERIFYING, PHASE_COMMITTED,
          PHASE_ROLLING_BACK, PHASE_ROLLED_BACK, PHASE_FAILED)

#: Терминальные фазы (дальнейших переходов нет).
TERMINAL_PHASES = (PHASE_COMMITTED, PHASE_ROLLED_BACK, PHASE_FAILED)

#: Фазы, после которых действующее ядро затрагнуто и нужен откат.
ROLLBACK_REQUIRED_AFTER = (PHASE_DRAINING, PHASE_BACKED_UP, PHASE_SWITCHING,
                           PHASE_VERIFYING)

#: Неделимая стадия публикации: обычная отмена недоступна.
UNINTERRUPTIBLE = (PHASE_SWITCHING, PHASE_VERIFYING)

#: Допустимые переходы фаз.
TRANSITIONS: dict[str, tuple[str, ...]] = {
    PHASE_CHECKING: (PHASE_STAGING, PHASE_FAILED),
    PHASE_STAGING: (PHASE_DRAINING, PHASE_FAILED),
    PHASE_DRAINING: (PHASE_BACKED_UP, PHASE_ROLLING_BACK, PHASE_FAILED),
    PHASE_BACKED_UP: (PHASE_SWITCHING, PHASE_ROLLING_BACK, PHASE_FAILED),
    PHASE_SWITCHING: (PHASE_VERIFYING, PHASE_ROLLING_BACK),
    PHASE_VERIFYING: (PHASE_COMMITTED, PHASE_ROLLING_BACK),
    PHASE_ROLLING_BACK: (PHASE_ROLLED_BACK,),
    # Закоммиченная транзакция дальше установки не развивается, но явный
    # откат пользователя («новая версия не запускается») допустим
    # (аудит c2dbaa8, U03): committed → rolling_back → rolled_back.
    PHASE_COMMITTED: (PHASE_ROLLING_BACK,),
    PHASE_ROLLED_BACK: (),
    PHASE_FAILED: (),
}


class PhaseError(Exception):
    """Недопустимый переход фазы транзакции."""

    def __init__(self, current: str, target: str) -> None:
        super().__init__(f"недопустимый переход фазы: {current} → {target}")
        self.current = current
        self.target = target


def can_transition(current: str, target: str) -> bool:
    """Допустим ли переход ``current → target``."""
    return target in TRANSITIONS.get(current, ())


def assert_transition(current: str, target: str) -> None:
    """Проверить переход; при недопустимом — ``PhaseError``."""
    if not can_transition(current, target):
        raise PhaseError(current, target)


def needs_rollback(phase: str) -> bool:
    """Требует ли фаза отката при сбое (ядро уже затрагнуто)."""
    return phase in ROLLBACK_REQUIRED_AFTER
