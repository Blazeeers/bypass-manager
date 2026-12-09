"""Шаблоны профилей: каталог (фаза 2, подшаг 2C).

Чистая часть tray-тестов ``test_profile_templates.py``; проверки через
``custom_profiles.validate/create`` остаются в приложении (фаза 4/5).
"""

from __future__ import annotations

import unittest

from bypass_manager.core.domain import profile_templates

EXPECTED_IDS = {
    "cs2", "dota2", "valorant", "roblox", "warframe", "minecraft",
    "steam-downloads", "twitch-stream", "obs-stream", "discord-voice",
}


class TemplateCatalogueTests(unittest.TestCase):
    def test_ten_unique_templates(self) -> None:
        ids = [item["id"] for item in profile_templates.TEMPLATES]
        self.assertEqual(len(ids), 10)
        self.assertEqual(len(set(ids)), 10)
        self.assertEqual(set(ids), EXPECTED_IDS)

    def test_descriptions_are_one_line(self) -> None:
        for item in profile_templates.TEMPLATES:
            with self.subTest(template=item["id"]):
                text = str(item.get("description") or "")
                self.assertTrue(text.strip())
                self.assertNotIn("\n", text)
                self.assertNotIn("\r", text)

    def test_tun_templates(self) -> None:
        by_id = {item["id"]: item for item in profile_templates.TEMPLATES}
        self.assertIs(by_id["valorant"]["tun"], True)
        self.assertIs(by_id["obs-stream"]["tun"], True)
        self.assertIs(by_id["discord-voice"]["tun"], False)

    def test_get_by_id(self) -> None:
        template = profile_templates.get("minecraft")
        self.assertIsNotNone(template)
        assert template is not None
        self.assertEqual(template["id"], "minecraft")
        self.assertIn("minecraft.net", template["domains"])

    def test_get_unknown_is_none(self) -> None:
        self.assertIsNone(profile_templates.get("нет-такого"))
        self.assertIsNone(profile_templates.get(""))
        self.assertIsNone(profile_templates.get(None))

    def test_list_templates_returns_copies(self) -> None:
        """list_templates — копии: мутация результата не трогает каталог."""
        items = profile_templates.list_templates()
        self.assertEqual(len(items), 10)
        items[0]["domains"].append("evil.example")
        items[0]["ports"]["tcp"].append("1-65535")
        original = profile_templates.get(items[0]["id"])
        self.assertIsNotNone(original)
        assert original is not None
        self.assertNotIn("evil.example", original["domains"])


if __name__ == "__main__":
    unittest.main()
