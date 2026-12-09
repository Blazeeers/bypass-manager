"""Обновления (Ф7a): правило G5, SHA256 и откат — на фейках, без сети."""

from __future__ import annotations

import hashlib
import zipfile
from pathlib import Path

import pytest

from omavpn_core import paths, store, updater

COMPS = list(updater.COMPONENTS)


def _fetch(latest="v9.9.9"):
    return lambda url: {"tag_name": latest, "assets": []}


def test_g5_unknown_installed_not_outdated(tmp_path):
    installed = {name: "" for name in COMPS}
    result = updater.check(
        now=1000.0, root=tmp_path, settings={"update_check_hours": 0},
        fetch=_fetch(), installed=installed, force=True,
    )
    assert result["outdated"] == []
    for entry in result["components"].values():
        assert entry["outdated"] is False


def test_older_installed_is_outdated(tmp_path):
    installed = {name: "0.0.1" for name in COMPS}
    result = updater.check(
        now=1000.0, root=tmp_path, settings={"update_check_hours": 0},
        fetch=_fetch(), installed=installed, force=True,
    )
    assert set(result["outdated"]) == set(COMPS)


def test_sha_mismatch_does_not_install(tmp_path):
    def downloader(url, dest):
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(b"hello")
        return dest

    def installer(name, path, root):
        raise AssertionError("устанавливать при неверном sha нельзя")

    result = updater.update_component(
        "zapret", root=tmp_path, url="https://example/zapret.zip",
        sha256="deadbeef", downloader=downloader, installer=installer,
    )
    assert result["ok"] is False
    assert result["failed"] == ["zapret"]


def test_verify_failure_rolls_back(tmp_path):
    payload = b"artifact-bytes"
    digest = hashlib.sha256(payload).hexdigest()
    seen = {}

    def downloader(url, dest):
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(payload)
        return dest

    def backup(name, root):
        return tmp_path / "backup"

    def installer(name, path, root):
        return {"ok": True}

    def verify(name, root):
        return {"ok": False, "error": "новая версия не запустилась"}

    def restore(name, backup_path, root):
        seen["restore"] = True
        return {"ok": True}

    result = updater.update_component(
        "zapret", root=tmp_path, url="https://example/zapret.zip", sha256=digest,
        downloader=downloader, backup=backup, installer=installer,
        verify=verify, restore=restore,
    )
    assert result["ok"] is False
    assert "zapret" in result["rolled_back"]
    assert seen.get("restore") is True


def test_missing_digest_fails_closed_before_download(tmp_path):
    """Нет sha256 — установка отменяется, downloader/installer не вызываются."""
    called = {"download": False, "install": False}

    def downloader(url, dest):
        called["download"] = True
        raise AssertionError("скачивание при пустом digest")

    def installer(name, path, root):
        called["install"] = True
        raise AssertionError("установка при пустом digest")

    result = updater.update_component(
        "zapret",
        root=tmp_path,
        url="https://example/zapret.tar.gz",
        sha256="",
        downloader=downloader,
        installer=installer,
    )

    assert result["ok"] is False
    assert result["manual"] is True
    assert "sha256" in result["errors"]["zapret"]
    assert called == {"download": False, "install": False}
    assert not (tmp_path / ".local" / "share" / "omavpn" / "zapret").exists()


def test_pick_asset_skips_sha_and_openwrt():
    assets = [
        {"name": "sha256sum.txt", "content_type": "text/plain",
         "browser_download_url": "https://e/sha256sum.txt",
         "digest": "sha256:aa"},
        {"name": "zapret2-v1.0.8-openwrt-embedded.tar.gz",
         "content_type": "application/gzip",
         "browser_download_url": "https://e/openwrt.tar.gz"},
        {"name": "zapret2-v1.0.8.tar.gz", "content_type": "application/gzip",
         "browser_download_url": "https://e/zapret2.tar.gz",
         "digest": "sha256:bb"},
        {"name": "zapret2-v1.0.8.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/zapret2.zip"},
    ]
    url, digest = updater._pick_asset(assets)
    assert url == "https://e/zapret2.tar.gz"
    assert digest == "bb"


def test_pick_asset_prefers_linux_build(monkeypatch):
    # Тест не должен зависеть от арх машины: на aarch64 ожидался бы arm64-ассет.
    monkeypatch.setattr(updater.platform, "machine", lambda: "x86_64")
    assets = [
        {"name": "Xray-windows-64.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/win.zip"},
        {"name": "Xray-linux-64.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/linux.zip"},
        {"name": "Xray-macos-64.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/mac.zip"},
    ]
    url, _ = updater._pick_asset(assets)
    assert url == "https://e/linux.zip"


def test_pick_asset_ignores_non_archives_when_no_archive():
    # если архивов нет — берём что-то с url, не падая
    assets = [{"name": "readme.txt", "content_type": "text/plain",
               "browser_download_url": "https://e/readme.txt"}]
    url, _ = updater._pick_asset(assets)
    assert url == "https://e/readme.txt"


class _FakeResponse:
    """Мини-ответ urlopen: заголовки и куски тела без сети."""

    def __init__(self, chunks, headers):
        self._chunks = list(chunks)
        self.headers = headers

    def read(self, _size=-1):
        return self._chunks.pop(0) if self._chunks else b""

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        return False


def test_download_rejects_declared_oversize(tmp_path, monkeypatch):
    """Content-Length больше лимита — отказ до записи файла."""
    monkeypatch.setattr(updater, "_DOWNLOAD_MAX_BYTES", 1000)
    response = _FakeResponse([b"x"], {"Content-Length": "2000"})
    monkeypatch.setattr(
        updater.urllib.request, "urlopen", lambda *a, **k: response
    )
    dest = tmp_path / "artifact.bin"

    with pytest.raises(updater.UpdateError, match="лимит"):
        updater._default_download("https://example/artifact", dest)

    assert not dest.exists(), "файл не должен появляться при превышении"


def test_download_stops_when_stream_exceeds_limit(tmp_path, monkeypatch):
    """Без Content-Length считаем прочитанное; превысили — файл удалён."""
    monkeypatch.setattr(updater, "_DOWNLOAD_MAX_BYTES", 1000)
    response = _FakeResponse([b"a" * 600, b"b" * 600], {})
    monkeypatch.setattr(
        updater.urllib.request, "urlopen", lambda *a, **k: response
    )
    dest = tmp_path / "artifact.bin"

    with pytest.raises(updater.UpdateError, match="лимит"):
        updater._default_download("https://example/artifact", dest)

    assert not dest.exists(), "частичный файл должен быть удалён"


# --- zapret2 в результате обновления программы -------------------------------

def _zapret2_state(root, phase: str, **values: str) -> None:
    directory = paths.root(root) / "etc" / "omavpn"
    directory.mkdir(parents=True, exist_ok=True)
    lines = [f"phase={phase}\n"] + [f"{key}={value}\n" for key, value in values.items()]
    (directory / "zapret2.install-state").write_text("".join(lines), encoding="utf-8")


def _program_mocks(tmp_path, payload: bytes):
    """Downloader/backup/verify для program и счётчик установок."""
    calls: list[str] = []

    def downloader(url, dest):
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(payload)
        return dest

    def backup(name, root):
        return tmp_path / "backup"

    def installer(name, path, root):
        calls.append(name)
        return {"ok": True}

    def verify(name, root):
        return {"ok": True}

    return {"downloader": downloader, "backup": backup,
            "installer": installer, "verify": verify, "calls": calls}


def test_program_update_survives_zapret2_failure(tmp_path):
    """Провал zapret2 не делает обновление программы неуспешным."""
    payload = b"program-package"
    digest = hashlib.sha256(payload).hexdigest()
    _zapret2_state(tmp_path, "failed", reason="setup failed",
                   backup="/var/backups/omavpn/zapret1-20260101-000000",
                   rollback="ok")
    mocks = _program_mocks(tmp_path, payload)

    result = updater.update_component(
        "program", root=tmp_path, url="https://example/omavpn.tar.gz",
        sha256=digest, downloader=mocks["downloader"], backup=mocks["backup"],
        installer=mocks["installer"], verify=mocks["verify"],
    )

    assert result["ok"] is True, result
    assert result["failed"] == []
    assert result["updated"] == ["program"]
    assert result["zapret2"]["phase"] == "failed"
    assert result["notes"] and "провал" in result["notes"][0]
    assert mocks["calls"] == ["program"], \
        "статус zapret2 только читается: второй заход установщика не нужен"


def test_program_update_without_zapret2_failure_has_no_notes(tmp_path):
    payload = b"program-package"
    digest = hashlib.sha256(payload).hexdigest()
    _zapret2_state(tmp_path, "adopted", version="1:1.0.8-1")
    mocks = _program_mocks(tmp_path, payload)

    result = updater.update_component(
        "program", root=tmp_path, url="https://example/omavpn.tar.gz",
        sha256=digest, downloader=mocks["downloader"], backup=mocks["backup"],
        installer=mocks["installer"], verify=mocks["verify"],
    )

    assert result["ok"] is True
    assert result["zapret2"]["phase"] == "adopted"
    assert "notes" not in result


def test_update_all_attaches_zapret2_when_program_updated(tmp_path, monkeypatch):
    payload = b"program-package"
    digest = hashlib.sha256(payload).hexdigest()
    _zapret2_state(tmp_path, "failed", reason="setup failed")
    cache = paths.state_dir(tmp_path) / "updates.json"
    cache.parent.mkdir(parents=True, exist_ok=True)
    cache.write_text(
        '{"checked":0,"outdated":[],"components":{},'
        '"program":{"url":"https://example/omavpn.tar.gz",'
        f'"sha256":"{digest}"}},"error":""}}',
        encoding="utf-8")

    # check() в update_all не должен ходить в сеть: только «программа устарела».
    monkeypatch.setattr(updater, "check", lambda **kwargs: {
        "outdated": [], "program": {"outdated": True}})
    mocks = _program_mocks(tmp_path, payload)

    result = updater.update_all(
        root=tmp_path, downloader=mocks["downloader"], backup=mocks["backup"],
        installer=mocks["installer"], verify=mocks["verify"],
    )

    assert result["ok"] is True, result
    assert result["failed"] == []
    assert "program" in result["updated"]
    assert result["zapret2"]["phase"] == "failed"
    assert result["notes"] and "провал" in result["notes"][0]
    assert mocks["calls"] == ["program"]


# --- xray: пользовательский рантайм, версия в снимке и кэше -------------------

XRAY_STUB = b"#!/bin/sh\necho 'Xray 26.11.9 (test)'\n"
BIN_REL = Path(".local") / "share" / "omavpn" / "bin"


def _xray_payload(tmp_path: Path) -> bytes:
    archive = tmp_path / "payload.zip"
    with zipfile.ZipFile(archive, "w") as handle:
        handle.writestr("xray", XRAY_STUB)
        handle.writestr("geosite.dat", b"new-geosite")
        handle.writestr("geoip.dat", b"new-geoip")
    return archive.read_bytes()


def _download(data: bytes):
    def downloader(url, dest):
        Path(dest).parent.mkdir(parents=True, exist_ok=True)
        Path(dest).write_bytes(data)
        return dest

    return downloader


def _seed_updates_cache(root, *, installed: str = "26.3.27") -> None:
    """Кэш проверки, как его пишет check(): url/sha и чужие компоненты."""
    store.save_json(
        paths.ensure_dir(paths.state_dir(root)) / "updates.json",
        {
            "checked": 1_796_500_000.0,
            "outdated": ["xray-core", "zapret"],
            "components": {
                "xray-core": {
                    "installed": installed,
                    "latest": "v26.11.9",
                    "outdated": True,
                    "update": True,
                    "url": "https://example.invalid/xray.zip",
                    "sha256": "a" * 64,
                },
                "zapret": {
                    "installed": "1.0.0",
                    "latest": "v1.0.8",
                    "outdated": True,
                    "update": True,
                    "url": "https://example.invalid/zapret2.tar.gz",
                    "sha256": "b" * 64,
                },
                "tgws": {"installed": "1.13.0", "latest": "v1.13.0", "outdated": False},
            },
            "program": {"installed": "4.0.9", "latest": "v4.0.10", "outdated": True},
            "error": "",
        },
    )


def test_xray_install_records_version_and_keeps_other_components(tmp_path):
    """После установки снимок и кэш показывают новую версию, чужие строки целы."""
    data = _xray_payload(tmp_path)
    _seed_updates_cache(tmp_path)

    result = updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_download(data),
    )

    assert result["ok"] is True, result
    assert any("прежнее ядро" in text for text in result.get("messages") or []), result
    assert updater.installed_versions(tmp_path)["xray-core"] == "26.11.9"

    cached = updater.cached(tmp_path)
    xray = cached["components"]["xray-core"]
    assert xray["installed"] == "26.11.9"
    assert xray["outdated"] is False and xray["update"] is False
    assert "xray-core" not in cached["outdated"]
    assert "zapret" in cached["outdated"]
    zapret = cached["components"]["zapret"]
    assert zapret["url"] == "https://example.invalid/zapret2.tar.gz"
    assert zapret["sha256"] == "b" * 64
    assert cached["program"]["latest"] == "v4.0.10"
    assert cached["components"]["tgws"]["installed"] == "1.13.0"


def test_xray_rollback_keeps_previous_version(tmp_path):
    """Провал verify: рабочий комплект и снимок версий остаются прежними."""
    bin_dir = tmp_path / BIN_REL
    bin_dir.mkdir(parents=True)
    old = bin_dir / "xray"
    old.write_bytes(b"#!/bin/sh\necho 'Xray 26.3.27 (old)'\n")
    old.chmod(0o755)
    (bin_dir / "geosite.dat").write_bytes(b"old-geosite")
    store.save_json(
        paths.ensure_dir(paths.state_dir(tmp_path)) / "versions.json",
        {"xray-core": "26.3.27", "zapret": "1.0.0"},
    )
    _seed_updates_cache(tmp_path)
    data = _xray_payload(tmp_path)

    result = updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_download(data),
        verify=lambda name, root: {"ok": False, "error": "версия не запустилась"},
    )

    assert result["ok"] is False, result
    assert result["rolled_back"] == ["xray-core"], result
    assert b"26.3.27" in old.read_bytes()
    assert (bin_dir / "geosite.dat").read_bytes() == b"old-geosite"
    assert not (bin_dir / "geoip.dat").exists()
    assert updater.installed_versions(tmp_path)["xray-core"] == "26.3.27"
    assert updater.cached(tmp_path)["components"]["xray-core"]["installed"] == "26.3.27"


def test_xray_metadata_error_does_not_fail_install(tmp_path, monkeypatch):
    """Сбой записи версии — сообщение, но не откат уже установленного ядра."""
    data = _xray_payload(tmp_path)

    def broken(version, root=None):
        raise OSError(28, "No space left on device")

    monkeypatch.setattr(updater, "_record_xray_version", broken)

    result = updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_download(data),
    )

    assert result["ok"] is True, result
    assert result["rolled_back"] == []
    assert any("версия xray не записана" in text
               for text in result.get("messages") or []), result
    assert (tmp_path / BIN_REL / "xray").is_file()


def test_binary_version_extracts_number(tmp_path):
    binary = tmp_path / "xray"
    binary.write_text("#!/bin/sh\necho 'Xray 26.11.9 (test)'\n", encoding="utf-8")
    binary.chmod(0o755)
    assert updater._binary_version(binary) == "26.11.9"
    assert updater._binary_version(tmp_path / "absent") == ""
