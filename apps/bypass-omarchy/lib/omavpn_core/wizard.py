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
"""

from __future__ import annotations

import copy
import time
from typing import Any

__all__ = [
    "STEPS",
    "SKIPPABLE",
    "WizardError",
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

_DONE = "done"


class WizardError(ValueError):
    """Недопустимый переход мастера; состояние не изменено."""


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


def _normalise(raw: Any) -> dict[str, Any]:
    """Привести сохранённое состояние к полному набору ключей.

    Умолчания ``state.initial_state`` старше этого модуля: в них нет
    ``done``/``skipped``. Недостающее добавляем, мусор отбрасываем, но шаг и
    отметку о завершении не сбрасываем — иначе обновление пакета снова звало
    бы мастер у всех.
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
        base["done"] = list(dict.fromkeys(str(item) for item in done if str(item) in STEPS))
    skipped = raw.get("skipped")
    if isinstance(skipped, (list, tuple)):
        base["skipped"] = list(
            dict.fromkeys(str(item) for item in skipped if str(item) in SKIPPABLE)
        )
    base["done_at"] = _number(raw.get("done_at"))
    base["snooze_until"] = _number(raw.get("snooze_until"))
    return base


def _wizard(state: Any) -> dict[str, Any]:
    """Нормализованный ``state["wizard"]``; создаётся при отсутствии."""
    if not isinstance(state, dict):
        raise WizardError("состояние должно быть объектом")
    data = _normalise(state.get("wizard"))
    state["wizard"] = data
    return data


def _report(data: dict[str, Any]) -> dict[str, Any]:
    """Срез мастера для ответа API: шаг, прогресс и что можно нажимать."""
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
    return _report(_wizard(state))


def _advance(data: dict[str, Any]) -> None:
    """Шаг пройден: отметить и перейти к следующему (последний — ``done``)."""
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
        data["done_at"] = time.time()


def next(state: Any, step: str | None = None) -> dict[str, Any]:
    """Перейти к следующему шагу, отметив текущий пройденным.

    ``step``, если передан, должен совпадать с текущим: так панель не
    «перескочит» шаг из-за устаревшего снапшота. На ``done`` повторный вызов
    ничего не меняет.
    """
    data = _wizard(state)
    data["snooze_until"] = 0.0
    current = data["step"]
    if step is not None and str(step) != current:
        raise WizardError(f"сейчас шаг «{current}», а не «{step}»")
    if current == _DONE:
        return _report(data)
    if current not in STEPS:
        data["step"] = STEPS[0]
        return _report(data)
    _advance(data)
    return _report(data)


def back(state: Any, step: str | None = None) -> dict[str, Any]:
    """Вернуться на предыдущий шаг; с первого и с ``done`` — отказ.

    Завершённый мастер назад не открывается: для повторного прохождения есть
    :func:`reset` — иначе «Назад» на экране «Готово» выглядела бы как
    случайный сброс.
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
    return _report(data)


def skip(state: Any, step: str | None = None) -> dict[str, Any]:
    """Пропустить текущий шаг. Подбор стратегии пропускать нельзя.

    Пропуск фиксируется в ``skipped`` и сразу двигает мастер дальше: шаг,
    который пользователь не хочет проходить сейчас, не должен держать его на
    месте. В ``done`` пропущенный шаг не попадает.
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
    _advance(data)
    if name in data["done"]:
        data["done"].remove(name)
    return _report(data)


def finish(state: Any) -> dict[str, Any]:
    """Закрыть мастер с любого шага и снять признак «нужен мастер»."""
    data = _wizard(state)
    data["step"] = _DONE
    data["needed"] = False
    data["done_at"] = time.time()
    data["snooze_until"] = 0.0
    return _report(data)


def later(
    state: Any,
    seconds: Any = None,
    now: float | None = None,
) -> dict[str, Any]:
    """Отложить автоматический показ мастера, не меняя шаг.

    Кнопка «Позже» раньше жила только в памяти панели: перезапуск оболочки
    возвращал экран. Отметка в состоянии переживает перезапуск, а
    :func:`reset` и :func:`finish` её снимают.
    """
    data = _wizard(state)
    delay = _number(seconds) if seconds is not None else 0.0
    if delay <= 0:
        delay = float(SNOOZE_SECONDS)
    delay = max(60.0, min(float(365 * 24 * 60 * 60), delay))
    moment = time.time() if now is None else float(now)
    data["snooze_until"] = moment + delay
    return _report(data)


def reset() -> dict[str, Any]:
    """Чистое состояние мастера для повторного прохождения."""
    return blank()


def _configured(state: Any, settings: Any) -> bool:
    """У профиля уже есть рабочая настройка — мастер не надо звать сам.

    Признаки намеренные и дешёвые: включённый профиль маршрутов или живой
    VPN-профиль в снапшоте. Засеянные установщиком шаблоны выключены, поэтому
    чистый профиль сюда не попадает.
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


def needs_run(
    settings: Any,
    state: Any,
    now: float | None = None,
) -> bool:
    """Нужно ли открывать мастер автоматически на этом профиле.

    Да, если состояния нет вовсе или профиль ещё пуст. Нет, если:
    пользователь отложил показ («Позже»), мастер уже завершён или обход уже
    настроен — включён профиль либо поднят VPN. Настроенному пользователю
    экран поверх панели только мешает; пройти мастер заново можно из
    «Настроек».
    """
    raw = state.get("wizard") if isinstance(state, dict) else None
    if not isinstance(raw, dict):
        return True
    data = _normalise(raw)
    moment = time.time() if now is None else float(now)
    if data["snooze_until"] > moment:
        return False
    if data["step"] == _DONE and not data["needed"]:
        # Завершённый мастер на пустом профиле снова уместен: настроек нет,
        # значит пользователю нечего было сохранять (или файл потерян).
        return settings is None or (isinstance(settings, dict) and not settings)
    return not _configured(state, settings)
