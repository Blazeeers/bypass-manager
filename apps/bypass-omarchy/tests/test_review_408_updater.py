"""Ревью 4.0.8: версия из строки ядра и выбор ассета под архитектуру.

Два живых дефекта:

* ``versions.json`` хранил первую строку «Xray 26.3.27 (…)», а
  ``updater._version_key`` разбирал число только с начала → ``None`` →
  xray-core никогда не считался устаревшим;
* в релизе Xray-core у всех linux-архивов одинаковый прежний score, поэтому
  при ничьей решал порядок ассетов — выбирался ``Xray-linux-32.zip``.
"""

from __future__ import annotations

import pytest

from omavpn_core import updater


def _asset(name: str, content_type: str = "application/zip") -> dict:
    return {
        "name": name,
        "content_type": content_type,
        "browser_download_url": f"https://example.invalid/{name}",
    }


#: Реалистичный список ассетов Xray-core (v26.x): сначала 32-битные, как в
#: настоящем релизе, — иначе тест не поймал бы дефект ничьей.
XRAY_ASSETS = [
    _asset("Xray-linux-32.zip"),
    _asset("Xray-linux-arm32-v7a.zip"),
    _asset("Xray-linux-arm64-v8a.zip"),
    _asset("Xray-linux-64.zip"),
    _asset("Xray-linux-s390x.zip"),
    _asset("Xray-macos-64.zip"),
    _asset("Xray-macos-arm64-v8a.zip"),
    _asset("Xray-windows-64.zip"),
    _asset("Xray-source.zip"),
    # Из настоящего релиза: сводки хешей и экзотические арх-сборки.
    _asset("Xray-linux-64.zip.dgst", "binary/octet-stream"),
    _asset("Xray-linux-loong64.zip", "binary/octet-stream"),
    _asset("Xray-linux-riscv64.zip", "binary/octet-stream"),
]


# --- версия из строки ядра ---------------------------------------------------
@pytest.mark.parametrize(
    ("text", "expected"),
    [
        ("Xray 26.3.27 (test)", (26, 3, 27)),
        ("sing-box version 1.14.1", (1, 14, 1)),
        # Прежнее поведение не ломаем.
        ("v1.2.3", (1, 2, 3)),
        ("1.0.8-1", (1, 0, 8)),
        ("1.11.2.0", (1, 11, 2)),
        # Четырёхчастная версия (хотфикс 4.0.11.1) разбирается целиком.
        ("4.0.11.1", (4, 0, 11, 1)),
    ],
)
def test_version_key_reads_version_anywhere(text, expected):
    assert updater._version_key(text) == expected


@pytest.mark.parametrize(
    ("installed", "latest"),
    [
        ("Xray 26.3.27 (test)", "v26.3.28"),
        ("sing-box version 1.14.1", "1.14.2"),
    ],
)
def test_core_versions_become_outdated(installed, latest):
    assert updater._is_outdated(installed, latest) is True


def test_version_key_still_none_for_text_without_version():
    assert updater._version_key("неизвестно") is None


def test_outdated_component_from_versions_snapshot(tmp_path):
    """Сквозной путь: снимок от install.sh + тег релиза → outdated."""
    state = tmp_path / ".local" / "state" / "omavpn"
    state.mkdir(parents=True)
    (state / "versions.json").write_text(
        '{"xray-core": "26.3.27", "sing-box": "1.14.1"}', encoding="utf-8"
    )
    assert updater.installed_versions(tmp_path).get("xray-core") == "26.3.27"
    assert updater._is_outdated("26.3.27", "v26.11.9") is True


# --- выбор ассета под архитектуру -------------------------------------------
def _pick(machine, monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: machine)
    url, _ = updater._pick_asset(XRAY_ASSETS)
    return url


def test_pick_asset_x86_64_selects_linux_64(monkeypatch):
    assert _pick("x86_64", monkeypatch) == (
        "https://example.invalid/Xray-linux-64.zip"
    )


def test_pick_asset_aarch64_selects_arm64(monkeypatch):
    assert _pick("aarch64", monkeypatch) == (
        "https://example.invalid/Xray-linux-arm64-v8a.zip"
    )


def test_pick_asset_i686_selects_linux_32(monkeypatch):
    assert _pick("i686", monkeypatch) == (
        "https://example.invalid/Xray-linux-32.zip"
    )


def test_pick_asset_without_arch_token_is_machine_independent(monkeypatch):
    """zapret2 (`zapret2-vX.tar.gz`) не имеет арх-токена — выбор прежний."""
    assets = [
        _asset("zapret2-v1.0.8-openwrt-embedded.tar.gz", "application/gzip"),
        _asset("zapret2-v1.0.8.tar.gz", "application/gzip"),
        _asset("sha256sum.txt", "text/plain"),
    ]
    for machine in ("x86_64", "aarch64"):
        monkeypatch.setattr(updater.platform, "machine", lambda m=machine: m)
        url, _ = updater._pick_asset(assets)
        assert url == "https://example.invalid/zapret2-v1.0.8.tar.gz"


def test_machine_arch_unknown_falls_back_to_x86_64(monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: "some-future-cpu")
    assert updater._machine_arch() == "x86_64"


@pytest.mark.parametrize(
    ("name", "expected"),
    [
        ("Xray-linux-64.zip", "x86_64"),
        ("Xray-linux-arm64-v8a.zip", "arm64"),
        ("tool-linux-amd64.tar.gz", "x86_64"),
        ("zapret2-v1.0.8.tar.gz", None),
        # Хвост версии не должен читаться как «32»/«64».
        ("tool-1.0.64.zip", None),
        ("tool-1.2.32.zip", None),
    ],
)
def test_asset_arch_tokens(name, expected):
    assert updater._asset_arch(name) == expected


@pytest.mark.parametrize(
    ("machine", "expected"),
    [
        ("x86_64", "Xray-linux-64.zip"),
        ("aarch64", "Xray-linux-arm64-v8a.zip"),
    ],
)
def test_pick_asset_never_takes_dgst_summary(machine, expected, monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: machine)
    url, _ = updater._pick_asset(XRAY_ASSETS)
    assert url == f"https://example.invalid/{expected}"
    assert not url.endswith(".dgst")


# --- пакетные версии в свежей проверке (epoch/pkgrel) ------------------------

@pytest.mark.parametrize(("installed", "latest", "expected"), [
    ("1.0.8-1", "v1.0.8-2", True),        # ревизия пакета новее
    ("1.0.8-2", "v1.0.8", False),
    ("1:1.0", "2:1.0", True),             # обе стороны с эпохой
    ("4.0.11", "v4.0.11.1", True),        # четырёхчастный хотфикс
    ("4.0.11.1", "v4.0.11", False),
    ("26.11.9", "v26.11.9", False),
    # Эпоха упаковки против тега без эпохи не скрывает обновление upstream.
    ("1:1.0.7-1", "v1.0.8", True),
    ("1:1.0.8-1", "v1.0.8", False),
    ("Xray 26.3.27 (test)", "v26.3.28", True),
    ("nightly-2026", "v4.0.11", False),   # неразбираемое — не «старое»
])
def test_is_outdated_compares_package_versions(installed, latest, expected):
    assert updater._is_outdated(installed, latest) is expected


def _fetch_tag(tag: str):
    def fetch(url: str):
        return {"tag_name": tag, "assets": []}
    return fetch


def _check_with(tmp_path, *, zapret_installed: str, zapret_tag: str):
    return updater.check(
        now=1000.0, root=tmp_path, settings={"update_check_hours": 0},
        fetch=_fetch_tag(zapret_tag), force=True,
        installed={"zapret": zapret_installed, "tgws": "", "xray-core": ""},
    )


def test_check_reports_newer_package_revision(tmp_path):
    """Свежая проверка: 1.0.8-1 против v1.0.8-2 — обновление есть."""
    result = _check_with(tmp_path, zapret_installed="1.0.8-1", zapret_tag="v1.0.8-2")
    assert result["components"]["zapret"]["outdated"] is True
    assert "zapret" in result["outdated"]


def test_check_does_not_offer_equal_or_newer_package(tmp_path):
    result = _check_with(tmp_path, zapret_installed="1.0.8-2", zapret_tag="v1.0.8-2")
    assert result["components"]["zapret"]["outdated"] is False
    result = _check_with(tmp_path, zapret_installed="1.0.9-1", zapret_tag="v1.0.8-2")
    assert result["components"]["zapret"]["outdated"] is False


def test_check_handles_package_epoch_against_plain_tag(tmp_path):
    """Упаковочная эпоха не скрывает обновление: сравнивается upstream."""
    older = _check_with(tmp_path, zapret_installed="1:1.0.7-1", zapret_tag="v1.0.8")
    assert older["components"]["zapret"]["outdated"] is True
    newer = _check_with(tmp_path / "again", zapret_installed="1:1.0.8-1", zapret_tag="v1.0.8")
    assert newer["components"]["zapret"]["outdated"] is False
