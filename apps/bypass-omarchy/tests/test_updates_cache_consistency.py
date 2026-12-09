"""Единый источник проверки обновлений: CLI-кэш виден API и панели.

Таймер `omavpn-autoupdate` запускает `omavpn-updater --auto-json`, который
пишет `<cache>/updater.json`. Раньше API читал только `<state>/updates.json`,
и панель показывала outdated: [] после успешной проверки.
"""

from __future__ import annotations

import hashlib

import pytest

from omavpn_core import api, paths, status, store, updater


def _write_cli_cache(root, checked: float = 1_796_500_000.0) -> None:
    path = paths.ensure_dir(paths.cache_dir(root)) / "updater.json"
    store.save_json(
        path,
        {
            "checked": checked,
            "partial": False,
            "updates": {
                "widget": {
                    "installed": "4.0.0-rc.1",
                    "latest": "4.0.0-rc.2",
                    "update": True,
                },
                "zapret": {
                    "installed": "1.0.0",
                    "latest": "1.0.1",
                    "update": True,
                },
                "tgwsproxy": {
                    "installed": "1.13.0",
                    "latest": "1.13.0",
                    "update": False,
                },
                "xray": {
                    "installed": "26.3.20",
                    "latest": "26.4.0",
                    "update": True,
                },
                "singbox": {
                    "installed": "1.14.1",
                    "latest": "1.14.1",
                    "update": False,
                },
            },
        },
    )


def test_cached_translates_cli_cache(tmp_path):
    _write_cli_cache(tmp_path)

    result = updater.cached(tmp_path)

    assert result["cached"] is True
    assert result["source"] == "cli-cache"
    assert set(result["outdated"]) == {"zapret", "xray-core"}
    assert result["program"]["outdated"] is True
    assert result["program"]["installed"] == "4.0.0-rc.1"
    assert result["components"]["tgws"]["outdated"] is False
    assert result["components"]["xray-core"]["latest"] == "26.4.0"
    assert result["components"]["tgws"]["installed"] == "1.13.0"


def test_api_updates_get_reads_timer_cache(tmp_path):
    _write_cli_cache(tmp_path)

    result = api.Api(root=tmp_path).call("updates.get")

    assert result["checked"] > 0
    assert result["program"]["outdated"] is True
    assert "xray-core" in result["outdated"]


def test_collect_state_prefers_v4_cache(monkeypatch, tmp_path):
    _write_cli_cache(tmp_path)
    # Скрипты статуса не запускаем: источник — кэш, а не subprocess.
    monkeypatch.setattr(status, "_run_json", lambda *a, **k: (None, "test"))

    result = status.collect_state(root=tmp_path)

    assert result["updates"]["checked"] > 0
    assert result["updates"]["program"]["outdated"] is True
    assert "zapret" in result["updates"]["outdated"]
    assert result["updates"]["components"]["zapret"]["outdated"] is True


def test_empty_cache_keeps_legacy_shape(tmp_path):
    """Нет проверок — collect_state отдаёт прежнюю (легаси) форму."""
    result = status.collect_state(root=tmp_path)

    assert result["updates"]["checked"] == 0
    assert result["updates"]["components"] == {}
    assert result["updates"]["outdated"] == []


def test_collect_state_adds_legacy_update_key_and_tolerates_missing_program(
    monkeypatch, tmp_path
):
    """Старый v4-кэш: checked строкой, нет program, есть только outdated."""
    path = paths.ensure_dir(paths.state_dir(tmp_path)) / "updates.json"
    store.save_json(
        path,
        {
            "checked": "1796500000",
            "components": {"zapret": {"installed": "1.0.0", "latest": "1.0.1",
                                      "outdated": True}},
            "outdated": ["zapret"],
        },
    )
    monkeypatch.setattr(status, "_run_json", lambda *a, **k: (None, "test"))

    result = status.collect_state(root=tmp_path)["updates"]

    assert result["checked"] == 1796500000.0
    assert result["components"]["zapret"]["outdated"] is True
    assert result["components"]["zapret"]["update"] is True
    assert "program" not in result, "отсутствующий program не выдумываем"


# --- метаданные после установки Xray ----------------------------------------

def test_record_xray_version_updates_cli_cache(tmp_path):
    """Canonical кэша нет — версия ложится в CLI-кэш, остальное не теряется."""
    _write_cli_cache(tmp_path)

    updater._record_xray_version("26.11.9", tmp_path)

    result = updater.cached(tmp_path)
    assert result["source"] == "cli-cache"
    xray = result["components"]["xray-core"]
    assert xray["installed"] == "26.11.9"
    assert xray["outdated"] is False and xray["update"] is False
    assert "xray-core" not in result["outdated"]
    assert "zapret" in result["outdated"]
    assert result["components"]["tgws"]["installed"] == "1.13.0"
    assert result["program"]["installed"] == "4.0.0-rc.1"

    raw = store.load_json(paths.cache_dir(tmp_path) / "updater.json").data
    assert raw["updates"]["xray"]["latest"] == "26.4.0"
    assert raw["updates"]["zapret"]["latest"] == "1.0.1"
    assert raw["updates"]["widget"]["installed"] == "4.0.0-rc.1"


def test_updates_get_shows_installed_version_after_install(tmp_path):
    """Сквозной контракт: установка видна и в updates.get, и в versions.json."""
    from test_updater import _download, _seed_updates_cache, _xray_payload

    data = _xray_payload(tmp_path)
    _seed_updates_cache(tmp_path)

    updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_download(data),
    )

    result = api.Api(root=tmp_path).call("updates.get")
    assert result["components"]["xray-core"]["installed"] == "26.11.9"
    assert result["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in result["outdated"]
    assert updater.installed_versions(tmp_path)["xray-core"] == "26.11.9"


# --- сверка кэша с versions.json после установки -----------------------------

def _write_versions(root, data: dict) -> None:
    store.save_json(paths.ensure_dir(paths.state_dir(root)) / "versions.json", data)


def _seed_stale_cache(root) -> None:
    store.save_json(
        paths.ensure_dir(paths.state_dir(root)) / "updates.json",
        {
            "checked": 1_796_500_000.0,
            "outdated": ["xray-core", "zapret", "program"],
            "components": {
                "xray-core": {
                    "installed": "26.3.27", "latest": "v26.11.9",
                    "outdated": True, "update": True,
                    "url": "https://example.invalid/xray.zip", "sha256": "a" * 64,
                },
                "zapret": {
                    "installed": "1.0.0", "latest": "v1.0.8",
                    "outdated": True, "update": True,
                    "url": "https://example.invalid/zapret.tgz", "sha256": "b" * 64,
                },
                "tgws": {
                    "installed": "1.13.0", "latest": "v1.13.1",
                    "outdated": True, "update": True,
                },
            },
            "program": {
                "installed": "4.0.10", "latest": "v4.0.11",
                "outdated": True, "update": True,
            },
            "error": "",
        },
    )


def test_cached_clears_outdated_from_versions_snapshot(tmp_path):
    """versions.json новее кэша — установленное снимается с обновления сразу."""
    _seed_stale_cache(tmp_path)
    _write_versions(tmp_path, {
        "program": "4.0.11", "xray-core": "26.11.9",
        "tgws": "", "zapret": "1.0.0",
    })

    result = updater.cached(tmp_path)

    xray = result["components"]["xray-core"]
    assert xray["installed"] == "26.11.9"
    assert xray["outdated"] is False and xray["update"] is False
    assert xray["url"] == "https://example.invalid/xray.zip"
    assert xray["sha256"] == "a" * 64
    assert result["program"]["installed"] == "4.0.11"
    assert result["program"]["outdated"] is False
    assert "xray-core" not in result["outdated"]
    assert "program" not in result["outdated"]
    # Реально старое и пустое в снимке не трогаем.
    assert "zapret" in result["outdated"]
    assert result["components"]["zapret"]["installed"] == "1.0.0"
    assert result["components"]["zapret"]["url"].endswith(".tgz")
    assert result["components"]["tgws"]["outdated"] is True
    assert result["checked"] == 1_796_500_000.0
    assert result["error"] == ""


def test_cached_clears_outdated_when_installed_not_older(tmp_path):
    """Установленное новее/равно latest: откат не предлагаем, latest не меняем."""
    _seed_stale_cache(tmp_path)
    # 4.0.12 > v4.0.11, 26.11.09 == v26.11.9 — оба «не старше».
    _write_versions(tmp_path, {"program": "4.0.12", "xray-core": "26.11.09"})

    result = updater.cached(tmp_path)

    assert result["program"]["installed"] == "4.0.12"
    assert result["program"]["latest"] == "v4.0.11"
    assert result["program"]["outdated"] is False
    assert "program" not in result["outdated"]
    assert result["components"]["xray-core"]["installed"] == "26.11.09"
    assert result["components"]["xray-core"]["latest"] == "v26.11.9"
    assert result["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in result["outdated"]
    # Реально старое не трогаем.
    assert "zapret" in result["outdated"]


def test_cached_keeps_outdated_when_installed_is_older(tmp_path):
    """Установленное младше latest — флаги остаются (и ничего не добавляем)."""
    _seed_stale_cache(tmp_path)
    _write_versions(tmp_path, {"program": "4.0.10", "xray-core": "26.3.20"})

    result = updater.cached(tmp_path)

    assert result["program"]["installed"] == "4.0.10"
    assert result["program"]["outdated"] is True
    assert "program" in result["outdated"]
    assert result["components"]["xray-core"]["installed"] == "26.3.20"
    assert result["components"]["xray-core"]["outdated"] is True
    assert "xray-core" in result["outdated"]


def test_cached_unparsable_version_falls_back_to_text_equality(tmp_path):
    """Неразбираемая версия не сравнивается числами: текстовое равенство."""
    _seed_stale_cache(tmp_path)
    _write_versions(tmp_path, {"program": "nightly-2026", "xray-core": "26.11.9"})

    result = updater.cached(tmp_path)

    assert result["program"]["installed"] == "nightly-2026"
    assert result["program"]["outdated"] is True, "неразбираемое — не повод снимать"
    assert "program" in result["outdated"]
    assert result["components"]["xray-core"]["outdated"] is False


def test_cached_reconciles_cli_cache_with_versions(tmp_path):
    """Fallback-кэш таймера тоже сверяется со снимком версий."""
    _write_cli_cache(tmp_path)
    _write_versions(tmp_path, {"xray-core": "26.4.0"})

    result = updater.cached(tmp_path)

    assert result["source"] == "cli-cache"
    assert result["components"]["xray-core"]["installed"] == "26.4.0"
    assert result["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in result["outdated"]
    assert "zapret" in result["outdated"]
    assert result["program"]["installed"] == "4.0.0-rc.1"


# --- строгая сверка пакетных версий (epoch/version/pkgrel) --------------------

@pytest.mark.parametrize(("installed", "latest", "expected"), [
    ("1.0.8-1", "1.0.8-2", False),      # ревизия пакета новее — обновление есть
    ("1.0.8-2", "1.0.8", True),         # наша ревизия новее latest без неё
    ("1.0.8-2", "v1.0.8-1", True),
    ("1:1.0", "2:1.0", False),          # epoch старше
    ("2:1.0", "1:9.9", True),           # epoch важнее версии
    ("4.0.12", "v4.0.11", True),
    ("4.0.10", "v4.0.11", False),
    ("26.11.09", "v26.11.9", True),     # ведущий ноль — то же число
    ("4.0", "4.0.0", True),             # выравнивание нулями
    ("nightly-2026", "v4.0.11", False),  # не разбираются — только текст
    ("v4.0.11", "4.0.11", True),         # текст после снятия v
])
def test_installed_not_older_compares_package_versions(installed, latest, expected):
    assert updater._installed_not_older(installed, latest) is expected


def _seed_zapret_cache(root, *, installed: str, latest: str) -> None:
    store.save_json(
        paths.ensure_dir(paths.state_dir(root)) / "updates.json",
        {
            "checked": 1_796_500_000.0,
            "outdated": ["zapret"],
            "components": {
                "zapret": {
                    "installed": installed, "latest": latest,
                    "outdated": True, "update": True,
                    "url": "https://example.invalid/zapret.tgz", "sha256": "b" * 64,
                },
            },
            "error": "",
        },
    )


def test_cached_keeps_zapret_pkgrel_update(tmp_path):
    """1.0.8-1 против 1.0.8-2: ревизия пакета — реальное обновление."""
    _seed_zapret_cache(tmp_path, installed="1.0.8-1", latest="v1.0.8-2")
    _write_versions(tmp_path, {"zapret": "1.0.8-1"})

    result = updater.cached(tmp_path)

    zapret = result["components"]["zapret"]
    assert zapret["installed"] == "1.0.8-1"
    assert zapret["latest"] == "v1.0.8-2"
    assert zapret["outdated"] is True and zapret["update"] is True
    assert "zapret" in result["outdated"]


@pytest.mark.parametrize("installed", ["1.0.8-2", "1.0.9"])
def test_cached_clears_zapret_when_pkgrel_not_older(tmp_path, installed):
    """Наша ревизия/версия не старше latest — флаги снимаются."""
    _seed_zapret_cache(tmp_path, installed="1.0.8-1", latest="v1.0.8-2")
    _write_versions(tmp_path, {"zapret": installed})

    result = updater.cached(tmp_path)

    zapret = result["components"]["zapret"]
    assert zapret["installed"] == installed
    assert zapret["outdated"] is False and zapret["update"] is False
    assert "zapret" not in result["outdated"]
    assert zapret["latest"] == "v1.0.8-2"
    assert zapret["url"].endswith(".tgz")
