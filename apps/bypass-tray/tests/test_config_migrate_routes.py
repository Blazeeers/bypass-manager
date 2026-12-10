"""Миграция старых списков доменов в ``xray_routes`` (пиннинг правил, 4A.2/D-048).

Атомы ``config._migrate_routes`` — в ядре (``core.domain.routes`` —
побайтовая копия tray-базы, 4B); модуль пиннит прикладную сборку:
при конфликте побеждает direct, нормализация регистра, пропуск невалидных
записей, очистка старых ключей.

Вызов прямой: функция чиста относительно ``cfg`` (без I/O), а чёрный ящик
через ``load_config`` недетерминирован автодетектом компонентов.
"""

from __future__ import annotations

import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import config  # noqa: E402


class MigrateRoutesTests(unittest.TestCase):
    def test_conflict_direct_wins(self) -> None:
        cfg = {"xray_direct_domains": ["conflict.test"],
               "xray_extra_domains": ["conflict.test"]}
        config._migrate_routes(cfg)
        self.assertEqual(cfg["xray_routes"], {"conflict.test": "direct"})
        # старые ключи очищаются — правила не дублируются
        self.assertEqual(cfg["xray_direct_domains"], [])
        self.assertEqual(cfg["xray_extra_domains"], [])

    def test_case_normalisation_makes_conflict(self) -> None:
        # Example.COM и example.com — один нормализованный домен: конфликт
        cfg = {"xray_direct_domains": ["Example.COM"],
               "xray_extra_domains": ["example.com"]}
        config._migrate_routes(cfg)
        self.assertEqual(cfg["xray_routes"], {"example.com": "direct"})

    def test_invalid_entries_skipped(self) -> None:
        cfg = {"xray_direct_domains": ["", "   "],
               "xray_extra_domains": ["domain:epicgames.com"]}
        config._migrate_routes(cfg)
        # domain:-префикс нормализуется в имя домена
        self.assertEqual(cfg["xray_routes"], {"epicgames.com": "proxy"})

    def test_separate_lists_merged(self) -> None:
        cfg = {"xray_direct_domains": ["direct-only.test"],
               "xray_extra_domains": ["proxy-only.test"]}
        config._migrate_routes(cfg)
        self.assertEqual(cfg["xray_routes"],
                         {"direct-only.test": "direct",
                          "proxy-only.test": "proxy"})
        self.assertEqual(cfg["xray_direct_domains"], [])
        self.assertEqual(cfg["xray_extra_domains"], [])


if __name__ == "__main__":
    unittest.main()