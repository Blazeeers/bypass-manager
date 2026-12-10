"""Атомарная замена комплекта Xray (issue #2.4).

``xray._replace_set``: сначала старые файлы отдаляются в ``*.bak-<pid>``,
затем заменяется весь набор; при сбое любой замены — откат, прежний рабочий
комплект остаётся целым. Проверяется имитацией ``PermissionError`` на
замене ``geoip.dat`` после успешного ``xray.exe`` (сценарий репортёра).
Запуск: ``python -m unittest tests.test_xray_publish_atomic -v``.
"""

from __future__ import annotations

import os
import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import xray  # noqa: E402

WANTED = {"xray.exe": "xray.exe", "geoip.dat": "geoip.dat",
          "geosite.dat": "geosite.dat"}


def _make_set(target: Path, prefix: bytes) -> dict[str, Path]:
    """Создать файлы ``prefix+name`` в target; вернуть staged-части."""
    staged: dict[str, Path] = {}
    for leaf, name in WANTED.items():
        path = target / name
        path.write_bytes(prefix + name.encode())
        part = target / f"{name}.part-123"
        part.write_bytes(b"NEW-" + name.encode())
        staged[leaf] = part
    return staged


class ReplaceSetTests(unittest.TestCase):
    def test_success_replaces_whole_set(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)
            _make_set(target, b"OLD-")
            staged = {leaf: target / f"{name}.part-123"
                      for leaf, name in WANTED.items()}
            result = xray._replace_set(staged, target, WANTED)
            self.assertTrue(result)
            for name in WANTED.values():
                self.assertEqual((target / name).read_bytes(),
                                 b"NEW-" + name.encode())
            # бэкапы удалены, части потреблены
            self.assertEqual(list(target.glob("*.bak-*")), [])
            self.assertEqual(list(target.glob("*.part-*")), [])

    def test_rollback_on_permission_error_keeps_old_set(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)
            _make_set(target, b"OLD-")
            staged = {leaf: target / f"{name}.part-123"
                      for leaf, name in WANTED.items()}

            real_replace = os.replace

            def fake_replace(src, dst, *a, **k):
                # сбой только на замене geoip.dat частью (фаза 2)
                if Path(dst).name == "geoip.dat" and ".part-" in str(src):
                    raise PermissionError(13, "Permission denied")
                return real_replace(src, dst, *a, **k)

            with mock.patch.object(os, "replace", side_effect=fake_replace):
                result = xray._replace_set(staged, target, WANTED)

            self.assertFalse(result)
            # прежний комплект цел
            for name in WANTED.values():
                self.assertEqual((target / name).read_bytes(),
                                 b"OLD-" + name.encode())
            # бэкапов не осталось (откат их потребил)
            self.assertEqual(list(target.glob("*.bak-*")), [])
            # новых файлов не появилось
            for name in WANTED.values():
                self.assertNotIn(b"NEW-", (target / name).read_bytes())

    def test_first_install_failure_leaves_no_partial_set(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            target = Path(tmp)
            # чистой установки нет: только части (старых файлов нет)
            staged: dict[str, Path] = {}
            for leaf, name in WANTED.items():
                part = target / f"{name}.part-123"
                part.write_bytes(b"NEW-" + name.encode())
                staged[leaf] = part

            real_replace = os.replace

            def fake_replace(src, dst, *a, **k):
                if Path(dst).name == "geoip.dat" and ".part-" in str(src):
                    raise PermissionError(13, "Permission denied")
                return real_replace(src, dst, *a, **k)

            with mock.patch.object(os, "replace", side_effect=fake_replace):
                result = xray._replace_set(staged, target, WANTED)

            self.assertFalse(result)
            # ни одного файла комплекта не осталось (xray.exe откачен,
            # geoip/geosite не ставились)
            for name in WANTED.values():
                self.assertFalse((target / name).exists(),
                                 f"{name} не должен остаться")


if __name__ == "__main__":
    unittest.main()