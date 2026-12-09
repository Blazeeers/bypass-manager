"""Миграция — доменные преобразования (фаза 4, подшаг 4A, PLAN §11).

Два уровня сверки (паттерн 3A/3B):
1. Юнит-корпуса атомов и таблицы решений ``migrate_auto_update`` (§12.1);
2. Живое сравнение с вендоренным omavpn_core.migrate (omarchy 4.1.2) —
   защита от дрейфа: атомы — копии, обязанность сверять сохраняется.
   Загрузка вендоренного кода gracefully скипается, если модуль не
   импортируется на платформе (урок CI windows, прогон ee59739).
"""

from __future__ import annotations

import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
OMARCHY_LIB = ROOT / "apps" / "bypass-omarchy" / "lib"

from bypass_manager.core.domain import migrate as core_migrate  # noqa: E402


def _load_omarchy():
    """Вендоренный omavpn_core.migrate; ImportError → skip (правило CI)."""
    if str(OMARCHY_LIB) not in sys.path:
        sys.path.insert(0, str(OMARCHY_LIB))
    try:
        from omavpn_core import migrate  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный omavpn_core не импортируется: {exc}")
    return migrate


# ---------------------------------------------------------------- атомы

TRUTHY_CORPUS = [True, False, 1, 0, 2.5, 0.0, "1", "true", "TRUE", "yes",
                 "on", "да", "no", "", None, [], "мусор", "  TRUE  "]


@pytest.mark.parametrize("value", TRUTHY_CORPUS)
def test_truthy_matches_omarchy(value) -> None:
    omarchy = _load_omarchy()
    assert core_migrate.truthy(value) == omarchy._truthy(value)


NUMERIC_CORPUS = [5, "5", "5.7", None, "abc", 2.5, [], True, "007", -3]


@pytest.mark.parametrize("value", NUMERIC_CORPUS)
def test_as_int_matches_omarchy(value) -> None:
    omarchy = _load_omarchy()
    assert core_migrate.as_int(value) == omarchy._as_int(value)
    assert core_migrate.as_int(value, 42) == omarchy._as_int(value, 42)


@pytest.mark.parametrize("value", NUMERIC_CORPUS)
def test_as_float_matches_omarchy(value) -> None:
    omarchy = _load_omarchy()
    assert core_migrate.as_float(value) == omarchy._as_float(value)
    assert core_migrate.as_float(value, 1.5) == omarchy._as_float(value, 1.5)


NORM_CORPUS = [{"b": 1, "a": 2}, {"a": 2, "b": 1}, [1, "x", None], "s", 5,
               None, {}, []]


@pytest.mark.parametrize("value", NORM_CORPUS)
def test_json_norm_matches_omarchy(value) -> None:
    omarchy = _load_omarchy()
    assert core_migrate.json_norm(value) == omarchy._json_norm(value)


DOMAIN_CORPUS = ["Example.COM", " example.com ", " example.com.. ", None, 5,
                 "", "a.b"]


@pytest.mark.parametrize("value", DOMAIN_CORPUS)
def test_norm_domain_matches_omarchy(value) -> None:
    omarchy = _load_omarchy()
    assert core_migrate.norm_domain(value) == omarchy._norm_domain(value)


ROUTES_RAW = {
    "B.com": "direct",
    "a.com": {"path": "proxy", "reason": "r", "ts": 123},
    "c.com": {"path": "weird"},
    "d.com": 5,
    "": "direct",
    "E.com": {"path": "DIRECT"},
}


def test_route_overrides_matches_omarchy() -> None:
    omarchy = _load_omarchy()
    notes_core: list[str] = []
    notes_om = []
    result_core = core_migrate.route_overrides(ROUTES_RAW, notes_core)
    result_om = omarchy._route_overrides(ROUTES_RAW, notes_om)
    assert result_core == result_om
    assert notes_core == notes_om
    # контроль семантики: сортировка по домену, строка → {"path": ...}
    assert [item["domain"] for item in result_core] == ["a.com", "b.com", "e.com"]
    assert result_core[1] == {"domain": "b.com", "path": "direct",
                              "reason": "", "since": 0}


def test_route_overrides_non_dict() -> None:
    notes: list[str] = []
    assert core_migrate.route_overrides(None, notes) == []
    assert core_migrate.route_overrides("мусор", notes) == []
    assert notes == []


def test_count_entries_matches_omarchy(tmp_path) -> None:
    omarchy = _load_omarchy()
    text = "# комментарий\n\nentry\nentry2 # хвостовой\n  \nentry3\n"
    path = tmp_path / "direct_domains.txt"
    path.write_text(text, encoding="utf-8")
    notes_om: list[str] = []
    expected = omarchy._count_entries(path, notes_om)
    assert core_migrate.count_entries(text) == expected == 3
    assert notes_om == []
    # пустой текст и мусор
    assert core_migrate.count_entries("") == 0
    assert core_migrate.count_entries("# только комментарий\n") == 0


# ------------------------------------------------- auto_update (§12.1)

def test_migrate_auto_update_clean_install() -> None:
    # чистая установка / старый конфиг без ключа: новый дефолт, без заметки
    assert core_migrate.migrate_auto_update(None, present=False,
                                            already_migrated=False) == (False, None)


def test_migrate_auto_update_saved_true_switches() -> None:
    # сохранённое true неразличимо со старым дефолтом → переключение + заметка
    value, note = core_migrate.migrate_auto_update(True, present=True,
                                                   already_migrated=False)
    assert value is False
    assert note is not None and "неразличимо" in note


@pytest.mark.parametrize("raw", [True, 1, "true", "1", "TRUE"])
def test_migrate_auto_update_truthy_forms_switch(raw) -> None:
    value, note = core_migrate.migrate_auto_update(raw, present=True,
                                                   already_migrated=False)
    assert value is False
    assert note is not None


@pytest.mark.parametrize("raw", [False, 0, "false", "0", "мусор", None, []])
def test_migrate_auto_update_falsy_keeps_without_note(raw) -> None:
    # явное «выключено» сохраняется; мусор — тоже выключено, без заметки
    value, note = core_migrate.migrate_auto_update(raw, present=True,
                                                   already_migrated=False)
    assert value is False
    assert note is None


def test_migrate_auto_update_user_choice_after_migration() -> None:
    # выбор пользователя после миграции не перетирается (§11)
    assert core_migrate.migrate_auto_update(True, present=True,
                                            already_migrated=True) == (True, None)
    assert core_migrate.migrate_auto_update("true", present=True,
                                            already_migrated=True) == (True, None)
    assert core_migrate.migrate_auto_update(False, present=True,
                                            already_migrated=True) == (False, None)
    assert core_migrate.migrate_auto_update(None, present=False,
                                            already_migrated=True) == (False, None)


@pytest.mark.parametrize("raw,expected", [
    (True, True), (False, False), (1, True), (0, False), ("true", True),
    ("1", True), ("TRUE", True), (" false", False), ("мусор", False),
    (None, False), ([], False),
])
def test_normalise_auto_update_components(raw, expected) -> None:
    # семантика tray: мусор выключает, строки «1»/«true» включают
    assert core_migrate.normalise_auto_update_components(raw) is expected
