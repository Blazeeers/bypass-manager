"""Чистые преобразования миграции данных (PLAN.md §11, фаза 4, подшаг 4A).

Атомы — копии ``bin``-механизма omavpn 4.1.2 (``lib/omavpn_core/migrate.py``)
без переписывания: ``truthy``/``as_int``/``as_float``/``json_norm``/
``norm_domain``/``count_entries``/``route_overrides``. Отличия от
оригиналов — только документированные (цикл 1 ревью 4A, побайтовая
сверка тел):
(1) ``count_entries`` принимает текст вместо ``Path`` (чтение файла —
дело механизма; у чистой функции нет и заметок);
(2) ``truthy``: литерал-множество вынесен в ``_TRUTHY_STRINGS`` (состав
тот же);
(3) ``json_norm``/``route_overrides``: перенос строк под лимит 90 и
публичные имена вместо ``_``-префиксов — логика побайтово та же;
(4) ``normalise_auto_update_components`` — копия tray ``config.py``
(логика и комментарий оригинала сохранены).
Текст заметок — тот же. Эквивалентность проверяется живым сравнением
с вендоренными оригиналами (``tests/test_migrate_domain.py``).

Правило ``auto_update_components`` (§11/§12.1, дополнение issue #1):
смена дефолта с ``True`` на «проверка + явное подтверждение» не меняет
уже сохранённое значение; если явно выбранное значение и старый дефолт
неразличимы (хранятся одинаково — ``true``), при первом обновлении с
прежней версии установка переводится в режим «проверка + явное
подтверждение». Выбор пользователя ПОСЛЕ миграции (ключ
``already_migrated``) не перетирается.

Эквивалентность атомов вендоренному механизму — живое сравнение в
``tests/test_migrate_domain.py`` (защита от дрейфа, как в 3A/3B).
"""

from __future__ import annotations

import json
from typing import Any

#: Строковые формы истины в старых файлах (omarchy ``_truthy``).
_TRUTHY_STRINGS = {"1", "true", "yes", "on", "да"}


def truthy(value: Any) -> bool:
    """Значение старого файла как bool: bool/число/строка «1/true/yes/on/да»."""
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        return value.strip().lower() in _TRUTHY_STRINGS
    return False


def as_int(value: Any, default: int = 0) -> int:
    try:
        return int(value)
    except (TypeError, ValueError):
        return default


def as_float(value: Any, default: float = 0.0) -> float:
    try:
        return float(value)
    except (TypeError, ValueError):
        return default


def json_norm(value: Any) -> str:
    """Нормализованный JSON: сравнение «изменилось ли содержимое» (omarchy)."""
    return json.dumps(value, ensure_ascii=False, sort_keys=True,
                      separators=(",", ":"))


def norm_domain(value: Any) -> str:
    return str(value or "").strip().lower().rstrip(".")


def count_entries(text: str) -> int:
    """Строк-записей в direct-списке: без пустых и комментариев.

    Копия omarchy ``_count_entries`` минус чтение файла: оригинал принимает
    ``Path`` и сам добавляет заметку о нечитаемости; здесь текст — на
    вызывающем (механизм ядра, ``core/services/migrate.py``), заметок у
    чистой функции нет.
    """
    count = 0
    for line in (text or "").splitlines():
        entry = line.split("#", 1)[0].strip()
        if entry:
            count += 1
    return count


def route_overrides(raw: Any, notes: list[str]) -> list[dict]:
    """Старый ``route_overrides.json`` → список записей ``routes.overrides``.

    Копия omarchy (D-029): строковое значение → ``{"path": value}``;
    не-объекты и неизвестные пути — заметка и пропуск; сортировка по домену.
    """
    if not isinstance(raw, dict):
        return []
    result: list[dict] = []
    for domain, value in raw.items():
        name = norm_domain(domain)
        if not name:
            continue
        if isinstance(value, str):
            value = {"path": value}
        if not isinstance(value, dict):
            notes.append(f"route_overrides.json: запись {name} не объект — пропущена")
            continue
        path = str(value.get("path") or "").strip().lower()
        if path not in ("direct", "proxy"):
            notes.append(
                f"route_overrides.json: у {name} неизвестный путь {path!r} — пропущена")
            continue
        result.append({
            "domain": name,
            "path": path,
            "reason": str(value.get("reason") or "").strip(),
            "since": as_int(value.get("ts"), 0),
        })
    result.sort(key=lambda item: item["domain"])
    return result


def normalise_auto_update_components(value: Any) -> bool:
    """Автообновление компонентов: мусор выключает, а не включает (копия tray).

    Ручной ``config.json`` пишут и строками: ``"true"``/``"1"`` должны
    включать, а не молча выключать фоновую установку.
    """
    if isinstance(value, bool):
        return value
    if isinstance(value, (int, float)):
        return bool(value)
    if isinstance(value, str):
        # Ручной config.json пишут и строками: "true"/"1" должны включать,
        # а не молча выключать фоновую установку.
        return value.strip().lower() in ("1", "true")
    return False


def migrate_auto_update(raw: Any, *, present: bool,
                        already_migrated: bool) -> tuple[bool, str | None]:
    """Правило §12.1: ``(значение, заметка | None)`` для auto_update_components.

    * ``already_migrated`` — миграция уже применена (маркер в настройках):
      значение нормализуется и сохраняется — выбор пользователя после
      миграции не перетирается (тест §11 «последующий выбор пользователя»);
    * ключа нет (чистая установка / старый конфиг без ключа) — новый дефолт:
      ``False`` («проверка + явное подтверждение», тихой фоновой установки нет);
    * сохранено ``true`` — явно выбранное значение и старый дефолт неразличимы
      (хранятся одинаково): переключение на «проверка + явное подтверждение»
      с заметкой;
    * сохранено ``false`` — явное «выключено» сохраняется как есть, без
      заметки (пользователь уже в режиме явной установки).
    """
    if already_migrated:
        return normalise_auto_update_components(raw), None
    if not present:
        return False, None
    if normalise_auto_update_components(raw):
        return False, (
            "auto_update_components: сохранённое значение неразличимо со старым "
            "дефолтом (true) — установка переведена на «проверка + явное "
            "подтверждение»")
    return False, None
