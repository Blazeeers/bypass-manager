"""Чистое ядро updates (фаза 4, подшаг 4E, D-034).

Три слоя сверки (паттерн 3C/4B/4C/4D):
1. замороженные goldens (``tests/goldens/updates_corpus.json`` — захват
   ``tools/capture_goldens_updates.py`` с самосверткой vendored==core);
2. живое сравнение с вендоренными ``bypass_tray.app_update``/``updates``
   и ``omavpn_core.updater``;
3. юниты: различие tray-версий и ``versions.version_key``, пакетное
    сравнение, безопасность URL.

HTTP-загрузки, кэш-файлы, скачивание/распаковка, UAC-эскалация,
оркестрация (latest_release/check/start), флаг partial из результатов
проверки и сценарии «частичный сбой GitHub»/«отказ UAC»/«прерванная
публикация» — фаза 5 (сервисный уровень на фейковых портах Http/Process/
Elevation); здесь — чистые решения без I/O.
"""

from __future__ import annotations

import json
import sys
from pathlib import Path

import pytest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / "tests"))

import updates_corpus as corpus  # noqa: E402

from bypass_manager.core.domain import updates as core_updates  # noqa: E402
from bypass_manager.core.domain import versions as core_versions  # noqa: E402

GOLDEN_PATH = ROOT / "tests" / "goldens" / "updates_corpus.json"
GOLDEN = json.loads(GOLDEN_PATH.read_text(encoding="utf-8"))


def _load_tray():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-tray" / "src"))
    try:
        from bypass_tray import app_update, updates  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"вендоренный tray app_update/updates не импортируется: {exc}")
    return app_update, updates


def _load_omarchy():
    sys.path.insert(0, str(ROOT / "apps" / "bypass-omarchy" / "lib"))
    try:
        from omavpn_core import updater  # noqa: PLC0415
    except ImportError as exc:
        pytest.skip(f"omavpn_core.updater не импортируется: {exc}")
    return updater


# ---------------------------------------------------------------- goldens

@pytest.mark.parametrize("case", GOLDEN["tray"]["version_tuple"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["version_tuple"]])
def test_golden_version_tuple(case) -> None:
    # кортеж ядра → список: golden проехал через JSON (tuple→array)
    result = core_updates.version_tuple(case["input"])
    assert (list(result) if result is not None else None) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["is_newer"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["is_newer"]])
def test_golden_is_newer(case) -> None:
    installed, latest = case["input"]
    assert core_updates.is_newer(installed, latest) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["release_from"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["release_from"]])
def test_golden_release_from(case) -> None:
    assert core_updates.release_from(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["tray"]["safe_url"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["tray"]["safe_url"]])
def test_golden_safe_url(case) -> None:
    try:
        result = ("ok", core_updates.safe_url(case["input"]))
    except ValueError as exc:
        result = ("err", str(exc))
    assert result == tuple(case["output"])


@pytest.mark.parametrize("case", GOLDEN["tray"]["parse_release"],
                         ids=[item["name"] for item in GOLDEN["tray"]["parse_release"]])
def test_golden_parse_release(case) -> None:
    assert core_updates.parse_release(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["strip_v"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["strip_v"]])
def test_golden_strip_v(case) -> None:
    assert core_updates.strip_v(case["input"]) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["package_key"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["package_key"]])
def test_golden_package_key(case) -> None:
    # кортеж ядра (epoch, parts, pkgrel) → список: golden через JSON
    result = core_updates.package_key(case["input"])
    if result is None:
        assert case["output"] is None
    else:
        epoch, parts, pkgrel = result
        assert case["output"] == [epoch, list(parts), pkgrel]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["package_compare"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["package_compare"]])
def test_golden_package_compare(case) -> None:
    installed, latest = case["input"]
    assert core_updates.package_compare(installed, latest) == case["output"]


@pytest.mark.parametrize("case", GOLDEN["omarchy"]["is_outdated"],
                         ids=[str(item["input"]) for item
                              in GOLDEN["omarchy"]["is_outdated"]])
def test_golden_is_outdated(case) -> None:
    installed, latest = case["input"]
    assert core_updates.is_outdated(installed, latest) == case["output"]


# ------------------------------------------------------------ живое сравнение

def test_live_tray_updates_match_core() -> None:
    app_update, updates_mod = _load_tray()
    for index, text in enumerate(corpus.VERSION_TUPLE_CASES):
        assert app_update._version_tuple(text) == \
            core_updates.version_tuple(text), index
    for index, (installed, latest) in enumerate(corpus.IS_NEWER_CASES):
        assert app_update._is_newer(installed, latest) == \
            core_updates.is_newer(installed, latest), index
    for index, data in enumerate(corpus.RELEASE_FROM_CASES):
        assert app_update._release_from(data) == \
            core_updates.release_from(data), index
    for index, url in enumerate(corpus.SAFE_URL_CASES):
        try:
            vendored = ("ok", updates_mod._safe_url(url))
        except ValueError as exc:
            vendored = ("err", str(exc))
        try:
            core_out = ("ok", core_updates.safe_url(url))
        except ValueError as exc:
            core_out = ("err", str(exc))
        assert vendored == core_out, index
    for name, data in corpus.PARSE_RELEASE_CASES:
        assert app_update._parse_release(data) == \
            core_updates.parse_release(data), name


def test_live_omarchy_updates_match_core() -> None:
    updater = _load_omarchy()
    for index, text in enumerate(corpus.STRIP_V_CASES):
        assert updater._strip_v(text) == core_updates.strip_v(text), index
    for index, text in enumerate(corpus.PACKAGE_KEY_CASES):
        assert updater._package_key(text) == core_updates.package_key(text), index
    for index, (installed, latest) in enumerate(corpus.PACKAGE_COMPARE_CASES):
        assert updater._package_compare(installed, latest) == \
            core_updates.package_compare(installed, latest), index
    for index, (installed, latest) in enumerate(corpus.IS_OUTDATED_CASES):
        assert updater._is_outdated(installed, latest) == \
            core_updates.is_outdated(installed, latest), index


# ------------------------------------------------------- юниты (D-034)

def test_tray_version_tuple_differs_from_version_key() -> None:
    # tray-алгоритм (пререлиз по «-», все-цифровые части) != алгоритм
    # version_key (поиск в середине строки, срезка хвостовых нулей)
    assert core_updates.version_tuple("2.0.10-beta") == (2, 0, 10)
    assert core_versions.version_key("2.0.10-beta") is not None  # иной алгоритм
    # version_key находит версию в середине строки — version_tuple нет
    assert core_versions.version_key("Xray 26.3.27 (test)") == (26, 3, 27)
    assert core_updates.version_tuple("Xray 26.3.27 (test)") is None


def test_package_compare_pkgrel_matters() -> None:
    # «1.0.8-1» и «1.0.8-2» равны для version_key, но различимы пакетно
    assert core_versions.version_key("1.0.8-1") == core_versions.version_key("1.0.8-2")
    assert core_updates.package_compare("1.0.8-1", "1.0.8-2") == -1
    assert core_updates.is_outdated("1.0.8-1", "1.0.8-2") is True


def test_package_epoch_only_when_both() -> None:
    # эпоха только у одной стороны — игнорируется (тег релиза без эпохи)
    assert core_updates.package_compare("1:1.0.7-1", "v1.0.8") is not None
    assert core_updates.is_outdated("1:1.0.7-1", "1.0.8") is True  # 1.0.7 < 1.0.8


def test_safe_url_rejects_non_github() -> None:
    with pytest.raises(ValueError):
        core_updates.safe_url("https://evil.example.com/x")
    with pytest.raises(ValueError):
        core_updates.safe_url("http://github.com/x")
    assert core_updates.safe_url(
        "https://objects.githubusercontent.com/x").startswith("https://")


def test_parse_release_skips_prerelease_and_draft() -> None:
    release = {"tag_name": "v1.0", "prerelease": True, "draft": False,
               "assets": [{"name": "obhody-1.0.zip",
                           "browser_download_url":
                               "https://github.com/x/y/obhody-1.0.zip"}]}
    assert core_updates.parse_release(release) is None


def test_is_outdated_empty_is_not_outdated() -> None:
    # G5: пустая версия — не устарела
    assert core_updates.is_outdated("", "1.0.8") is False
    assert core_updates.is_outdated("1.0.8", "") is False


# ---- «ядро устарело» (PLAN §13, D-054) -------------------------------------

def test_core_outdated_pinned_newer() -> None:
    # закреплённая версия новее установленной — ядро устарело
    assert core_updates.core_outdated("0.1.0", "0.2.0") is True
    assert core_updates.core_outdated("v0.1.0", "v0.2.0") is True  # префикс v
    assert core_updates.core_outdated("0.1", "0.1.1") is True  # дополнение нулей


def test_core_outdated_not_outdated() -> None:
    assert core_updates.core_outdated("0.2.0", "0.2.0") is False  # равны
    assert core_updates.core_outdated("0.2.1", "0.2.0") is False  # свежее
    assert core_updates.core_outdated("0.3.0", "0.2.9") is False


def test_core_outdated_junk_is_honest_false() -> None:
    # битая/пустая версия — нельзя подтвердить устаревание (честный отказ)
    assert core_updates.core_outdated("", "0.1.0") is False
    assert core_updates.core_outdated(None, "0.2.0") is False
    assert core_updates.core_outdated("мусор", "0.2.0") is False
    assert core_updates.core_outdated("0.1.0", "") is False
    assert core_updates.core_outdated("0.1.0", None) is False


def test_core_outdated_prerelease_dropped() -> None:
    # пререлиз отбрасывается (такие релизы не ставим — семантика is_newer)
    assert core_updates.core_outdated("0.2.0-beta1", "0.2.0") is False
    assert core_updates.core_outdated("0.2.0", "0.2.0-rc1") is False
