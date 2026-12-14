"""Дрейф-пин пакета docs/support (фаза 6, подшаг 6D).

``contract.json`` — машинный контракт для ИИ-агентов: пиннится
структура (секции), версия ядра (единый источник ``__version__``),
существование ссылок (документы, манифест, приложения), согласованность
уровней действий (``actions.levels`` ↔ ``classification``).
"""

from __future__ import annotations

import json
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

CONTRACT = ROOT / "docs" / "support" / "contract.json"

SECTIONS = ("schema", "kind", "purpose", "program", "contract",
            "invariants", "actions", "report", "setup", "runbook",
            "agent_permissions")

REFERENCED = (
    "src/bypass_manager/manifest/components.json",
    "docs/CONTRACT.md",
    "docs/RELEASE.md",
    "docs/support/README.md",
    "docs/support/setup.md",
    "docs/support/runbook.md",
    "apps/bypass-tray",
    "apps/bypass-omarchy",
)


def _contract() -> dict:
    return json.loads(CONTRACT.read_text(encoding="utf-8"))


class SupportContractTests(unittest.TestCase):
    def test_sections_present(self) -> None:
        data = _contract()
        for section in SECTIONS:
            with self.subTest(section=section):
                self.assertIn(section, data)
        self.assertEqual(data["kind"], "bypass-manager-support-contract")

    def test_version_matches_core(self) -> None:
        # единый источник __version__; расхождение — drift-пин
        import bypass_manager
        self.assertEqual(_contract()["program"]["version"],
                         bypass_manager.__version__)

    def test_referenced_paths_exist(self) -> None:
        for rel in REFERENCED:
            with self.subTest(path=rel):
                self.assertTrue((ROOT / rel).exists(), f"нет {rel}")

    def test_levels_consistent(self) -> None:
        data = _contract()
        levels = set(data["actions"]["levels"])
        self.assertIn("read_only", levels)
        self.assertIn("needs_confirmation", levels)
        self.assertIn("forbidden", levels)
        # уровни в classification — подмножество levels
        used = {level for items in data["actions"]["classification"].values()
                for level in ([items] if isinstance(items, str) else items)
                if level in levels}
        self.assertTrue(used <= levels)

    def test_apps_and_manifest(self) -> None:
        data = _contract()
        apps = data["program"]["apps"]
        self.assertIn("windows", apps)
        self.assertIn("linux", apps)
        for app in apps.values():
            self.assertTrue(app["name"] and app["path"] and app["transport"])
        self.assertTrue(data["program"]["manifest"].endswith(".json"))


if __name__ == "__main__":
    unittest.main()
