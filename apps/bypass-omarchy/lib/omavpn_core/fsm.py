"""Единый FSM надзора omavpn (Ф4a): только решения, без действий.

Модуль отвечает на вопрос «что делать дальше», но ничего не выполняет: нет
сети, ``subprocess``, файлов и системных вызовов. Супервизор (Ф4b) передаёт
сюда отчёты (:meth:`GuardFSM.update_health`), результаты действий
(:meth:`GuardFSM.action_result`) и тики (:meth:`GuardFSM.tick`), а взамен
получает :class:`Decision`. Время и политика тоже инъектируются — тесты идут
на подставных часах.

Состояния и дедлайны — из плана, раздел 3.3:

============  ==================================================
Состояние     Дедлайн / условие выхода
============  ==================================================
``OFF``       ничего не запущено
``CONNECTING`` старт → ``ON`` за ``connect_timeout`` (40 с), иначе ``FAILED``
``ON``        здоровье, аудит, трафик
``DEGRADED``  здоровье не ``ok``; один heal по политике
``HEALING``   одно действие за раз, ``action_timeout`` (60 с), весь heal
              не дольше ``heal_window`` (180 с)
``STOPPING``  остановка за ``stop_timeout`` (15 с), затем ``OFF``
``FAILED``    старт/heal не удался; повтор только после ``backoff_until``
============  ==================================================

Правила, перенесённые из поведения ``bin/omavpn-guard`` (сам bash не трогаем):

* heal — только по свежему отчёту (``now - checked_at < 2*health_minutes``);
* не чаще ``heal_min_gap_bad`` (10 мин) в болезни и ``heal_min_gap_ok``
  (45 мин) в норме;
* после трёх неудач подряд — смена сервера, кулдаун 10 мин; успех сбрасывает
  счётчик;
* неудача — экспоненциальный backoff с потолком (в guard это ``mark_fail``:
  ``900 * 2**(s-3)``, потолок 3600 с; здесь база — ``heal_min_gap_bad``,
  чтобы первый повтор не был раньше обычного интервала);
* маршрутные изменения — не событие FSM: такого входа нет вовсе, поэтому
  аудит/смена маршрутов физически не могут вызвать перезапуск туннеля;
* нужны права — только ``Decision(kind="needs_privileges")``, никакого
  ``pkexec`` из фонового цикла;
* ``desired="off"`` — ``STOPPING`` → ``OFF``, heal не рассматривается.
"""

from __future__ import annotations

import time
from dataclasses import dataclass
from typing import Callable

__all__ = [
    "OFF",
    "CONNECTING",
    "ON",
    "DEGRADED",
    "HEALING",
    "STOPPING",
    "FAILED",
    "STATES",
    "HEALTH_LEVELS",
    "ACTION_KINDS",
    "DECISION_KINDS",
    "Decision",
    "GuardPolicy",
    "GuardFSM",
]

OFF = "OFF"
CONNECTING = "CONNECTING"
ON = "ON"
DEGRADED = "DEGRADED"
HEALING = "HEALING"
STOPPING = "STOPPING"
FAILED = "FAILED"

STATES = (OFF, CONNECTING, ON, DEGRADED, HEALING, STOPPING, FAILED)

#: Уровни отчёта здоровья. ``unknown`` — данных нет, лечить не по чему.
HEALTH_LEVELS = ("ok", "degraded", "down", "unknown")

#: Виды действий, результаты которых принимает :meth:`GuardFSM.action_result`.
ACTION_KINDS = ("start", "stop", "heal", "switch_server")

#: Что FSM может попросить сделать. ``None`` — действий не требуется.
DECISION_KINDS = (None, *ACTION_KINDS, "needs_privileges")

_HEALTH_ALIASES = {
    "warn": "degraded",
    # Штатный подбор стратегии zapret — не болезнь: лечить нечего, бар не желтеет.
    "tuning": "ok",
    "bad": "down",
    "error": "down",
    "fail": "down",
    "idle": "unknown",
}
_KIND_ALIASES = {"switch": "switch_server"}
_DESIRED = ("on", "off")


@dataclass(frozen=True)
class Decision:
    """Что делать дальше. Действие выполняет супервизор, не FSM."""

    kind: str | None
    reason: str = ""
    #: Абсолютное время, к которому действие обязано завершиться.
    deadline: float | None = None

    def __bool__(self) -> bool:
        return self.kind is not None


@dataclass(frozen=True)
class GuardPolicy:
    """Пороги FSM. Значения по умолчанию — из плана 3.3 и guard."""

    #: `CONNECTING` → `ON`/`FAILED`.
    connect_timeout: float = 40.0
    #: Одно heal-действие не дольше этого.
    action_timeout: float = 60.0
    #: Весь heal-цикл не дольше этого (страховка поверх `action_timeout`).
    heal_window: float = 180.0
    #: `STOPPING` → `OFF`.
    stop_timeout: float = 15.0
    #: Период health-проб; отчёт старше `2 * health_minutes` не лечим.
    health_minutes: float = 10.0
    #: Минимальный интервал между heal в болезни (guard `HEAL_MIN_GAP` 600 с).
    heal_min_gap_bad: float = 600.0
    #: Минимальный интервал между heal в норме (`HEAL_MIN_GAP_OK` 2700 с).
    heal_min_gap_ok: float = 2700.0
    #: База экспоненциального backoff после неудачи.
    backoff_base: float = 600.0
    backoff_factor: float = 2.0
    #: Потолок паузы (guard `MAX_BACKOFF` 3600 с).
    backoff_cap: float = 3600.0
    #: После стольких неудач подряд меняем сервер, а не лечим заново.
    switch_after: int = 3
    #: Кулдаун смены сервера после попытки.
    switch_cooldown: float = 600.0

    def freshness(self) -> float:
        """Насколько старым может быть отчёт, чтобы по нему лечить.

        ``health_minutes`` задан в минутах, поэтому переводим в секунды:
        при 10 минутах отчёт живёт 1200 с.
        """
        return 2.0 * self.health_minutes * 60.0

    def heal_gap(self, level: str) -> float:
        """Минимальный интервал heal для текущего уровня здоровья."""
        return self.heal_min_gap_ok if level == "ok" else self.heal_min_gap_bad

    def backoff_delay(self, streak: int) -> float:
        """Пауза после ``streak`` неудач: экспонента с потолком.

        ``600, 1200, 2400, 3600, 3600…`` при умолчаниях. Первый повтор не
        раньше обычного интервала болезни, дальше — реже, но не бесконечно.
        """
        step = max(int(streak), 1) - 1
        delay = self.backoff_base * (self.backoff_factor ** step)
        return min(float(delay), self.backoff_cap)


def _normalize_health(level: str) -> str:
    value = str(level or "").strip().lower()
    value = _HEALTH_ALIASES.get(value, value)
    return value if value in HEALTH_LEVELS else "unknown"


def _normalize_kind(kind: str) -> str:
    value = str(kind or "").strip().lower()
    return _KIND_ALIASES.get(value, value)


class GuardFSM:
    """Детерминированная машина состояний надзора.

    Все методы чистые в смысле побочных эффектов: меняют только поля самого
    объекта и возвращают :class:`Decision`. Никаких файлов, процессов и сети.
    """

    def __init__(
        self,
        *,
        desired: str = "on",
        policy: GuardPolicy | None = None,
        clock: Callable[[], float] | None = None,
        switch_enabled: bool = True,
        heal_enabled: bool = True,
        dry_run: bool = False,
    ) -> None:
        want = str(desired or "").strip().lower()
        if want not in _DESIRED:
            raise ValueError(f"desired должен быть on/off, получено {desired!r}")
        self.policy = policy or GuardPolicy()
        self._clock = clock or time.time
        now = float(self._clock())

        self.desired = want
        self.state = OFF
        self.since = now

        self.fail_streak = 0
        self.last_heal_at = 0.0
        self.last_switch_at = 0.0
        self.backoff_until = 0.0
        self.heal_started = 0.0

        #: Какое действие выдано и ждёт результата (``""`` — ничего не ждём).
        self.pending_action = ""
        self.action_deadline = 0.0

        self.health_level = "unknown"
        self.health_checked_at = 0.0

        self.heal_attempts = 0
        self.heal_failures = 0
        self.connects = 0
        self.switches = 0

        self.switch_enabled = bool(switch_enabled)
        #: `settings.autoheal=false` выключает только heal/switch, не start/stop.
        self.heal_enabled = bool(heal_enabled)
        #: Наблюдатель: решения выдаются, но дедлайны и счётчики действий не
        #: взводятся — в dry-run за ними никто не приходит с результатом.
        self.dry_run = bool(dry_run)
        self.needs_privileges = False
        self.privileges_reason = ""

        self.last_reason = ""
        self.last_error = ""

    # -- служебное --------------------------------------------------------

    def now(self) -> float:
        """Текущее время по часам FSM (для супервизора после долгого действия)."""
        return float(self._clock())

    def _now(self, now: float | None) -> float:
        return float(now) if now is not None else float(self._clock())

    def _fresh(self, now: float) -> bool:
        """Свежий ли последний отчёт здоровья (план 3.3, инвариант 3)."""
        if self.health_checked_at <= 0:
            return False
        return (now - self.health_checked_at) < self.policy.freshness()

    def _enter(
        self,
        state: str,
        now: float,
        *,
        deadline: float = 0.0,
        pending: str = "",
    ) -> None:
        self.state = state
        self.since = now
        self.action_deadline = deadline
        self.pending_action = pending

    def _say(self, kind: str | None, reason: str, deadline: float | None = None) -> Decision:
        self.last_reason = reason
        return Decision(kind=kind, reason=reason, deadline=deadline)

    def _fail(self, reason: str, now: float, state_after: str) -> Decision:
        """Зафиксировать неудачу: streak, backoff, состояние, без действия."""
        self.fail_streak += 1
        delay = self.policy.backoff_delay(self.fail_streak)
        self.backoff_until = now + delay
        self.last_error = reason
        self.heal_started = 0.0
        self._enter(state_after, now)
        return self._say(
            None,
            f"{reason}; пауза {delay:.0f} с (неудач подряд: {self.fail_streak})",
        )

    def _start_connect(self, now: float) -> Decision:
        if self.needs_privileges:
            return self._say(
                "needs_privileges",
                self.privileges_reason or "для запуска нужны права (cap_net_admin)",
            )
        if self.dry_run:
            # Наблюдение: решение показываем, но CONNECTING с дедлайном не
            # взводим — результата действия в dry-run не будет.
            return self._say("start", "dry-run: старт не выполняется")
        self.connects += 1
        deadline = now + self.policy.connect_timeout
        self._enter(CONNECTING, now, deadline=deadline, pending="start")
        return self._say("start", "поднимаю туннель", deadline)

    def _start_stop(self, now: float) -> Decision:
        if self.dry_run:
            return self._say("stop", "dry-run: остановка не выполняется")
        deadline = now + self.policy.stop_timeout
        self._enter(STOPPING, now, deadline=deadline, pending="stop")
        return self._say("stop", "останавливаю туннель", deadline)

    def _maybe_heal(self, now: float) -> Decision:
        """Решить, можно ли лечить сейчас, и чем именно (heal/switch)."""
        if not self.heal_enabled:
            return self._say(None, "автолечение выключено в настройках")
        if self.health_level not in ("down", "degraded"):
            # ``update_health("unknown")`` мог не менять состояние (осталось
            # DEGRADED после прошлой неудачи), но лечить по «нет данных» нельзя.
            return self._say(None, "уровень здоровья не требует лечения")
        if not self._fresh(now):
            return self._say(None, "отчёт устарел — heal не запускается")

        if now < self.backoff_until:
            left = self.backoff_until - now
            return self._say(None, f"пауза после неудач: ещё {left:.0f} с")

        gap = self.policy.heal_gap(self.health_level)
        # Флаг «heal уже был» — счётчики, а не `last_heal_at > 0`: на подставных
        # часах, начинающихся с нуля, метка 0 не должна отключать gap.
        if (self.heal_attempts > 0 or self.switches > 0) and (
            now - self.last_heal_at
        ) < gap:
            left = gap - (now - self.last_heal_at)
            return self._say(None, f"heal не чаще раза в {gap:.0f} с: ещё {left:.0f} с")

        if self.needs_privileges:
            # В автоцикле pkexec не зовём: человек нажимает кнопку.
            return self._say(
                "needs_privileges",
                self.privileges_reason or "для лечения нужны права",
            )

        if self.dry_run:
            # План показываем, но ни счётчики, ни HEALING не трогаем: действия
            # не будет, и «зависший heal» здесь был бы выдумкой.
            if self.fail_streak >= self.policy.switch_after and self.switch_enabled:
                return self._say(
                    "switch_server",
                    "dry-run: смена сервера не выполняется",
                )
            return self._say("heal", "dry-run: лечение не выполняется")

        if self.fail_streak >= self.policy.switch_after and self.switch_enabled:
            if self.switches > 0 and (
                now - self.last_switch_at
            ) < self.policy.switch_cooldown:
                left = self.policy.switch_cooldown - (now - self.last_switch_at)
                return self._say(None, f"кулдаун смены сервера: ещё {left:.0f} с")
            # Метку ставим в момент решения: даже неудачная попытка не должна
            # повторяться чаще кулдауна.
            self.last_switch_at = now
            self.last_heal_at = now
            self.heal_started = now
            self.switches += 1
            deadline = now + self.policy.action_timeout
            self._enter(HEALING, now, deadline=deadline, pending="switch_server")
            return self._say(
                "switch_server",
                f"неудач подряд: {self.fail_streak} — меняю сервер",
                deadline,
            )

        self.last_heal_at = now
        self.heal_started = now
        self.heal_attempts += 1
        deadline = now + self.policy.action_timeout
        self._enter(HEALING, now, deadline=deadline, pending="heal")
        return self._say("heal", "лечу обход/туннель одним действием", deadline)

    # -- входы ------------------------------------------------------------

    def set_desired(self, desired: str, now: float | None = None) -> Decision:
        """Заявка пользователя ``on``/``off``. ``auto`` приводится заранее."""
        now = self._now(now)
        want = str(desired or "").strip().lower()
        if want not in _DESIRED:
            raise ValueError(f"desired должен быть on/off, получено {desired!r}")
        self.desired = want

        if want == "off":
            if self.state == OFF:
                return self._say(None, "уже выключено")
            if self.state == STOPPING:
                return self._say(None, "остановка уже идёт")
            # Никаких heal при желании off — только остановка.
            self.backoff_until = 0.0
            return self._start_stop(now)

        if self.state == OFF:
            return self._start_connect(now)
        if self.state == FAILED and now >= self.backoff_until:
            return self._start_connect(now)
        return self._say(None, "намерение включить уже учтено")

    def adopt_running(self, now: float | None = None) -> Decision:
        """Признать уже поднятый туннель: ``OFF`` → ``ON`` без действия.

        Нужно при старте агента: ``omavpn on`` всегда делает ``off`` + ``on``,
        поэтому выдавать ``start`` поверх работающего туннеля нельзя — это
        лишний обрыв. Состояние меняем только из ``OFF``; всё остальное уже
        отражает реальность или идёт своим ходом.
        """
        now = self._now(now)
        if self.state != OFF:
            return self._say(None, "состояние уже не OFF — усыновление не нужно")
        self._enter(ON, now)
        return self._say(None, "туннель уже работает — беру под надзор без рестарта")

    def update_health(
        self,
        level: str,
        checked_at: float | None = None,
        now: float | None = None,
    ) -> Decision:
        """Принять отчёт здоровья и, если можно, выдать heal-решение."""
        now = self._now(now)
        value = _normalize_health(level)
        self.health_level = value
        self.health_checked_at = float(checked_at) if checked_at is not None else now

        if self.desired == "off":
            return self._say(None, "намерение off — heal не рассматривается")
        if self.state in (OFF, CONNECTING, STOPPING):
            return self._say(None, "туннель не в рабочем состоянии — отчёт отложен")

        if value == "ok":
            # Здоровье вернулось само — из DEGRADED обратно в ON, heal не нужен.
            if self.state == DEGRADED:
                self._enter(ON, now)
                return self._say(None, "здоровье восстановилось само")
            return self._say(None, "отчёт ok")

        if value == "unknown":
            return self._say(None, "уровень неизвестен — лечить не по чему")

        if not self._fresh(now):
            # Показываем деградацию, но по старому отчёту не лечим.
            if self.state == ON:
                self._enter(DEGRADED, now)
            return self._say(None, "отчёт устарел — heal не запускается")

        if self.state == HEALING:
            return self._say(None, "heal уже идёт")
        if self.state == FAILED:
            return self._say(None, "состояние FAILED — жду backoff")
        if self.state == ON:
            self._enter(DEGRADED, now)
        return self._maybe_heal(now)

    def action_result(
        self,
        kind: str,
        ok: bool,
        now: float | None = None,
    ) -> Decision:
        """Результат выданного действия. Чужие/поздние результаты игнорируются."""
        now = self._now(now)
        action = _normalize_kind(kind)
        if action not in ACTION_KINDS:
            raise ValueError(f"неизвестное действие: {kind!r}")
        if not self.pending_action:
            return self._say(None, f"результат {action} не ожидался")
        if action != self.pending_action:
            return self._say(
                None,
                f"ждём {self.pending_action}, пришёл результат {action}",
            )

        self.pending_action = ""
        self.action_deadline = 0.0

        if action == "start":
            if ok:
                self.fail_streak = 0
                self.backoff_until = 0.0
                self._enter(ON, now)
                return self._say(None, "туннель поднят")
            return self._fail("старт не удался", now, FAILED)

        if action == "stop":
            if ok:
                self._enter(OFF, now)
                return self._say(None, "туннель остановлен")
            return self._fail("остановка не удалась", now, FAILED)

        if action == "heal":
            if ok:
                self.fail_streak = 0
                self.backoff_until = 0.0
                self.heal_started = 0.0
                self._enter(ON, now)
                return self._say(None, "лечение помогло")
            self.heal_failures += 1
            return self._fail("лечение не помогло", now, DEGRADED)

        # switch_server
        if ok:
            self.fail_streak = 0
            self.heal_failures = 0
            self.backoff_until = 0.0
            self.heal_started = 0.0
            self._enter(ON, now)
            return self._say(None, "сервер сменён, счётчик неудач сброшен")
        self.heal_failures += 1
        return self._fail("смена сервера не помогла", now, FAILED)

    def set_privileges_required(self, required: bool, reason: str = "") -> None:
        """Отметить, что действия требуют прав; pkexec FSM не вызывает."""
        self.needs_privileges = bool(required)
        self.privileges_reason = str(reason or "") if required else ""

    def set_heal_enabled(self, enabled: bool) -> None:
        """Включить/выключить heal-решения (``settings.autoheal``)."""
        self.heal_enabled = bool(enabled)

    def tick(self, now: float | None = None) -> Decision:
        """Проверить дедлайны и выдать следующее действие, если пора."""
        now = self._now(now)

        if self.dry_run and self.state in (CONNECTING, STOPPING, HEALING):
            # Наблюдатель не считает собственное бездействие зависанием.
            return self._say(None, "dry-run: дедлайны действий не отслеживаются")

        if self.state == CONNECTING:
            if now >= self.action_deadline:
                return self._fail(
                    f"CONNECTING не уложился в {self.policy.connect_timeout:.0f} с",
                    now,
                    FAILED,
                )
            return self._say(None, "подключение идёт")

        if self.state == STOPPING:
            if now >= self.action_deadline:
                # Остановка зависла: дальше только OFF, heal и так запрещён.
                self.last_error = f"STOPPING не уложился в {self.policy.stop_timeout:.0f} с"
                self._enter(OFF, now)
                return self._say(None, "остановка не подтвердилась — считаю OFF")
            return self._say(None, "остановка идёт")

        if self.state == HEALING:
            if self.heal_started > 0 and (now - self.heal_started) >= self.policy.heal_window:
                return self._fail(
                    f"heal превысил {self.policy.heal_window:.0f} с",
                    now,
                    FAILED,
                )
            if now >= self.action_deadline:
                self.heal_failures += 1
                return self._fail(
                    f"heal-действие зависло (>{self.policy.action_timeout:.0f} с)",
                    now,
                    DEGRADED,
                )
            return self._say(None, "heal идёт")

        if self.state == FAILED:
            if now < self.backoff_until:
                return self._say(
                    None,
                    f"backoff: ещё {self.backoff_until - now:.0f} с",
                )
            if self.desired == "off":
                return self._start_stop(now)
            return self._start_connect(now)

        if self.state == DEGRADED:
            if self.desired == "off":
                return self._start_stop(now)
            return self._maybe_heal(now)

        if self.state == OFF:
            if self.desired != "on":
                return self._say(None, "выключено")
            if now < self.backoff_until:
                return self._say(None, f"backoff: ещё {self.backoff_until - now:.0f} с")
            return self._start_connect(now)

        # ON: ни heal, ни перезапуска. Маршрутные события сюда не входят.
        return self._say(None, "в норме")

    # -- снимок для state.json -------------------------------------------

    def to_state_dict(self, now: float | None = None) -> dict:
        """Поля FSM для ``state.json`` (плоский JSON-совместимый словарь)."""
        return {
            "state": self.state,
            "desired": self.desired,
            "since": float(self.since),
            "fail_streak": int(self.fail_streak),
            "last_heal_at": float(self.last_heal_at),
            "last_switch_at": float(self.last_switch_at),
            "backoff_until": float(self.backoff_until),
            "heal_started": float(self.heal_started),
            "pending_action": self.pending_action or None,
            "deadline": float(self.action_deadline) if self.action_deadline else None,
            "health": {
                "level": self.health_level,
                "checked_at": float(self.health_checked_at),
                "fresh": self._fresh(self._now(now)),
            },
            "counters": {
                "connects": int(self.connects),
                "heal_attempts": int(self.heal_attempts),
                "heal_failures": int(self.heal_failures),
                "switches": int(self.switches),
            },
            "heal_enabled": bool(self.heal_enabled),
            "needs_privileges": bool(self.needs_privileges),
            "reason": self.last_reason,
            "error": self.last_error,
        }
