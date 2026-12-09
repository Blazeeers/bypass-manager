"""Сравнение версий: юнион кейсов bypass-tray и bypass-omarchy (фаза 2).

Трей-кейсы — из ``test_updates_app.VersionKeyTests``; омарчи-кейсы — из
``test_review_408_updater`` (версия в любом месте строки); ``version_gt`` —
публичный шов ядра (в приложениях это сравнение кортежей в обоих местах).
"""

from __future__ import annotations

import unittest

import pytest

from bypass_manager.core.domain.versions import version_gt, version_key


class TestVersionKeyTray(unittest.TestCase):
    """Числовая версия: «0.6.10» больше «0.6.9», хотя строка короче."""

    def test_patch_number_compare(self) -> None:
        self.assertLess(version_key("0.6.9"), version_key("0.6.10"))
        self.assertGreater(version_key("0.6.10"), version_key("0.6.9"))

    def test_minor_number_compare(self) -> None:
        self.assertLess(version_key("0.6.9"), version_key("0.7.0"))

    def test_v_prefix_ignored(self) -> None:
        self.assertEqual(version_key("v0.7.0"), version_key("0.7.0"))

    def test_exe_version_equals_tag(self) -> None:
        # exe отдаёт «1.11.2.0», тег релиза — «v1.11.2».
        self.assertEqual(version_key("1.11.2.0"), version_key("v1.11.2"))

    def test_garbage_is_not_version(self) -> None:
        self.assertIsNone(version_key("zapret-new"))
        self.assertIsNone(version_key(""))
        self.assertIsNone(version_key(None))  # type: ignore[arg-type]


class TestVersionKeyAnywhere:
    """Омарчи-кейсы: ядра печатают версию не с начала строки."""

    @pytest.mark.parametrize(("text", "expected"), [
        ("Xray 26.3.27 (test)", (26, 3, 27)),
        ("sing-box version 1.14.1", (1, 14, 1)),
        # Прежнее поведение не ломаем.
        ("v1.2.3", (1, 2, 3)),
        ("1.0.8-1", (1, 0, 8)),
        ("1.11.2.0", (1, 11, 2)),
        # Четырёхчастная версия (хотфикс 4.0.11.1) разбирается целиком.
        ("4.0.11.1", (4, 0, 11, 1)),
    ])
    def test_reads_version_anywhere(self, text: str,
                                    expected: tuple[int, ...]) -> None:
        assert version_key(text) == expected

    def test_none_for_text_without_version(self) -> None:
        assert version_key("неизвестно") is None


class TestVersionGt:
    def test_newer(self) -> None:
        assert version_gt("26.3.28", "v26.3.27") is True
        assert version_gt("1.14.2", "sing-box version 1.14.1") is True

    def test_not_newer(self) -> None:
        assert version_gt("1.14.1", "1.14.2") is False
        # Хвостовые нули не важны: «1.11.2.0» и «v1.11.2» — одна версия.
        assert version_gt("1.11.2.0", "v1.11.2") is False

    def test_garbage_is_false(self) -> None:
        assert version_gt("zapret-new", "1.0.0") is False
        assert version_gt("1.0.0", "неизвестно") is False
        assert version_gt("", "") is False
