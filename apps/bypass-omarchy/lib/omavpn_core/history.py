"""История состояния: компактная летопись отчётов агента (Ф6).

``state.json`` хранит только последний снапшот, а «что было за сутки»
приходится читать отдельно. История лежит в ``<state>/history.json`` и не
раздувает ``state.json``: в снапшот попадает только сводка
(``state["history_summary"]``).

Записи — минимум для счёта: время, уровень/вердикт здоровья, состояние VPN,
узел и состояния пунктов по ``id``. ``detail`` не пишется: в нём бывают
адреса серверов и причины отказа, а для сводки они не нужны.

Правила:

* лента хранит только переходы; отдельно хранятся метки свежих самопроверок
  и их уровни, включая проверки без перехода;
* события восстановления сохраняются отдельно (`heals`): они живут
  :data:`MAX_AGE_HOURS`, переживают ротацию ``guard.log`` и короткое окно
  панели, а обычные наблюдения не вытесняют их из счётчика;
* коллекции ограничены :data:`MAX_AGE_HOURS`, :data:`MAX_ROWS` и
  :data:`MAX_HEAL_ROWS`;
* история вспомогательная: битый/отсутствующий файл даёт пустой список, а не
  исключение. Перезапуск агента историю не теряет — она на диске.
"""

from __future__ import annotations

import json
import os
import threading
import time
from typing import Any, Iterable

from . import activity as activity_mod, paths
from .store import save_json

__all__ = [
    "MAX_ROWS",
    "MAX_AGE_HOURS",
    "DEFAULT_WINDOW_HOURS",
    "append",
    "report",
    "rows",
    "summary",
    "signature",
]

#: Окно хранения — двое суток с запасом, чтобы сравнивать «вчера» и «сегодня».
MAX_AGE_HOURS = 48.0
#: Предел записей. Штатный темп (раз в 10 минут) даёт 288 за двое суток; потолок
#: нужен на случай ручных перепроверок и старых раздутых файлов.
MAX_ROWS = 500
#: События восстановления хранятся отдельно от обычных наблюдений: строки
#: «обычная проверка» не должны вытеснять heal из суточного счётчика.
MAX_HEAL_ROWS = 1000
#: Окно сводки по умолчанию — сутки (история хранится дольше, чем показываем).
DEFAULT_WINDOW_HOURS = 24.0

_LEVEL_RANK = {"ok": 0, "degraded": 1, "down": 2}
_HEAL_KINDS = ("heal", "reconnect")

_LOCK = threading.Lock()


def _as_time(value: Any, default: float) -> float:
    if isinstance(value, bool):
        return float(default)
    try:
        return float(value)
    except (TypeError, ValueError):
        return float(default)


def _str(value: Any) -> str:
    return str(value or "").strip()


def _window(hours: Any) -> float:
    """Окно сводки: положительное число, но не шире срока хранения.

    ``hours`` больше :data:`MAX_AGE_HOURS` не откатывается молча к суткам —
    иначе запрос «за неделю» показывал бы 24 ч. Запрос ограничивается до
    фактического срока хранения, и ``summary.window`` отражает это же число.
    Некорректное значение (≤0, NaN, не число) — окно по умолчанию.
    """
    try:
        value = float(hours)
    except (TypeError, ValueError):
        return DEFAULT_WINDOW_HOURS
    if not value > 0:  # NaN тоже сюда: сравнение с NaN ложно.
        return DEFAULT_WINDOW_HOURS
    if value > MAX_AGE_HOURS:
        return MAX_AGE_HOURS
    return value


def _is_heal_entry(row: Any) -> bool:
    """Событие восстановления: kind ``heal``/``reconnect`` или явный текст.

    Строки guard «не трогаю» — наблюдения, а не лечение: их отсекаем даже при
    kind ``heal`` из старого снапшота.
    """
    if not isinstance(row, dict):
        return False
    text = _str(row.get("text")).lower()
    if any(marker in text for marker in activity_mod.NO_ACTION_MARKERS):
        return False
    kind = _str(row.get("kind")).lower()
    return (
        kind in _HEAL_KINDS
        or "перезапустил" in text
        or "вылеч" in text
        or any(marker in text for marker in activity_mod.HEAL_MARKERS)
    )


def _merge_heals(
    rows: Iterable[dict],
    now: float,
    *,
    window: float = MAX_AGE_HOURS * 3600.0,
) -> list[dict]:
    """Оставить только лечения, схлопнуть дубликаты и применить окно по времени."""
    return activity_mod.merge_entries(
        (row for row in rows if _is_heal_entry(row)),
        [],
        now=now,
        window=window,
        limit=MAX_HEAL_ROWS,
    )


def _read(
    root: str | os.PathLike[str] | None = None,
) -> tuple[list[dict], list[dict], list[dict]]:
    """Переходы, проверки и сохранённые события восстановления с диска.

    Для старого списка оценками проверок служат сами переходы; в старом
    формате нет ни ленты действий, ни отдельного списка восстановлений.
    """
    try:
        data = json.loads(paths.history_path(root).read_text(encoding="utf-8"))
    except (OSError, ValueError):
        return [], [], []

    def records(
        value: Any, limit: int = MAX_ROWS, newest_first: bool = False
    ) -> list[dict]:
        if not isinstance(value, list):
            return []
        rows = [row for row in value if isinstance(row, dict)]
        return rows[:limit] if newest_first else rows[-limit:]

    if isinstance(data, dict):
        heals = records(data.get("heals"), MAX_HEAL_ROWS, newest_first=True)
        # Совместимость с промежуточной версией, где в history.json лежала вся
        # лента под ключом activity: из неё берём только восстановления.
        for row in records(data.get("activity"), MAX_HEAL_ROWS, newest_first=True):
            if _is_heal_entry(row) and row not in heals:
                heals.append(row)
        return (
            # MAX_ROWS + 1: `_trim` держит до MAX_ROWS свежих строк плюс одну
            # опорную до окна. Читаем ровно столько же, иначе следующий append
            # срезал бы опорную строку и снова терял первый сбой после долгой
            # стабильности.
            records(data.get("rows"), MAX_ROWS + 1),
            records(data.get("checks")),
            heals,
        )
    transitions = records(data)
    # В старом формате есть только время перехода, не health.checked.
    # Переносим по одному наблюдению на метку: после первой записи это уже
    # часть checks, и новые строки ленты не будут учитываться повторно.
    legacy_checks = {}
    for row in transitions:
        at = _as_time(row.get("at"), 0.0)
        if 0 < at < float("inf"):
            legacy_checks[at] = {"at": at, "level": row.get("level"), "legacy": True}
    return transitions, list(legacy_checks.values()), []


def _trim(
    rows: Iterable[dict],
    now: float,
    *,
    keep_seed: bool = False,
) -> list[dict]:
    cutoff = now - MAX_AGE_HOURS * 3600.0
    recent: list[dict] = []
    older: list[dict] = []
    for row in rows:
        if not isinstance(row, dict):
            continue
        (older if _as_time(row.get("at"), 0.0) < cutoff else recent).append(row)
    kept = recent[-MAX_ROWS:]
    if keep_seed and older:
        # Одна опорная строка до окна хранения: без неё после 48 часов
        # стабильного состояния первый сбой не с чем сравнить, и сводка
        # теряет failures/switches. Публичный rows() её отфильтрует по окну.
        seed = max(older, key=lambda row: _as_time(row.get("at"), 0.0))
        kept = [seed, *kept]
    return kept


def _row_from_state(state: dict, moment: float) -> dict:
    health = state.get("health") if isinstance(state.get("health"), dict) else {}
    vpn = state.get("vpn") if isinstance(state.get("vpn"), dict) else {}
    items: dict[str, str] = {}
    for item in health.get("items") or []:
        if not isinstance(item, dict):
            continue
        item_id = _str(item.get("id"))
        if item_id:
            items[item_id] = _str(item.get("state")) or "unknown"
    node = f"{vpn.get('node_index', -1)}:{_str(vpn.get('node_name')) or 'auto'}"
    return {
        "at": float(moment),
        "level": _str(health.get("level")) or "unknown",
        "verdict": _str(health.get("verdict")) or "unknown",
        "vpn": _str(vpn.get("state")) or "off",
        "node": node,
        "items": items,
    }


def signature(row: dict) -> str:
    """Подпись записи без времени: одинаковые подписи подряд не дублируются."""
    items = row.get("items") if isinstance(row.get("items"), dict) else {}
    return json.dumps(
        [
            _str(row.get("level")),
            _str(row.get("verdict")),
            _str(row.get("vpn")),
            _str(row.get("node")),
            sorted((str(key), str(value)) for key, value in items.items()),
        ],
        ensure_ascii=False,
        separators=(",", ":"),
    )


def append(
    state: dict,
    now: float | None = None,
    root: str | os.PathLike[str] | None = None,
) -> bool:
    """Дописать одну запись из снапшота состояния.

    Возвращает ``True``, если в ленту добавлен переход. Свежая проверка
    записывается и без перехода, но только один раз для её ``health.checked``.

    После записи в ``state["history_summary"]`` кладётся только сводка:
    сам ``state.json`` функция не сохраняет, это делает вызывающий.
    """
    if not isinstance(state, dict):
        return False
    moment = _as_time(now, time.time()) if now is not None else time.time()
    row = _row_from_state(state, moment)
    health = state.get("health") if isinstance(state.get("health"), dict) else {}
    checked = _as_time(health.get("checked"), 0.0)
    fresh = (
        0 < checked <= moment
        and checked >= moment - MAX_AGE_HOURS * 3600.0
        and not health.get("stale")
    )
    with _LOCK:
        old_rows, old_checks, old_heals = _read(root)
        changed = not old_rows or signature(old_rows[-1]) != signature(row)
        kept = _trim(
            [*old_rows, row] if changed else old_rows,
            moment,
            keep_seed=True,
        )
        if not kept and not changed:
            # Не рисуем ложный переход, если прежнее состояние длилось дольше
            # окна хранения. Строка нужна только для дедупа и наружу не отдаётся.
            kept = old_rows[-1:]
        checks = old_checks
        if fresh:
            for index, item in enumerate(checks):
                if _as_time(item.get("at"), 0.0) == checked:
                    if item.get("legacy"):
                        checks = list(checks)
                        checks[index] = {"at": checked, "level": row["level"]}
                    break
            else:
                checks = [*checks, {"at": checked, "level": row["level"]}]
        checks = _trim(checks, moment)
        # Восстановления сохраняем отдельно от обычных наблюдений и до лимита
        # панели: heal может быть в guard.log, но не попасть в снимок, если его
        # вытеснили 60 более новых записей. Ротация журнала тогда его не съест.
        incoming_activity = state.get("activity")
        incoming_heals = (
            [item for item in incoming_activity if _is_heal_entry(item)]
            if isinstance(incoming_activity, list)
            else []
        )
        source_heals: list[dict] = []
        try:
            journal = activity_mod.ActivityJournal(
                root,
                window=MAX_AGE_HOURS * 3600.0,
                limit=MAX_HEAL_ROWS,
            )
            source_heals = [
                item for item in journal.read_sources() if _is_heal_entry(item)
            ]
        except Exception:
            # Журнал вспомогательный: его сбой не должен мешать истории.
            source_heals = []
        heals = _merge_heals([*old_heals, *incoming_heals, *source_heals], moment)
        if kept != old_rows or checks != old_checks or heals != old_heals:
            save_json(
                paths.history_path(root),
                {"rows": kept, "checks": checks, "heals": heals},
            )
    state["history_summary"] = summary(
        rows=kept,
        checks=checks,
        activity=heals,
        root=root,
        now=moment,
    )
    return changed


def rows(
    hours: float = DEFAULT_WINDOW_HOURS,
    now: float | None = None,
    root: str | os.PathLike[str] | None = None,
) -> list[dict]:
    """Записи за окно ``hours``, старые сверху. Битый файл — пустой список."""
    when = time.time() if now is None else _as_time(now, time.time())
    window = _window(hours)
    cutoff = when - window * 3600.0
    with _LOCK:
        data, _checks, _activity = _read(root)
    return [row for row in data if cutoff <= _as_time(row.get("at"), 0.0) <= when]


def report(
    *,
    hours: float = DEFAULT_WINDOW_HOURS,
    activity: Iterable[dict] | None = None,
    now: float | None = None,
    root: str | os.PathLike[str] | None = None,
) -> dict:
    """Лента и обе сводки из одной версии файла, за один момент времени."""
    when = time.time() if now is None else _as_time(now, time.time())
    window = _window(hours)
    cutoff = when - window * 3600.0
    with _LOCK:
        transitions, checks, _activity = _read(root)
    args = {
        "rows": transitions,
        "checks": checks,
        "activity": activity,
        "root": root,
        "now": when,
    }
    daily = summary(**args)
    return {
        "rows": [row for row in transitions if cutoff <= _as_time(row.get("at"), 0.0) <= when],
        "summary": daily if window == DEFAULT_WINDOW_HOURS else summary(hours=window, **args),
        "history_summary": daily,
    }


def _heals_for_window(
    activity: Any,
    *,
    root: str | os.PathLike[str] | None,
    hours: float,
    now: float,
) -> list[dict]:
    """Восстановления за всё окно сводки, а не только короткая лента панели.

    В ``state.json`` лежит ``activity`` с окном 2 часа и лимитом 60 записей —
    этого хватает панели, но суточный счётчик терял лечение, случившееся три
    часа назад. Поэтому к снапшоту добавляются сохранённые в ``history.json``
    восстановления и источники журнала (``guard.log``, кэши, лента прошлого
    запуска). Обычные наблюдения отбрасываются до применения лимита: они не
    должны вытеснять heal из счётчика. ``root`` соблюдает песочницу.
    """
    rows: list[dict] = []
    if isinstance(activity, (list, tuple)):
        rows.extend(item for item in activity if isinstance(item, dict))
    # Сохранённые восстановления переживают ротацию guard.log и короткое окно.
    rows.extend(_read(root)[2])
    window = max(1.0, float(hours) * 3600.0)
    try:
        journal = activity_mod.ActivityJournal(
            root, window=window, limit=MAX_HEAL_ROWS
        )
        rows.extend(journal.read_sources())
    except Exception:  # журнал не должен ронять историю
        pass
    try:
        return _merge_heals(rows, now, window=window)
    except Exception:
        return [row for row in rows if _is_heal_entry(row)]


def _activity_heals(activity: Any, cutoff: float) -> int:
    if not isinstance(activity, list):
        return 0
    count = 0
    for entry in activity or []:
        if not _is_heal_entry(entry):
            continue
        ts = _as_time(entry.get("ts", entry.get("at", 0)), 0.0)
        if ts < cutoff:
            continue
        count += 1
    return count


def summary(
    rows: Iterable[dict] | None = None,
    activity: Iterable[dict] | None = None,
    hours: float = DEFAULT_WINDOW_HOURS,
    now: float | None = None,
    root: str | os.PathLike[str] | None = None,
    *,
    checks: Iterable[dict] | None = None,
) -> dict:
    """Сводка за окно: uptime, сбои, смены сервера, лечения, окно.

    Uptime считается по проверкам, сбои и смены узла — по переходам.
    При явных ``rows`` без ``checks`` переданные строки считаются отдельными
    отчётами (старый вызов). Без ``rows`` обе коллекции читаются с диска.

    ``failures`` считает только ухудшения уровня: два ``down`` подряд — один
    сбой, ``down → ok → down`` — два. ``switches`` — смена узла между двумя
    отчётами с работающим VPN (первый ``auto`` после выбора не в счёт, пока
    VPN не поднят).
    """
    when = time.time() if now is None else _as_time(now, time.time())
    window = _window(hours)
    cutoff = when - window * 3600.0
    if rows is None:
        with _LOCK:
            source, checks, _activity = _read(root)
    else:
        source = list(rows)

    def in_window(records: Iterable[dict]) -> list[dict]:
        return sorted(
            (row for row in records if isinstance(row, dict)
             and cutoff <= _as_time(row.get("at"), 0.0) <= when),
            key=lambda row: _as_time(row.get("at"), 0.0),
        )

    kept = in_window(source)
    samples = in_window(source if checks is None else checks)
    levels = [_str(row.get("level")) for row in samples]
    rated = sum(level in _LEVEL_RANK for level in levels)
    ok_count = levels.count("ok")
    bad_count = levels.count("down")
    failures = 0
    switches = 0
    # Последняя запись до окна — исходное состояние, а не событие внутри него.
    # Без неё первый переход после границы (ok→down, узел A→B) терялся: строка
    # внутри окна оказывалась «первой» и сравнивать её было не с чем.
    before = sorted(
        (
            row
            for row in source
            if isinstance(row, dict)
            and 0 < _as_time(row.get("at"), 0.0) < cutoff
        ),
        key=lambda row: _as_time(row.get("at"), 0.0),
    )
    seed = before[-1] if before else None
    previous_rank: int | None = (
        _LEVEL_RANK.get(_str(seed.get("level"))) if seed is not None else None
    )
    previous_node: str | None = None
    if seed is not None and _str(seed.get("vpn")) == "on" and _str(seed.get("node")):
        previous_node = _str(seed.get("node"))
    for row in kept:
        level = _str(row.get("level"))
        rank = _LEVEL_RANK.get(level)
        if rank is not None:
            if previous_rank is not None and rank > previous_rank:
                failures += 1
            previous_rank = rank

        node = _str(row.get("node"))
        if _str(row.get("vpn")) == "on" and node:
            if previous_node is not None and node != previous_node:
                switches += 1
            previous_node = node
        else:
            # VPN выключен — следующая пара «до/после» не должна считаться
            # сменой сервера из-за состояния «off».
            previous_node = None

    return {
        "window_hours": window,
        "window": window,
        "max_rows": MAX_ROWS,
        "checks": len(samples),
        "ok": ok_count,
        "bad": bad_count,
        "uptime": round(100.0 * ok_count / rated) if rated else None,
        "failures": failures,
        "switches": switches,
        "heals": _activity_heals(
            _heals_for_window(activity, root=root, hours=window, now=when), cutoff
        ),
        "since": _as_time(samples[0].get("at"), 0.0) if samples else 0,
        "last_at": _as_time(samples[-1].get("at"), 0.0) if samples else 0,
    }
