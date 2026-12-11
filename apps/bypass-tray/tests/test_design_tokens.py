"""Дизайн-токены (фаза 6, подшаг 6A): правило «только токены» + drift-пин.

Единый источник правды палитры — ``docs/DESIGN.md`` (монорепо); канон
файла — ``web/css/tokens.css``. Пиннится: (1) компоненты ``app.css``/
``map.css`` — цветовых литералов (hex/rgb/rgba/hsl) вне ``var(--token)``
нет, литералы живут только в ``tokens.css``; (2) каждый токен
``tokens.css`` описан в DESIGN.md (дрейф документация↔код).
"""

from __future__ import annotations

import re
import sys
import unittest
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

WEB_CSS = ROOT / "src" / "bypass_tray" / "web" / "css"
DESIGN = ROOT.parent.parent / "docs" / "DESIGN.md"

#: Цветовой литерал: hex-цвет, rgb/rgba, hsl/hsla.
COLOR_LITERAL = re.compile(r"#[0-9a-fA-F]{3,8}\b|rgba?\(|hsla?\(")
TOKEN_DEF = re.compile(r"^\s*(--[a-z0-9-]+)\s*:", re.MULTILINE)
COMMENT = re.compile(r"/\*.*?\*/", re.DOTALL)


class TokenOnlyRuleTests(unittest.TestCase):
    def test_components_have_no_color_literals(self) -> None:
        # Компоненты используют только var(--token): литералы палитры —
        # дело tokens.css (единый источник). Комментарии вырезаются:
        # комментарий может упоминать цвет, это не рендер.
        for name in ("app.css", "map.css"):
            with self.subTest(css=name):
                text = (WEB_CSS / name).read_text(encoding="utf-8")
                hits = COLOR_LITERAL.findall(COMMENT.sub("", text))
                self.assertEqual(
                    hits, [], f"{name}: цветовой литерал вне токенов")

    def test_tokens_documented_in_design(self) -> None:
        # Каждый токен tokens.css описан в DESIGN.md (drift-пин).
        tokens = set(TOKEN_DEF.findall(
            (WEB_CSS / "tokens.css").read_text(encoding="utf-8")))
        self.assertTrue(tokens, "в tokens.css не найдено токенов")
        design = DESIGN.read_text(encoding="utf-8")
        undocumented = sorted(name for name in tokens if name not in design)
        self.assertEqual(
            undocumented, [], "токены не описаны в docs/DESIGN.md")


if __name__ == "__main__":
    unittest.main()