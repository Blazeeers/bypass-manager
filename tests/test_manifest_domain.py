"""Чистая логика манифеста: платформа, URL, sha256 (фаза 1).

Сеть и файлы не используются — только чистые функции домена.
"""

from __future__ import annotations

import hashlib

import pytest

from bypass_manager.core.domain.manifest import (
    asset_url,
    detect_platform,
    verify_sha256,
)


class TestDetectPlatform:
    @pytest.mark.parametrize("system,machine,expected", [
        ("linux", "x86_64", "linux/amd64"),
        ("linux", "aarch64", "linux/arm64"),
        ("linux", "armv7l", "linux/armv7"),
        ("linux", "armv6l", "linux/armv6"),
        ("linux", "riscv64", None),      # нет в манифесте — отказ
        ("linux", "", None),
    ])
    def test_linux(self, system: str, machine: str,
                   expected: str | None) -> None:
        assert detect_platform(system, machine) == expected

    def test_windows_64(self) -> None:
        assert detect_platform("win32", "AMD64") == "windows/amd64"
        assert detect_platform("win32", "x86_64") == "windows/amd64"

    def test_windows_32_and_arm_refused(self) -> None:
        # §5.5.1: неизвестная связка — честный отказ, а не «поставим что есть».
        assert detect_platform("win32", "i686", exe64=False) is None
        assert detect_platform("win32", "amd64", exe64=False) is None
        assert detect_platform("win32", "ARM64") is None

    def test_other_platforms_refused(self) -> None:
        assert detect_platform("darwin", "x86_64") is None
        assert detect_platform("", "") is None


class TestAssetUrl:
    def test_github_release_tag_normalized(self) -> None:
        url = asset_url(
            {"repo": "XTLS/Xray-core", "pinned": "26.3.27"},
            {"file": "Xray-linux-64.zip"})
        assert url == ("https://github.com/XTLS/Xray-core"
                       "/releases/download/v26.3.27/Xray-linux-64.zip")

    def test_github_release_tag_already_v(self) -> None:
        # tun2socks закреплён как v2.7.0 — двойного «vv» не будет.
        url = asset_url(
            {"repo": "xjasonlyu/tun2socks", "pinned": "v2.7.0"},
            {"file": "tun2socks-windows-amd64.zip"})
        assert "/download/v2.7.0/" in url

    def test_url_base_wintun(self) -> None:
        url = asset_url(
            {"url_base": "https://www.wintun.net/builds/", "pinned": "0.14.1"},
            {"file": "wintun-0.14.1.zip"})
        assert url == "https://www.wintun.net/builds/wintun-0.14.1.zip"

    def test_release_tag_wins_over_pinned(self) -> None:
        # zapret-discord-youtube: тег числовой (2.0.0), префикс v не нужен.
        url = asset_url(
            {"repo": "Flowseal/zapret-discord-youtube", "pinned": "2.0.0",
             "release_tag": "2.0.0"},
            {"file": "zapret-discord-youtube-2.0.0.zip"})
        assert "/download/2.0.0/" in url

    def test_release_tag_v_used_verbatim(self) -> None:
        url = asset_url(
            {"repo": "bol-van/zapret2", "pinned": "v1.0.8",
             "release_tag": "v1.0.8"},
            {"file": "zapret2-v1.0.8.tar.gz"})
        assert url.endswith("/download/v1.0.8/zapret2-v1.0.8.tar.gz")

    def test_no_source_raises(self) -> None:
        with pytest.raises(ValueError):
            asset_url({"pinned": "1.0"}, {"file": "f"})

    def test_no_pinned_raises(self) -> None:
        with pytest.raises(ValueError):
            asset_url({"repo": "a/b"}, {"file": "f"})

    def test_no_file_raises(self) -> None:
        with pytest.raises(ValueError):
            asset_url({"repo": "a/b", "pinned": "1.0"}, {})


class TestVerifySha256:
    def test_match(self) -> None:
        data = b"test-binary"
        assert verify_sha256(data, hashlib.sha256(data).hexdigest())

    def test_mismatch(self) -> None:
        assert not verify_sha256(b"test-binary", "0" * 64)

    def test_uppercase_expected_normalized(self) -> None:
        data = b"x"
        assert verify_sha256(data, hashlib.sha256(data).hexdigest().upper())

    def test_empty_expected(self) -> None:
        assert not verify_sha256(b"x", "")
