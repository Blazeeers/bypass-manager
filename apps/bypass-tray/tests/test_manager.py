"""Интеграция bypass-manager: порты, манифест, проверенная загрузка.

Сеть не используется: подставляются фейковые Http/Locks; Fs — настоящий
LocalFs во временном каталоге (заодно проверяется он же). Запуск:
    python -m unittest tests.test_manager -v
"""

from __future__ import annotations

import hashlib
import json
import os
import sys
import tempfile
import time
import unittest
import urllib.error
import zipfile
from pathlib import Path
from unittest import mock

ROOT = Path(__file__).resolve().parent.parent
sys.path.insert(0, str(ROOT / "src"))

from bypass_tray import manager, xray  # noqa: E402

from bypass_manager.core.services.manifest import ManifestError  # noqa: E402

PAYLOAD = b"fake-xray-zip-content"
PAYLOAD_SHA = hashlib.sha256(PAYLOAD).hexdigest()
URL = ("https://github.com/XTLS/Xray-core/releases/download/"
       "v26.3.27/Xray-windows-64.zip")


def manifest_dict(sha: str = PAYLOAD_SHA, pinned: str = "26.3.27") -> dict:
    return {
        "schema_version": 1,
        "components": {
            "xray": {
                "repo": "XTLS/Xray-core",
                "pinned": pinned,
                "assets": {
                    "windows/amd64": {
                        "file": "Xray-windows-64.zip",
                        "sha256": sha,
                    },
                },
            },
        },
    }


class FakeHttp:
    def __init__(self, responses: dict | None = None) -> None:
        self.responses = responses or {}
        self.requests: list[str] = []

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        self.requests.append(url)
        return self.responses.get(url, (404, b""))


class BusyLocks:
    def acquire(self, key: str, timeout: float = 10.0) -> bool:
        return False

    def release(self, key: str) -> None:
        pass


class TestFindManifest(unittest.TestCase):
    def test_env_override(self) -> None:
        with mock.patch.dict(os.environ,
                             {manager.MANIFEST_ENV: "/tmp/xx.json"}):
            self.assertEqual(manager.find_manifest_path(),
                             Path("/tmp/xx.json"))

    def test_repo_manifest_found(self) -> None:
        # В дереве монорепо поиск от __file__ доходит до корневого
        # manifest/components.json.
        path = manager.find_manifest_path()
        self.assertEqual(path.name, "components.json")
        self.assertTrue(path.is_file())


class TestPlatformKey(unittest.TestCase):
    def test_returns_none_or_key(self) -> None:
        key = manager.current_platform_key()
        self.assertTrue(key is None or isinstance(key, str) and "/" in key)


class TestFetchVerifiedAsset(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.manifest_path = self.root / "components.json"
        self.manifest_path.write_text(
            json.dumps(manifest_dict()), encoding="utf-8")
        self.dest = self.root / "bin"

    def _fetch(self, **overrides):
        kwargs = {"http": FakeHttp({URL: (200, PAYLOAD)}),
                  "manifest_path": self.manifest_path,
                  "platform_key": "windows/amd64"}
        kwargs.update(overrides)
        return manager.fetch_verified_asset("xray", self.dest, **kwargs)

    def test_happy_path(self) -> None:
        http = FakeHttp({URL: (200, PAYLOAD)})
        path = self._fetch(http=http)
        self.assertEqual(path, self.dest / "Xray-windows-64.zip")
        self.assertEqual(path.read_bytes(), PAYLOAD)
        self.assertEqual(http.requests, [URL])

    def test_sha_mismatch_refuses(self) -> None:
        self.manifest_path.write_text(
            json.dumps(manifest_dict(sha="0" * 64)),
            encoding="utf-8")
        with self.assertRaises(ManifestError) as caught:
            self._fetch()
        self.assertIn("sha256", str(caught.exception))

    def test_busy_lock_refuses(self) -> None:
        with self.assertRaises(ManifestError) as caught:
            self._fetch(locks=BusyLocks())
        self.assertIn("уже выполняется", str(caught.exception))

    def test_unsupported_platform_refuses(self) -> None:
        with self.assertRaises(ManifestError) as caught:
            self._fetch(platform_key="plan9/mips")
        self.assertIn("нет ассета", str(caught.exception))

    def test_todo_pinned_refuses(self) -> None:
        self.manifest_path.write_text(
            json.dumps(manifest_dict(pinned="TODO")),
            encoding="utf-8")
        with self.assertRaises(ManifestError) as caught:
            self._fetch()
        self.assertIn("недоступен", str(caught.exception))


class TestPinnedVersion(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.path = Path(self._tmp.name) / "components.json"

    def _write(self, manifest: dict) -> None:
        self.path.write_text(json.dumps(manifest), encoding="utf-8")

    def test_pinned_from_manifest(self) -> None:
        self._write(manifest_dict())
        self.assertEqual(
            manager.pinned_version("xray", manifest_path=self.path),
            "26.3.27")

    def test_unknown_component_raises(self) -> None:
        self._write(manifest_dict())
        with self.assertRaises(ManifestError):
            manager.pinned_version("нет-такого", manifest_path=self.path)

    def test_todo_pinned_raises(self) -> None:
        self._write(manifest_dict(pinned="TODO"))
        with self.assertRaises(ManifestError) as caught:
            manager.pinned_version("xray", manifest_path=self.path)
        self.assertIn("нет закреплённой версии", str(caught.exception))


class TestLockFileLocks(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.locks = manager.LockFileLocks(
            lock_dir=Path(self._tmp.name) / "locks")

    def test_acquire_release(self) -> None:
        self.assertTrue(self.locks.acquire("manifest:xray"))
        self.locks.release("manifest:xray")
        self.assertTrue(self.locks.acquire("manifest:xray"))
        self.locks.release("manifest:xray")

    def test_second_acquire_times_out(self) -> None:
        self.assertTrue(self.locks.acquire("k"))
        self.assertFalse(self.locks.acquire("k", timeout=0.05))
        self.locks.release("k")

    def test_stale_lock_is_not_stolen(self) -> None:
        # Аудит d5d0ed4, F04: старение лок-файла не отбирает лок живого
        # владельца — системная блокировка держится до release/смерти.
        self.locks.acquire("k")
        lock_file = self.locks._path("k")
        old = time.time() - manager.LOCK_STALE_SECONDS - 10
        os.utime(lock_file, (old, old))
        self.assertFalse(self.locks.acquire("k", timeout=0.05))
        self.locks.release("k")


class TestLocalFs(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.fs = manager.LocalFs()

    def test_roundtrip_and_rename_over_existing(self) -> None:
        src = self.root / "a.bin"
        dst = self.root / "b.bin"
        self.fs.write_bytes(src, b"one")
        self.fs.write_bytes(dst, b"two")
        self.fs.rename(src, dst)  # замена существующей цели (os.replace)
        # Цель теперь содержит содержимое источника — семантика rename,
        # на которой стоит атомарная публикация установщика.
        self.assertEqual(dst.read_bytes(), b"one")
        self.assertFalse(src.exists())

    def test_backup_rotation(self) -> None:
        path = self.root / "x.bin"
        self.fs.write_bytes(path, b"v1")
        self.fs.backup(path)
        self.fs.write_bytes(path, b"v2")
        self.fs.backup(path)
        self.fs.write_bytes(path, b"v3")
        self.fs.backup(path, limit=3)
        self.assertEqual(path.read_bytes(), b"v3")
        self.assertEqual(
            (self.root / "x.bin.bak1").read_bytes(), b"v3")
        self.assertEqual(
            (self.root / "x.bin.bak2").read_bytes(), b"v2")
        self.assertEqual(
            (self.root / "x.bin.bak3").read_bytes(), b"v1")

    def test_remove_missing_ok(self) -> None:
        self.fs.remove(self.root / "нет", missing_ok=True)
        with self.assertRaises(FileNotFoundError):
            self.fs.remove(self.root / "нет", missing_ok=False)


class _FakeResponse:
    def __init__(self, data: bytes, status: int = 200) -> None:
        self._data = data
        self.status = status

    def read(self, size: int) -> bytes:
        return self._data[:size]

    def __enter__(self):
        return self

    def __exit__(self, *args) -> None:
        pass


class TestUrllibHttp(unittest.TestCase):
    def test_success(self) -> None:
        http = manager.UrllibHttp()
        with mock.patch.object(manager.urllib.request, "urlopen",
                               return_value=_FakeResponse(PAYLOAD)) as opened:
            code, data = http.get(URL, max_bytes=1024)
        self.assertEqual((code, data), (200, PAYLOAD))
        request = opened.call_args[0][0]
        self.assertEqual(request.full_url, URL)

    def test_http_error_maps_to_code(self) -> None:
        http = manager.UrllibHttp()
        error = urllib.error.HTTPError(
            URL, 404, "Not Found", {}, None)  # type: ignore[arg-type]
        with mock.patch.object(manager.urllib.request, "urlopen",
                               side_effect=error):
            self.assertEqual(http.get(URL), (404, b""))

    def test_oversize_response_raises(self) -> None:
        http = manager.UrllibHttp()
        with mock.patch.object(manager.urllib.request, "urlopen",
                               return_value=_FakeResponse(b"x" * 100)):
            with self.assertRaises(OSError):
                http.get(URL, max_bytes=64)


def _make_core_zip(path: Path, small: bool = False,
                   with_exe: bool = True) -> Path:
    """Реальный zip с файлами ядра; размер >1 МБ — требование распаковки."""
    filler = b"X" * (16 if small else 1024 * 1024 + 16)
    with zipfile.ZipFile(path, "w", zipfile.ZIP_DEFLATED) as bundle:
        if with_exe:
            bundle.writestr("xray.exe", filler)
        bundle.writestr("geoip.dat", filler)
        bundle.writestr("geosite.dat", filler)
    return path


class TestDownloadCore(unittest.TestCase):
    def setUp(self) -> None:
        self._tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self._tmp.cleanup)
        self.root = Path(self._tmp.name)
        self.target = self.root / "bin"
        self.target.mkdir()
        self.archive = _make_core_zip(self.root / "core.zip")

    def _run(self) -> bool:
        with mock.patch.object(manager, "fetch_verified_asset",
                               return_value=self.archive):
            return xray._download_core(self.target)

    def test_extracts_core_files(self) -> None:
        self.assertTrue(self._run())
        for name in xray.CORE_FILES:
            self.assertTrue((self.target / name).is_file(), name)
        # временные артефакты убраны
        leftovers = [p.name for p in self.target.iterdir()
                     if ".part" in p.name or p.name.startswith("core-")]
        self.assertEqual(leftovers, [])

    def test_small_file_rejected_and_cleaned(self) -> None:
        small = _make_core_zip(self.root / "small.zip", small=True)
        with mock.patch.object(manager, "fetch_verified_asset",
                               return_value=small):
            self.assertFalse(xray._download_core(self.target))
        self.assertFalse((self.target / "xray.exe").exists())
        leftovers = [p for p in self.target.iterdir()
                     if ".part" in p.name]
        self.assertEqual(leftovers, [])

    def test_missing_exe_rejected(self) -> None:
        no_exe = _make_core_zip(self.root / "noexe.zip", with_exe=False)
        with mock.patch.object(manager, "fetch_verified_asset",
                               return_value=no_exe):
            self.assertFalse(xray._download_core(self.target))

    def test_fetch_failure_returns_false(self) -> None:
        with mock.patch.object(
                manager, "fetch_verified_asset",
                side_effect=ManifestError("нет сети")):
            self.assertFalse(xray._download_core(self.target))
        self.assertEqual(list(self.target.iterdir()), [])


if __name__ == "__main__":
    unittest.main()
