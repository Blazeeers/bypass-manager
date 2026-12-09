"""Мастер настройки — чистый FSM (PLAN.md фаза 4, подшаг 4H, D-037).

База — ``lib/omavpn_core/wizard.py`` bypass-omarchy 4.1.2 (канонический
функціональный FSM: PLAN §3 — ``core/domain/wizard`` «FSM-мастер»). Состояние
мастера — словарь ``{needed, step, done[], skipped[], done_at,
snooze_until}``; переходы (``next``/``back``/``skip``/``finish``/``later``/
``reset``) чистые над состоянием.

Шов Clock: omarchy ``_advance``/``finish`` ставят ``done_at = time.time()``;
ядро принимает ``now`` параметром (порт Clock — приложение передаёт время;
``later``/``needs_run`` шов уже имели в оригинале). При ``now=None`` —
``time.time()`` (поведение как в оригинале).

Расхождение сторон (D-037, не унифицировано): tray-мастер — класс ``Wizard``
с ДРУГОЙ моделью состояния (``{schema, step, done_at, skipped[], results{},
notes{}}`` — без ``needed``/``done[]``/``snooze_until``) и прикладным
``needs_run`` (проверка установки компонентов — I/O). Общий словарь шагов
(``STEPS``/``SKIPPABLE`` — 8 шагов онбординга). Ядро несёт канонический
omarchy-FSM; tray-сторона — чистые хелперы ``tray_is_done``/``tray_steps``
здесь; унификация API/модели — фаза 5+.
"""

from __future__ import annotations

import copy
import time
from typing import Any

#: Шаги мастера онбординга (общий словарь сторон; копия omarchy ``STEPS``).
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

#: Отложить показ на неделю (копия omarchy ``SNOOZE_SECONDS``).
SNOOZE_SECONDS = 7 * 24 * 60 * 60

_DONE = "done"

#: Минимум/максимум отложения (секунды) — копия omarchy ``later``.
_MIN_SNOOZE = 60.0
_MAX_SNOOZE = float(365 * 24 * 60 * 60)


class WizardError(ValueError):
    """Недопустимый переход мастера (копия omarchy ``WizardError``)."""


def blank() -> dict[str, Any]:
    """Чистое состояние мастера: первый шаг, ничего не пройдено."""
    return {
        "needed": True,
        "step": STEPS[0],
        "done": [],
        "skipped": [],
        "done_at": 0,
        "snooze_until": 0,
    }


def _number(value: Any) -> float:
    if isinstance(value, bool):
        return 0.0
    try:
        return max(0.0, float(value))
    except (TypeError, ValueError):
        return 0.0


def normalise(raw: Any) -> dict[str, Any]:
    """Привести сохранённое состояние к полному набору ключей.

    Копия omarchy ``_normalise`` (публичное имя). Умолчания старше этого
    модуля: в них нет ``done``/``skipped``. Недостающее добавляем, мусор
    отбрасываем, но шаг и отметку о завершении не сбрасываем — иначе
    обновление пакета снова звало бы мастер у всех.
    """
    base = blank()
    if not isinstance(raw, dict):
        return base

    step = str(raw.get("step") or "")
    if step == _DONE or step in STEPS:
        base["step"] = step
    needed = raw.get("needed")
    if isinstance(needed, bool):
        base["needed"] = needed

    done = raw.get("done")
    if isinstance(done, (list, tuple)):
        base["done"] = list(dict.fromkeys(
            str(item) for item in done if str(item) in STEPS))
    skipped = raw.get("skipped")
    if isinstance(skipped, (list, tuple)):
        base["skipped"] = list(
            dict.fromkeys(str(item) for item in skipped
                          if str(item) in SKIPPABLE)
        )
    base["done_at"] = _number(raw.get("done_at"))
    base["snooze_until"] = _number(raw.get("snooze_until"))
    return base


def _wizard(state: Any) -> dict[str, Any]:
    """Нормализованный ``state["wizard"]``; создаётся при отсутствии."""
    if not isinstance(state, dict):
        raise WizardError("состояние должно быть объектом")
    data = normalise(state.get("wizard"))
    state["wizard"] = data
    return data


def report(data: dict[str, Any]) -> dict[str, Any]:
    """Срез мастера для ответа API: шаг, прогресс и что можно нажимать.

    Копия omarchy ``_report`` (публичное имя).
    """
    current = data["step"]
    index = STEPS.index(current) if current in STEPS else len(STEPS)
    return {
        "ok": True,
        "wizard": copy.deepcopy(data),
        "step": current,
        "index": index,
        "total": len(STEPS),
        "steps": list(STEPS),
        "done": list(data["done"]),
        "skipped": list(data["skipped"]),
        "done_at": data["done_at"],
        "snooze_until": data["snooze_until"],
        "needed": bool(data["needed"]),
        "finished": current == _DONE,
        "can_back": current in STEPS and index > 0,
        "can_next": current in STEPS and index < len(STEPS) - 1,
    }


def status(state: Any) -> dict[str, Any]:
    """Текущий шаг, прогресс и доступные кнопки. Только чтение по смыслу."""
    return report(_wizard(state))


def _advance(data: dict[str, Any], now: float | None = None) -> None:
    """Шаг пройден: отметить и перейти к следующему (последний — ``done``).

    Шов Clock: ``done_at`` — ``now`` (порт Clock), при ``None`` — ``time
    .time()`` (поведение оригинала).
    """
    current = data["step"]
    if current not in STEPS:
        return
    if current not in data["done"]:
        data["done"].append(current)
    index = STEPS.index(current)
    if index + 1 < len(STEPS):
        data["step"] = STEPS[index + 1]
    else:
        data["step"] = _DONE
        data["needed"] = False
        data["done_at"] = time.time() if now is None else now


def next(state: Any, step: str | None = None,
         now: float | None = None) -> dict[str, Any]:
    """Перейти к следующему шагу, отметив текущий пройденным.

    Копия omarchy ``next`` + шов Clock ``now``. ``step``, если передан,
    должен совпадать с текущим: так панель не «перескочит» шаг из-за
    устаревшего снапшота. На ``done`` повторный вызов ничего не меняет.
    """
    data = _wizard(state)
    data["snooze_until"] = 0.0
    current = data["step"]
    if step is not None and str(step) != current:
        raise WizardError(f"сейчас шаг «{current}», а не «{step}»")
    if current == _DONE:
        return report(data)
    if current not in STEPS:
        data["step"] = STEPS[0]
        return report(data)
    _advance(data, now)
    return report(data)


def back(state: Any, step: str | None = None) -> dict[str, Any]:
    """Вернуться на предыдущий шаг; с первого и с ``done`` — отказ.

    Копия omarchy ``back``. Завершённый мастер назад не открывается: для
    повторного прохождения есть :func:`reset`.
    """
    data = _wizard(state)
    data["snooze_until"] = 0.0
    current = data["step"]
    if step is not None and str(step) != current:
        raise WizardError(f"сейчас шаг «{current}», а не «{step}»")
    if current == _DONE:
        raise WizardError("мастер уже завершён")
    if current not in STEPS:
        raise WizardError(f"неизвестный шаг мастера: {current!r}")
    index = STEPS.index(current)
    if index == 0:
        raise WizardError("это первый шаг мастера")
    data["step"] = STEPS[index - 1]
    return report(data)


def skip(state: Any, step: str | None = None,
         now: float | None = None) -> dict[str, Any]:
    """Пропустить текущий шаг. Подбор стратегии пропускать нельзя.

    Копия omarchy ``skip`` + шов Clock ``now``. Пропуск фиксируется в
    ``skipped`` и сразу двигает мастер дальше. В ``done`` пропущенный шаг
    не попадает.
    """
    data = _wizard(state)
    data["snooze_until"] = 0.0
    current = data["step"]
    name = current if step is None else str(step)
    if name != current:
        raise WizardError(f"сейчас шаг «{current}», а не «{name}»")
    if name not in STEPS:
        raise WizardError(f"неизвестный шаг мастера: {name!r}")
    if name not in SKIPPABLE:
        raise WizardError(f"шаг «{name}» пропустить нельзя")
    if name not in data["skipped"]:
        data["skipped"].append(name)
    _advance(data, now)
    if name in data["done"]:
        data["done"].remove(name)
    return report(data)


def finish(state: Any, now: float | None = None) -> dict[str, Any]:
    """Закрыть мастер с любого шага и снять признак «нужен мастер».

    Копия omarchy ``finish`` + шов Clock ``now`` (``done_at``).
    """
    data = _wizard(state)
    data["step"] = _DONE
    data["needed"] = False
    data["done_at"] = time.time() if now is None else now
    data["snooze_until"] = 0.0
    return report(data)


def later(state: Any, seconds: Any = None,
          now: float | None = None) -> dict[str, Any]:
    """Отложить автоматический показ мастера, не меняя шаг.

    Копия omarchy ``later`` (шов ``now`` уже был в оригинале). Отметка в
    состоянии переживает перезапуск; :func:`reset` и :func:`finish` её
    снимают.
    """
    data = _wizard(state)
    delay = _number(seconds) if seconds is not None else 0.0
    if delay <= 0:
        delay = float(SNOOZE_SECONDS)
    delay = max(_MIN_SNOOZE, min(_MAX_SNOOZE, delay))
    moment = time.time() if now is None else float(now)
    data["snooze_until"] = moment + delay
    return report(data)


def reset() -> dict[str, Any]:
    """Чистое состояние мастера для повторного прохождения."""
    return blank()


def configured(state: Any, settings: Any) -> bool:
    """У профиля уже есть рабочая настройка — мастер не надо звать сам.

    Копия omarchy ``_configured`` (публичное имя). Признаки намеренные и
    дешёвые: включённый профиль маршрутов или живой VPN-профиль в снапшоте.
    """
    cfg = settings if isinstance(settings, dict) else {}
    profiles = cfg.get("profiles")
    if isinstance(profiles, list):
        for profile in profiles:
            if isinstance(profile, dict) and profile.get("enabled") is True:
                return True
    snapshot = state if isinstance(state, dict) else {}
    vpn = snapshot.get("vpn")
    if isinstance(vpn, dict):
        if str(vpn.get("profile_name") or "").strip():
            return True
        if str(vpn.get("state") or "").strip() == "on":
            return True
    return False


def needs_run(settings: Any, state: Any,
              now: float | None = None) -> bool:
    """Нужно ли открывать мастер автоматически на этом профиле.

    Копия omarchy ``needs_run`` (шов ``now`` уже был в оригинале). Да, если
    состояния нет вовсе или профиль ещё пуст. Нет, если: пользователь
    отложил показ («Позже»), мастер уже завершён или обход уже настроен.
    """
    raw = state.get("wizard") if isinstance(state, dict) else None
    if not isinstance(raw, dict):
        return True
    data = normalise(raw)
    moment = time.time() if now is None else float(now)
    if data["snooze_until"] > moment:
        return False
    if data["step"] == _DONE and not data["needed"]:
        # Завершённый мастер на пустом профиле снова уместен: настроек нет,
        # значит пользователю нечего было сохранять (или файл потерян).
        return settings is None or (isinstance(settings, dict) and not settings)
    return not configured(state, settings)


# ---- tray-сторона: чистый хелпер (D-037) -----------------------------------
#
# Tray-мастер — класс ``Wizard`` с ДРУГОЙ моделью состояния (schema/results/
# notes) и своей нормализацией (``failed:<step>``, schema 1→2); унификация
# API/модели и tray-переходы (``current_step``/``can_back``/``can_next``) —
# фаза 5+. Здесь — единственный чистый хелпер tray-стороны, не требующий
# её нормализации (копия tray ``is_done``).

def tray_is_done(state: dict | None) -> bool:
    """Мастер tray пройден полностью (копия tray ``is_done``)."""
    raw = (state or {}).get("wizard") if isinstance(state, dict) else None
    return isinstance(raw, dict) and str(raw.get("step") or "") == _DONE
