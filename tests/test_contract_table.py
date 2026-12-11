"""Дрейф-пин таблицы CONTRACT (фаза 6, подшаг 6B, D-053).

Имена действий/методов в таблицах §5.1/§5.2 ``docs/CONTRACT.md`` должны
совпадать с источниками: tray ``ACTIONS`` (белый список api.py), omarchy
диспетч (if-цепочка + групповые множества + динамические ветви —
извлечение ``tools/contract_table.py``). Расхождение — тест падает:
таблица устарела, либо в исходник пришло новое действие без строки в
контракте.
"""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "tools"))

from contract_table import _omarchy_extract, _tray_extract  # noqa: E402

CONTRACT = ROOT / "docs" / "CONTRACT.md"


def _table_names(section: str) -> set[str]:
    """Имена из первой колонки таблицы ``### 5.x`` (в кавычках-бэктиках)."""
    text = CONTRACT.read_text(encoding="utf-8")
    start = text.index(section)
    end = text.find("### ", start + len(section))
    if end == -1:
        end = len(text)
    names: set[str] = set()
    for line in text[start:end].splitlines():
        if not line.startswith("|"):
            continue
        first = line.split("|")[1].strip()
        if first.startswith("`") and first.endswith("`") \
                and len(first) > 2:
            names.add(first[1:-1])
    return names


class ContractTableDriftTests(unittest.TestCase):
    def test_tray_actions_match_source(self) -> None:
        source = set(_tray_extract()["actions"])
        table = _table_names("### 5.1 tray")
        self.assertEqual(
            table, source,
            f"дрейф §5.1 vs ACTIONS: нет в таблице {sorted(source - table)}, "
            f"лишние в таблице {sorted(table - source)}")

    def test_omarchy_methods_match_source(self) -> None:
        source = set(_omarchy_extract()["methods"])
        table = _table_names("### 5.2 omarchy")
        self.assertEqual(
            table, source,
            f"дрейф §5.2 vs диспетч: нет в таблице {sorted(source - table)}, "
            f"лишние в таблице {sorted(table - source)}")


if __name__ == "__main__":
    unittest.main()
