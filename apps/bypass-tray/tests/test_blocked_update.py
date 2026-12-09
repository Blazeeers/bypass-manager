"""blocked.update: источник — манифест bypass-manager (фаза 1, шаг B).

Сеть не используется: подменяется шов ``_fetch_verified``. Сам protobuf
GeoSiteList здесь не строится — разбор (_valid/_parse) мокается; цель
тестов — проводка шва, отказ и атомарная замена, а не парсер.
Запуск:
    python -m unittest tests.test_blocked_update -v
"""

from __future__ import annotations

import sys
import tempfile
import unittest
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import blocked, config  # noqa: E402

PAYLOAD = b"x" * 4096


class BlockedUpdateTests(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        config.set_config_dir(Path(self._tmp.name))
        self.root = Path(self._tmp.name)
        self.target = self.root / "bin" / blocked.FILE_NAME

    def _patch_bin(self):
        return mock.patch.object(blocked, "bin_path",
                                 return_value=self.target)

    def test_bad_file_rejected_target_untouched(self) -> None:
        def fetch(component, dest):
            assert component == "refilter"
            dest.mkdir(parents=True, exist_ok=True)
            path = dest / "geosite.dat"
            path.write_bytes(b"not a geosite at all")
            return path

        self.target.parent.mkdir(parents=True)
        self.target.write_bytes("старый список".encode("utf-8"))
        with self._patch_bin(), \
                mock.patch.object(blocked, "_fetch_verified",
                                  side_effect=fetch):
            result = blocked.update()
        self.assertFalse(result["ok"])
        self.assertIn("GeoSiteList", result["error"])
        self.assertEqual(self.target.read_bytes(), "старый список".encode("utf-8"))
        # временный каталог загрузки убран
        leftovers = [p.name for p in self.target.parent.iterdir()
                     if p.name.startswith("refilter-dl-")]
        self.assertEqual(leftovers, [])

    def test_success_replaces_target_atomically(self) -> None:
        def fetch(component, dest):
            dest.mkdir(parents=True, exist_ok=True)
            path = dest / "geosite.dat"
            path.write_bytes(PAYLOAD)
            return path

        self.target.parent.mkdir(parents=True)
        self.target.write_bytes("старый список".encode("utf-8"))
        with self._patch_bin(), \
                mock.patch.object(blocked, "_fetch_verified",
                                  side_effect=fetch), \
                mock.patch.object(blocked, "_valid", return_value=True), \
                mock.patch.object(blocked, "_xray_test",
                                  return_value=(True, "")), \
                mock.patch.object(blocked, "_parse",
                                  return_value={"count": 1}):
            result = blocked.update()
        self.assertTrue(result["ok"], result)
        self.assertEqual(self.target.read_bytes(), PAYLOAD)
        self.assertEqual(result["count"], 1)
        # состояние записи — в blocked-list.json рядом с конфигом
        state_file = config.config_dir() / "blocked-list.json"
        self.assertTrue(state_file.is_file())
        self.assertIn("last_attempt", state_file.read_text(encoding="utf-8"))


if __name__ == "__main__":
    unittest.main()
