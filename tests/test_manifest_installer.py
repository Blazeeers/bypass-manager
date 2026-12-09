"""Установщик компонентов через фейковые порты (фаза 1).

Приёмка PLAN.md §9/§5.4 на файловом уровне: хеш сверяется до публикации,
битый/чужой хеш — отказ, обрыв записи не оставляет полуправого файла,
занятый файл — честный отказ со старым файлом целым, параллельный запуск
отклоняется локом. Файловая система — настоящий tmp_path (rename/замена
настоящие), сеть — словарь в FakeHttp.
"""

from __future__ import annotations

import hashlib
import json
import os
from pathlib import Path

import pytest

from bypass_manager.core.services.manifest import (
    ComponentInstaller,
    ManifestError,
    load_manifest,
)

PAYLOAD = b"test-binary-payload" * 100
PAYLOAD_SHA = hashlib.sha256(PAYLOAD).hexdigest()
URL = ("https://github.com/Flowseal/tg-ws-proxy"
       "/releases/download/v1.10.4/TgWsProxy_linux_amd64")
ZAPRET_URL = ("https://github.com/Flowseal/zapret-discord-youtube"
              "/releases/download/2.0.0/zapret-discord-youtube-2.0.0.zip")
REFILTER_URL = ("https://github.com/1andrevich/Re-filter-lists"
                "/releases/download/25112026/geosite.dat")


def manifest_dict(pinned: str = "1.10.4", sha: str = PAYLOAD_SHA) -> dict:
    # Форма повторяет реальный манифест после сплита zapret (D-018):
    # assets (tgws, zapret), file (refilter), платформенная (legacy).
    return {
        "schema_version": 1,
        "components": {
            "tgws": {
                "repo": "Flowseal/tg-ws-proxy",
                "pinned": pinned,
                "assets": {
                    "linux/amd64": {
                        "file": "TgWsProxy_linux_amd64",
                        "sha256": sha,
                    },
                },
            },
            "zapret": {
                "repo": "Flowseal/zapret-discord-youtube",
                "pinned": "2.0.0",
                "release_tag": "2.0.0",
                "assets": {
                    "windows/amd64": {
                        "file": "zapret-discord-youtube-2.0.0.zip",
                        "sha256": sha,
                    },
                },
            },
            "refilter": {
                "repo": "1andrevich/Re-filter-lists",
                "pinned": "25112026",
                "release_tag": "25112026",
                "file": "geosite.dat",
                "sha256": sha,
            },
            "legacy": {
                "windows": {"repo": "a/b", "pinned": "1.0"},
                "linux": {"repo": "c/d", "mode": "manual", "pinned": "1.0"},
            },
        },
    }


class FakeHttp:
    def __init__(self, responses: dict[str, tuple[int, bytes]] | None = None):
        self.responses = responses or {}
        self.requests: list[str] = []
        self.kwargs: list[dict] = []

    def get(self, url: str, *, timeout: float = 25.0,
            max_bytes: int = 512 * 1024) -> tuple[int, bytes]:
        self.requests.append(url)
        self.kwargs.append({"timeout": timeout, "max_bytes": max_bytes})
        return self.responses.get(url, (404, b""))


class RecordingFs:
    """Настоящая ФС в tmp_path + учёт вызовов и инъекция сбоев."""

    def __init__(self, root: Path) -> None:
        self.root = root
        self.backups: list[Path] = []
        self.fail_rename = False
        self.fail_write = False

    def read_text(self, path: Path) -> str:
        return path.read_text(encoding="utf-8")

    def read_bytes(self, path: Path) -> bytes:
        return path.read_bytes()

    def write_text(self, path: Path, text: str, *,
                   atomic: bool = True) -> None:
        path.write_text(text, encoding="utf-8")

    def write_bytes(self, path: Path, data: bytes, *,
                    atomic: bool = True) -> None:
        if self.fail_write:
            raise OSError("нет места на диске")
        path.write_bytes(data)

    def exists(self, path: Path) -> bool:
        return path.exists()

    def remove(self, path: Path, *, missing_ok: bool = True) -> None:
        try:
            path.unlink()
        except FileNotFoundError:
            if not missing_ok:
                raise

    def mkdir(self, path: Path, *, parents: bool = True) -> None:
        path.mkdir(parents=True, exist_ok=True)

    def rename(self, src: Path, dst: Path) -> None:
        if self.fail_rename:
            raise OSError("файл занят другим процессом")
        # Семантика порта Fs.rename — атомарная ЗАМЕНА цели: на Windows
        # os.rename существующий файл не заменяет (WinError 183), нужен
        # os.replace. CI windows-latest поймал это 09.12.2026.
        os.replace(src, dst)

    def listdir(self, path: Path) -> list[Path]:
        return sorted(path.iterdir())

    def backup(self, path: Path, *, limit: int = 3) -> None:
        self.backups.append(path)
        path.with_name(path.name + ".bak1").write_bytes(path.read_bytes())


class FakeLocks:
    def __init__(self, busy: set[str] | None = None) -> None:
        self.busy = set(busy or ())
        self.acquired: list[str] = []
        self.released: list[str] = []

    def acquire(self, key: str, timeout: float = 10.0) -> bool:
        if key in self.busy:
            return False
        self.acquired.append(key)
        return True

    def release(self, key: str) -> None:
        self.released.append(key)


@pytest.fixture()
def env(tmp_path: Path):
    target = tmp_path / "bin"
    http = FakeHttp({URL: (200, PAYLOAD)})
    fs = RecordingFs(tmp_path)
    locks = FakeLocks()
    installer = ComponentInstaller(manifest_dict(), http=http, fs=fs,
                                   locks=locks)
    return {"target": target, "http": http, "fs": fs, "locks": locks,
            "installer": installer}


class TestInstall:
    def test_happy_path(self, env) -> None:
        result = env["installer"].install("tgws", "linux/amd64",
                                          env["target"])
        final = env["target"] / "TgWsProxy_linux_amd64"
        assert result["ok"] and result["backup"] is False
        assert final.read_bytes() == PAYLOAD
        assert env["http"].requests == [URL]
        assert env["locks"].released == ["manifest:tgws"]

    def test_existing_file_backed_up(self, env) -> None:
        env["target"].mkdir(parents=True)
        (env["target"] / "TgWsProxy_linux_amd64").write_bytes(b"old")
        result = env["installer"].install("tgws", "linux/amd64",
                                          env["target"])
        assert result["backup"] is True
        assert env["fs"].backups == [env["target"] / "TgWsProxy_linux_amd64"]
        assert (env["target"] / "TgWsProxy_linux_amd64.bak1") \
            .read_bytes() == b"old"

    def test_sha_mismatch_refuses_before_publish(self, env) -> None:
        env["http"].responses[URL] = (200, b"chuzhoy fayl")
        with pytest.raises(ManifestError, match="sha256 не совпал"):
            env["installer"].install("tgws", "linux/amd64", env["target"])
        assert not (env["target"] / "TgWsProxy_linux_amd64").exists()
        assert env["locks"].released == ["manifest:tgws"]

    def test_todo_sha_is_unavailable(self) -> None:
        installer = ComponentInstaller(manifest_dict(sha="TODO"),
                                       http=FakeHttp(), fs=RecordingFs(
                                           Path("/nonexistent")),
                                       locks=FakeLocks())
        with pytest.raises(ManifestError, match="недоступен"):
            installer.install("tgws", "linux/amd64", Path("/nonexistent"))

    def test_todo_pinned_is_unavailable(self) -> None:
        installer = ComponentInstaller(manifest_dict(pinned="TODO"),
                                       http=FakeHttp(), fs=RecordingFs(
                                           Path("/nonexistent")),
                                       locks=FakeLocks())
        with pytest.raises(ManifestError, match="версия не закреплена"):
            installer.install("tgws", "linux/amd64", Path("/nonexistent"))

    def test_unknown_platform_refused(self, env) -> None:
        with pytest.raises(ManifestError, match="нет ассета"):
            env["installer"].install("tgws", "windows/amd64",
                                     env["target"])
        assert env["http"].requests == []  # до сети дело не дошло

    def test_unknown_component_refused(self, env) -> None:
        with pytest.raises(ManifestError, match="не найден"):
            env["installer"].install("nope", "linux/amd64", env["target"])

    def test_unsafe_file_name_refused_before_download(self, tmp_path) -> None:
        # Ревью-проход: проверка имени файла — до сети и лока.
        bad = manifest_dict()
        bad["components"]["tgws"]["assets"]["linux/amd64"]["file"] = \
            "../evil"
        http = FakeHttp({URL: (200, PAYLOAD)})
        locks = FakeLocks()
        installer = ComponentInstaller(
            bad, http=http,
            fs=RecordingFs(tmp_path), locks=locks)
        with pytest.raises(ManifestError, match="небезопасное имя"):
            installer.install("tgws", "linux/amd64", tmp_path)
        assert http.requests == []
        assert locks.acquired == []

    def test_platform_form_refused(self, env) -> None:
        # Платформенная форма (windows/linux-подсловари) ядром не ставится.
        with pytest.raises(ManifestError, match="платформенная"):
            env["installer"].install("legacy", "linux/amd64", env["target"])

    def test_zapret_assets_form(self, tmp_path) -> None:
        # Шаг B (D-018): zapret — форма assets, тег числовой (release_tag).
        http = FakeHttp({ZAPRET_URL: (200, PAYLOAD)})
        installer = ComponentInstaller(
            manifest_dict(), http=http, fs=RecordingFs(tmp_path),
            locks=FakeLocks())
        result = installer.install("zapret", "windows/amd64", tmp_path)
        assert result["ok"]
        assert (tmp_path / "zapret-discord-youtube-2.0.0.zip") \
            .read_bytes() == PAYLOAD

    def test_file_form_happy_path(self, tmp_path) -> None:
        # Шаг B: форма file (refilter) — одиночный файл релиза.
        http = FakeHttp({REFILTER_URL: (200, PAYLOAD)})
        installer = ComponentInstaller(
            manifest_dict(), http=http, fs=RecordingFs(tmp_path),
            locks=FakeLocks())
        result = installer.install("refilter", "linux/amd64", tmp_path)
        assert result["ok"]
        assert (tmp_path / "geosite.dat").read_bytes() == PAYLOAD

    def test_file_form_empty_name_refused(self, tmp_path) -> None:
        # Цикл 1: пустое file не должно просачиваться голым ValueError
        # из asset_url — отказ обязан быть ManifestError с контекстом.
        bad = manifest_dict()
        bad["components"]["refilter"]["file"] = ""
        installer = ComponentInstaller(
            bad, http=FakeHttp(), fs=RecordingFs(tmp_path),
            locks=FakeLocks())
        with pytest.raises(ManifestError) as caught:
            installer.install("refilter", "linux/amd64", tmp_path)
        assert "небезопасное имя" in str(caught.value)

    def test_file_form_sha_mismatch_refuses(self, tmp_path) -> None:
        bad = manifest_dict()
        bad["components"]["refilter"]["sha256"] = "0" * 64
        http = FakeHttp({REFILTER_URL: (200, PAYLOAD)})
        installer = ComponentInstaller(
            bad, http=http, fs=RecordingFs(tmp_path), locks=FakeLocks())
        with pytest.raises(ManifestError, match="sha256 не совпал"):
            installer.install("refilter", "linux/amd64", tmp_path)
        assert not (tmp_path / "geosite.dat").exists()

    def test_http_404(self, env) -> None:
        env["http"].responses.pop(URL)
        with pytest.raises(ManifestError, match="HTTP 404"):
            env["installer"].install("tgws", "linux/amd64", env["target"])

    def test_asset_download_uses_large_max_bytes(self, env) -> None:
        # Дефолт порта Http (512 КБ) — для подписок; архивы компонентов
        # десятки мегабайт, установщик обязан передать свой потолок.
        env["installer"].install("tgws", "linux/amd64", env["target"])
        assert env["http"].kwargs[0]["max_bytes"] > 1024 * 1024


class TestConcurrencyAndInterruption:
    def test_busy_lock_refuses_without_download(self, env) -> None:
        env["locks"].busy.add("manifest:tgws")
        with pytest.raises(ManifestError, match="уже выполняется"):
            env["installer"].install("tgws", "linux/amd64", env["target"])
        assert env["http"].requests == []
        assert env["locks"].released == []  # чужой лок не освобождаем

    def test_rename_failure_keeps_old_file_and_cleans_staging(
            self, env) -> None:
        old = "старый рабочий файл".encode("utf-8")
        env["target"].mkdir(parents=True)
        final = env["target"] / "TgWsProxy_linux_amd64"
        final.write_bytes(old)
        env["fs"].fail_rename = True  # занятый файл (Windows, §5.4.5)
        with pytest.raises(ManifestError, match="не удалось установить"):
            env["installer"].install("tgws", "linux/amd64", env["target"])
        assert final.read_bytes() == old
        assert not (env["target"] / "TgWsProxy_linux_amd64.part").exists()
        assert env["locks"].released == ["manifest:tgws"]

    def test_write_failure_leaves_no_half_file(self, env) -> None:
        env["fs"].fail_write = True
        with pytest.raises(ManifestError, match="не удалось установить"):
            env["installer"].install("tgws", "linux/amd64", env["target"])
        assert not (env["target"] / "TgWsProxy_linux_amd64").exists()

    def test_network_error_is_manifest_error(self, env) -> None:
        class BrokenHttp(FakeHttp):
            def get(self, url, *, timeout=25.0, max_bytes=512 * 1024):
                self.requests.append(url)
                raise OSError("сеть недоступна")

        env["installer"] = ComponentInstaller(
            manifest_dict(), http=BrokenHttp(), fs=env["fs"],
            locks=env["locks"])
        with pytest.raises(ManifestError, match="не удалось скачать"):
            env["installer"].install("tgws", "linux/amd64", env["target"])
        assert env["locks"].released == ["manifest:tgws"]


class TestLoader:
    def test_valid_manifest(self, tmp_path: Path) -> None:
        path = tmp_path / "components.json"
        path.write_text(json.dumps(manifest_dict()), encoding="utf-8")
        data = load_manifest(RecordingFs(tmp_path), path)
        assert data["components"]["tgws"]["pinned"] == "1.10.4"

    def test_broken_json(self, tmp_path: Path) -> None:
        path = tmp_path / "components.json"
        path.write_text("{битый", encoding="utf-8")
        with pytest.raises(ManifestError, match="битый JSON"):
            load_manifest(RecordingFs(tmp_path), path)

    def test_invalid_schema(self, tmp_path: Path) -> None:
        path = tmp_path / "components.json"
        path.write_text(json.dumps({"schema_version": 0}),
                        encoding="utf-8")
        with pytest.raises(ManifestError, match="невалиден"):
            load_manifest(RecordingFs(tmp_path), path)

    def test_missing_file(self, tmp_path: Path) -> None:
        with pytest.raises(ManifestError, match="не удалось прочитать"):
            load_manifest(RecordingFs(tmp_path), tmp_path / "нет.json")
