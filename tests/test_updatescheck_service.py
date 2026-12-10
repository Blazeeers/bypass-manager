"""Проверка обновлений (фаза 5, подшаг 5D.4, хвост D-034).

Сценарии PLAN §9 на фейковых портах: «частичный сбой GitHub» (HTTP-ошибка
одного источника), «прерванная публикация» (релиз без архива по точному
имени). Решения — домен (4E), кэш — правила omarchy (период 24 ч,
сбойная проверка — PARTIAL_TTL 600 с).
"""

from __future__ import annotations

import json
from pathlib import Path

from bypass_manager.core.services.updatescheck import (
    CACHE_FILENAME,
    DEFAULT_HOURS,
    PARTIAL_TTL,
    REASON_FETCH,
    REASON_NO_ASSET,
    REASON_NO_RELEASE,
    UpdatesChecker,
)


class FakeClock:
    def __init__(self, start: float = 10000.0) -> None:
        self.t = start

    def now(self) -> float:
        return self.t

    def sleep(self, seconds: float) -> None:
        self.t += seconds

    def advance(self, seconds: float) -> None:
        self.t += seconds


class FakeHttp:
    """Http-шов: код/тело по URL-подстроке репозитория; ошибки — по флагу."""

    def __init__(self, releases: dict[str, tuple[int, bytes]] | None = None,
                 network_error: bool = False) -> None:
        self._releases = releases or {}
        self._network_error = network_error
        self.calls: list[str] = []

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        self.calls.append(url)
        if self._network_error:
            raise OSError("сети нет")
        for repo, (code, body) in self._releases.items():
            if repo in url:
                return code, body
        return 404, b""


class MemoryFs:
    def __init__(self, fail_write: bool = False) -> None:
        self.files: dict[Path, str] = {}
        self.fail_write = fail_write

    def read_text(self, path: Path) -> str:
        # контракт Fs: отсутствующий файл — OSError (как у настоящего LocalFs)
        if path not in self.files:
            raise FileNotFoundError(path)
        return self.files[path]

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        if self.fail_write:
            raise OSError("диск кончился")
        self.files[path] = text

    def exists(self, path: Path) -> bool:
        return path in self.files

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        self.files.pop(path, None)

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        pass

    def rename(self, src: Path, dst: Path) -> None:
        self.files[dst] = self.files.pop(src)

    def listdir(self, path: Path):
        return []

    def backup(self, path: Path, *, limit: int = 3) -> None:
        pass

    def read_bytes(self, path: Path) -> bytes:
        return self.files[path].encode("utf-8")

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        self.write_text(path, data.decode("utf-8"))


def _release(tag: str, assets: list[dict] | None = None, **extra) -> bytes:
    data = {"tag_name": tag, "assets": assets or []}
    data.update(extra)
    return json.dumps(data).encode("utf-8")


def _app_assets(version: str) -> list[dict]:
    # точное имя архива tray: obhody-<version>.zip (доменный ASSET_TEMPLATE)
    return [{"name": f"obhody-{version}.zip",
             "browser_download_url": f"https://github.com/x/y/releases/download/v{version}/obhody-{version}.zip",
             "size": 1024}]


def _checker(tmp_path, releases=None, network_error=False, fail_write=False,
             hours=DEFAULT_HOURS, clock=None):
    http = FakeHttp(releases, network_error)
    fs = MemoryFs(fail_write)
    return UpdatesChecker(http=http, fs=fs, clock=clock or FakeClock(),
                          cache_dir=tmp_path, hours=hours), http, fs


REPO_APP = "Blazeeers/bypass-tray"
REPO_PKG = "bol-van/zapret2"


# --------------------------------------------------------------- fetch_latest

def test_fetch_latest_success_and_failures(tmp_path) -> None:
    releases = {REPO_APP: (200, _release("v2.0.10"))}
    checker, http, _ = _checker(tmp_path, releases)
    assert checker.fetch_latest(REPO_APP)["tag_name"] == "v2.0.10"
    # 404 — нет релиза
    assert checker.fetch_latest("unknown/repo") is None
    # битый JSON — None
    checker2, _, _ = _checker(tmp_path,
                              {REPO_APP: (200, "{битый".encode("utf-8"))})
    assert checker2.fetch_latest(REPO_APP) is None
    # сеть недоступна — None (частичный сбой GitHub)
    checker3, _, _ = _checker(tmp_path, network_error=True)
    assert checker3.fetch_latest(REPO_APP) is None
    assert checker3.fetch_latest(REPO_APP) is None


# ------------------------------------------------------------- kind=package

def test_package_check_outdated(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, _, _ = _checker(tmp_path, releases)
    result = checker.check(REPO_PKG, "1:1.0.8-1")
    assert result["outdated"] is True  # pkgrel 1 < 2 (доменный package_compare)
    assert result["tag"] == "v1.0.8-2" and result["version"] == "1.0.8-2"
    assert result["reason"] == "" and result["cached"] is False
    # та же версия — не устарела
    checker2, _, _ = _checker(tmp_path, releases)
    assert checker2.check(REPO_PKG, "1.0.8-2")["outdated"] is False
    # установленное новее — не устарело
    checker3, _, _ = _checker(tmp_path, releases)
    assert checker3.check(REPO_PKG, "1.0.8-3")["outdated"] is False


def test_package_check_fetch_failure_is_partial(tmp_path) -> None:
    checker, _, _ = _checker(tmp_path, network_error=True)
    result = checker.check(REPO_PKG, "1.0.8-1")
    # частичный сбой GitHub: проверить не вышло — честная причина
    assert result["outdated"] is None
    assert result["reason"] == REASON_FETCH


def test_draft_prerelease_not_a_release(tmp_path) -> None:
    releases = {
        REPO_APP: (200, _release("v3.0.0", prerelease=True)),
    }
    checker, _, _ = _checker(tmp_path, releases)
    result = checker.check(REPO_APP, "2.0.9", kind="app")
    assert result["outdated"] is None
    assert result["reason"] == REASON_NO_RELEASE


# ----------------------------------------------------------------- kind=app

def test_app_check_with_asset(tmp_path) -> None:
    releases = {REPO_APP: (200, _release("v2.0.10", _app_assets("2.0.10")))}
    checker, _, _ = _checker(tmp_path, releases)
    result = checker.check(REPO_APP, "2.0.9", kind="app")
    assert result["outdated"] is True  # доменный is_newer (tray-кортежи)
    assert result["version"] == "2.0.10"
    checker2, _, _ = _checker(tmp_path, releases)
    assert checker2.check(REPO_APP, "2.0.10", kind="app")["outdated"] is False


def test_app_interrupted_publish_is_honest(tmp_path) -> None:
    # «прерванная публикация»: тег есть, архива по точному имени нет
    releases = {REPO_APP: (200, _release("v2.0.11",
                                         [{"name": "other.zip",
                                           "browser_download_url": "https://x/y"}]))}
    checker, _, _ = _checker(tmp_path, releases)
    result = checker.check(REPO_APP, "2.0.9", kind="app")
    assert result["outdated"] is None
    assert result["reason"] == REASON_NO_ASSET
    assert result["tag"] == "v2.0.11"


# ---------------------------------------------------------------------- кэш

def test_cache_fresh_not_refetched(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, http, _ = _checker(tmp_path, releases)
    first = checker.check(REPO_PKG, "1.0.8-1")
    second = checker.check(REPO_PKG, "1.0.8-1")
    assert first["cached"] is False and second["cached"] is True
    assert len(http.calls) == 1  # период не истёк — второго запроса нет
    # force — перечитать
    third = checker.check(REPO_PKG, "1.0.8-1", force=True)
    assert third["cached"] is False and len(http.calls) == 2


def test_cache_period_hours(tmp_path) -> None:
    clock = FakeClock()
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, http, _ = _checker(tmp_path, releases, clock=clock)
    checker.check(REPO_PKG, "1.0.8-1")
    clock.advance(23 * 3600)
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 1  # 23 ч < 24 ч — кэш жив
    clock.advance(2 * 3600)
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 2  # период истёк — перечитали


def test_failed_check_cached_shorter(tmp_path) -> None:
    clock = FakeClock()
    checker, http, _ = _checker(tmp_path, network_error=True, clock=clock)
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 1
    clock.advance(PARTIAL_TTL - 60)  # раньше PARTIAL_TTL — кэш сбойной жив
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 1
    clock.advance(120)  # после PARTIAL_TTL — перечитать
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 2


def test_broken_cache_refetched(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, http, fs = _checker(tmp_path, releases)
    checker.check(REPO_PKG, "1.0.8-1")
    fs.files[checker._path] = "{битый json"  # noqa: SLF001 — тест кэша
    result = checker.check(REPO_PKG, "1.0.8-1")  # битый кэш — перезагрузка
    assert result["cached"] is False and result["outdated"] is True
    assert len(http.calls) == 2


def test_cache_write_failure_does_not_break_check(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, _, _ = _checker(tmp_path, releases, fail_write=True)
    result = checker.check(REPO_PKG, "1.0.8-1")
    # best-effort: результат есть, даже если кэш не записан
    assert result["outdated"] is True and result["cached"] is False


def test_cache_file_name(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, _, fs = _checker(tmp_path, releases)
    checker.check(REPO_PKG, "1.0.8-1")
    assert (tmp_path / CACHE_FILENAME) in fs.files  # updates.json (omarchy)


# ----------------------------------------------------------------- check_all

def test_check_all_partial_flag(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, _, _ = _checker(tmp_path, releases)
    report = checker.check_all({
        "zapret2": {"repo": REPO_PKG, "installed": "1.0.8-1"},
        "tgws": {"repo": "unknown/repo", "installed": "1.10.4"},
    })
    # «частичный сбой GitHub»: один источник не проверился — partial
    assert report["partial"] is True
    assert report["results"]["zapret2"]["outdated"] is True
    assert report["results"]["tgws"]["outdated"] is None
    assert report["results"]["tgws"]["reason"] == REASON_FETCH
    assert report["checked_at"] == 10000.0


def test_check_all_full_ok_no_partial(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, _, _ = _checker(tmp_path, releases)
    report = checker.check_all({
        "zapret2": {"repo": REPO_PKG, "installed": "1.0.8-2"},
    })
    assert report["partial"] is False
    assert report["results"]["zapret2"]["outdated"] is False


def test_check_all_empty_sources(tmp_path) -> None:
    checker, _, _ = _checker(tmp_path)
    report = checker.check_all({})
    assert report["results"] == {}
    assert report["partial"] is False  # нечего проверять — и не частичный сбой
    assert report["checked_at"] == 10000.0


def test_zero_hours_always_refetches(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, http, _ = _checker(tmp_path, releases, hours=0)
    checker.check(REPO_PKG, "1.0.8-1")
    checker.check(REPO_PKG, "1.0.8-1")
    assert len(http.calls) == 2  # период 0 — кэш не действует


def test_broken_cache_entry_refetched(tmp_path) -> None:
    releases = {REPO_PKG: (200, _release("v1.0.8-2"))}
    checker, http, fs = _checker(tmp_path, releases)
    checker.check(REPO_PKG, "1.0.8-1")
    # запись кэша — мусор (не dict-результат) — честная перезагрузка
    fs.files[checker._path] = json.dumps(  # noqa: SLF001 — тест кэша
        {REPO_PKG: {"at": 99999999.0, "result": "мусор"}})
    result = checker.check(REPO_PKG, "1.0.8-1")
    assert result["cached"] is False and result["outdated"] is True
    assert len(http.calls) == 2


def test_check_all_default_repo_is_name(tmp_path) -> None:
    releases = {"myrepo": (200, _release("v1.0.0"))}
    checker, http, _ = _checker(tmp_path, releases)
    report = checker.check_all({"myrepo": {"installed": "0.9.0"}})
    assert http.calls[0].endswith("/repos/myrepo/releases/latest")
    assert report["results"]["myrepo"]["outdated"] is True
