"""Регрессии defensive-патча 4.0.0-rc.1 (тестовый код, прод не меняется).

Проверяется поведение, а не внутренности: замки обновлений, честный отказ
для ``program`` из установленной копии, второй агент на живом сокете,
фильтр tar и дедлайн CLI. Сеть, systemctl, установка и живой VPN не нужны:
все внешние эффекты подменены заглушками, корень — ``tmp_path``.
"""

from __future__ import annotations

import hashlib
import io
import json
import os
import shutil
import socket
import subprocess
import sys
import tarfile
import threading
import time
from pathlib import Path

import pytest

from omavpn_core import config, updater
from omavpn_core.api import Api, JsonRpcServer

REPO_ROOT = Path(__file__).resolve().parents[1]
CTL = REPO_ROOT / "bin" / "omavpnctl"


def _sha(data: bytes) -> str:
    return hashlib.sha256(data).hexdigest()


# --- конкурентные обновления ------------------------------------------------
def _zapret_downloader(payload: bytes):
    def downloader(url, dest):
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(payload)
        return dest

    return downloader


def test_second_update_component_does_not_start_parallel_install(tmp_path):
    """Пока первый вызов держит замок, второй отвечает busy и не качает."""
    payload = b"artifact-bytes"
    started = threading.Event()
    release = threading.Event()
    installs: list[str] = []

    def slow_downloader(url, dest):
        dest.parent.mkdir(parents=True, exist_ok=True)
        dest.write_bytes(payload)
        started.set()
        assert release.wait(10), "первый вызов не дождался освобождения"
        return dest

    def installer(name, path, root):
        installs.append(name)
        return {"ok": True}

    first: dict = {}

    def run_first():
        first.update(
            updater.update_component(
                "zapret", root=tmp_path, url="https://example/zapret.tar.gz",
                sha256=_sha(payload), downloader=slow_downloader,
                installer=installer, verify=lambda name, root: {"ok": True},
            )
        )

    thread = threading.Thread(target=run_first, name="first-update")
    thread.start()
    try:
        assert started.wait(10), "первый вызов не дошёл до загрузки"

        def second_downloader(url, dest):
            raise AssertionError("второй вызов начал скачивание при занятом замке")

        second = updater.update_component(
            "zapret", root=tmp_path, url="https://example/zapret.tar.gz",
            sha256=_sha(payload), downloader=second_downloader,
            installer=installer, verify=lambda name, root: {"ok": True},
        )
    finally:
        release.set()
        thread.join(10)

    assert second["ok"] is False
    assert second.get("busy") is True, second
    assert second["failed"] == ["zapret"]
    assert installs == ["zapret"], "установщик компонента вызван не один раз"
    assert first.get("ok") is True, first


def test_second_update_all_is_busy_and_does_not_go_to_network(tmp_path):
    """Второй прогон «обновить всё» получает busy, не трогая сеть."""
    started = threading.Event()
    release = threading.Event()
    first: dict = {}

    def slow_fetch(url):
        started.set()
        assert release.wait(10), "первая проверка не дождалась освобождения"
        return {"tag_name": "v0.0.0", "assets": []}

    def run_first():
        first.update(updater.update_all(root=tmp_path, fetch=slow_fetch, force=True))

    thread = threading.Thread(target=run_first, name="first-update-all")
    thread.start()
    try:
        assert started.wait(10), "первая проверка не дошла до сети"

        def forbidden_fetch(url):
            raise AssertionError("второй прогон пошёл в сеть при занятом замке")

        second = updater.update_all(root=tmp_path, fetch=forbidden_fetch, force=True)
    finally:
        release.set()
        thread.join(10)

    assert second["ok"] is False
    assert second.get("busy") is True, second
    assert second["errors"] == {"all": "уже идёт обновление компонентов (update.lock)"}
    assert "busy" not in first


# --- program из установленной копии ----------------------------------------
def test_program_from_installed_copy_is_manual_and_downloads_nothing(tmp_path):
    """Без install.sh рядом и без CLI — manual, ни загрузки, ни share."""
    prefix = tmp_path / "prefix"
    package = prefix / "lib" / "omavpn_core"
    shutil.copytree(REPO_ROOT / "lib" / "omavpn_core", package)
    assert not (prefix / "install.sh").exists()

    root = tmp_path / "root"
    code = (
        "import json, sys\n"
        "from omavpn_core import updater\n"
        "result = updater.update_component('program', root=sys.argv[1])\n"
        "print(json.dumps(result, ensure_ascii=False))\n"
    )
    env = dict(os.environ)
    env["PYTHONPATH"] = str(prefix / "lib")
    # Без изоляции PATH shutil.which нашёл бы настоящий ~/.local/bin/omavpn-updater
    # и тест ушёл бы в живой обновлятор вместо ручной ветки.
    env["PATH"] = "/usr/bin:/bin"
    done = subprocess.run(
        [sys.executable, "-c", code, str(root)],
        capture_output=True, text=True, env=env, timeout=30, cwd=str(tmp_path),
    )
    assert done.returncode == 0, done.stderr
    result = json.loads(done.stdout)

    assert result["ok"] is False
    assert result.get("manual") is True, result
    assert "busy" not in result
    error = result["errors"]["program"]
    assert "свежего репозитория" in error, error
    assert "~/.local/install.sh" not in error, error
    # Ничего не установлено и не скачано: рабочий каталог share не создан.
    assert not (Path(root) / ".local" / "share" / "omavpn").exists()


# --- tar: спецфайлы и обычная распаковка ------------------------------------
def _tar_bytes(kind: str) -> bytes:
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        if kind == "plain":
            data = b"payload"
            info = tarfile.TarInfo("payload.txt")
            info.size = len(data)
            archive.addfile(info, io.BytesIO(data))
        elif kind == "symlink":
            info = tarfile.TarInfo("link")
            info.type = tarfile.SYMTYPE
            info.linkname = "/etc/passwd"
            archive.addfile(info)
        elif kind == "hardlink":
            info = tarfile.TarInfo("hard")
            info.type = tarfile.LNKTYPE
            info.linkname = "payload.txt"
            archive.addfile(info)
        elif kind == "device":
            info = tarfile.TarInfo("dev")
            info.type = tarfile.CHRTYPE
            info.devmajor, info.devminor = 1, 3
            archive.addfile(info)
        elif kind == "fifo":
            info = tarfile.TarInfo("pipe")
            info.type = tarfile.FIFOTYPE
            archive.addfile(info)
        else:  # pragma: no cover - защита от опечатки в параметрах
            raise AssertionError(kind)
    return buffer.getvalue()


@pytest.mark.parametrize("kind", ["symlink", "hardlink", "device", "fifo"])
def test_update_rejects_special_members_in_tar(tmp_path, kind):
    """Ссылки и устройства в архиве отклоняются до записи на диск."""
    data = _tar_bytes(kind)
    archive = tmp_path / f"{kind}.tar"
    archive.write_bytes(data)

    def downloader(url, dest):
        shutil.copyfile(archive, dest)
        return dest

    result = updater.update_component(
        "zapret", root=tmp_path, url="https://example/zapret.tar.gz",
        sha256=_sha(data), downloader=downloader,
    )

    assert result["ok"] is False
    assert result["failed"] == ["zapret"]
    assert "спецфайл" in result["errors"]["zapret"]
    # FIXES4: бэкап создаётся всегда (каталог с manifest), поэтому share/omavpn
    # может существовать. Проверяем то, что важно: цель не установлена и
    # посторонних файлов компонента нет.
    share = tmp_path / ".local" / "share" / "omavpn"
    assert not (share / "zapret").exists(), "цель не должна появиться"
    assert not (share / "zapret").is_symlink()


def test_update_accepts_plain_tar(tmp_path):
    """Обычный tar по-прежнему ставится: фильтр не блокирует легальный архив."""
    data = _tar_bytes("plain")
    archive = tmp_path / "zapret.tar"
    archive.write_bytes(data)

    def downloader(url, dest):
        shutil.copyfile(archive, dest)
        return dest

    result = updater.update_component(
        "zapret", root=tmp_path, url="https://example/zapret.tar.gz",
        sha256=_sha(data), downloader=downloader,
    )

    assert result["ok"] is True, result
    assert (tmp_path / ".local" / "share" / "omavpn" / "zapret" / "payload.txt").is_file()


# --- сокет: второй агент не подменяет живой ---------------------------------
def test_second_agent_does_not_take_live_socket(tmp_path):
    sock_path = tmp_path / "agent.sock"
    first = JsonRpcServer(object(), sock_path)
    first.start()
    try:
        assert sock_path.is_socket()
        second = JsonRpcServer(object(), sock_path)
        with pytest.raises(OSError, match="уже слушает"):
            second.start()
        assert first.running is True
        assert sock_path.is_socket(), "живой сокет удалён вторым агентом"
    finally:
        first.stop()


def test_stale_socket_after_kill_is_replaced(tmp_path):
    """Мёртвый сокет (никто не слушает) по-прежнему убирается при старте."""
    sock_path = tmp_path / "agent.sock"
    stale = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    stale.bind(str(sock_path))
    stale.close()
    assert sock_path.exists()

    server = JsonRpcServer(object(), sock_path)
    server.start()
    try:
        assert server.running is True
    finally:
        server.stop()


# --- settings.json: параллельные правки -------------------------------------
def test_concurrent_settings_updates_keep_both_values(tmp_path, monkeypatch):
    """Две правки настроек из разных потоков не теряют друг друга.

    Окно гонки искусственное: запись замедлена, чтобы второй поток успел
    прочитать файл до сохранения первого. Без общей блокировки обе правки
    вышли бы из одного снимка и одна пропала бы при сохранении.
    """
    api = Api(tmp_path)
    real_save = config.save_settings
    entered = threading.Event()

    def slow_save(settings, root=None):
        entered.set()
        time.sleep(0.3)
        return real_save(settings, root)

    monkeypatch.setattr(config, "save_settings", slow_save)
    results: dict[str, dict] = {}
    errors: dict[str, BaseException] = {}

    def apply(name, method, params):
        try:
            results[name] = api.call(method, params)
        except BaseException as exc:  # noqa: BLE001 - тест сообщит причину
            errors[name] = exc

    first = threading.Thread(
        target=apply, args=("theme", "theme.set", {"value": "dark"})
    )
    second = threading.Thread(
        target=apply, args=("autoconnect", "autoconnect.set", {"value": True})
    )
    first.start()
    assert entered.wait(5), "первая правка не дошла до записи"
    second.start()
    first.join(10)
    second.join(10)

    assert not errors, errors
    assert not first.is_alive() and not second.is_alive()
    assert results["theme"]["theme"] == "dark"
    assert results["autoconnect"]["autoconnect"] is True

    stored = config.load_settings(tmp_path).data
    assert stored["theme"] == "dark", "правка темы потеряна параллельной записью"
    assert stored["autoconnect"] is True, "правка autoconnect потеряна"


# --- CLI: дедлайн по методу -------------------------------------------------
def test_ctl_deadline_reports_error_instead_of_traceback(tmp_path):
    sock_path = tmp_path / "silent.sock"
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    server.bind(str(sock_path))
    server.listen(1)
    stop = threading.Event()

    def hold():
        try:
            conn, _ = server.accept()
        except OSError:
            return
        try:
            stop.wait(10)
        finally:
            conn.close()

    holder = threading.Thread(target=hold, daemon=True)
    holder.start()
    started = time.monotonic()
    try:
        done = subprocess.run(
            [sys.executable, str(CTL), "--socket", str(sock_path),
             "action", "status.get", "--timeout", "0.5"],
            capture_output=True, text=True, timeout=15,
        )
    finally:
        stop.set()
        server.close()
        holder.join(5)
    elapsed = time.monotonic() - started

    assert elapsed < 5, f"клиент не остановился по дедлайну: {elapsed:.1f} с"
    assert done.returncode == 2, f"код {done.returncode}, stderr: {done.stderr[-300:]}"
    assert "не ответил" in done.stderr.lower()
    assert "status.get" in done.stderr
    assert "Traceback" not in done.stderr
