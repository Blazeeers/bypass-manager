"""Независимый аудит фикса «Xray живёт у пользователя, root-копия — legacy».

Проверяется контракт, а не внутренние имена:
* установка из панели пишет пользовательский комплект и не трогает root;
* неполный архив не оставляет частичной установки;
* сбой записи метаданных не делает установку неудачной;
* install.sh не понижает более новый xray и мигрирует legacy-копию безопасно;
* диагностика не выдаёт неисполняемый user-xray за рабочее ядро.

Продакшн-код здесь не правится: найденное расхождение (п. 6) закреплено
``xfail(strict=True)`` — когда поведение исправят, тест станет ``XPASS`` и
напомнит обновить ожидание.
"""

from __future__ import annotations

import hashlib
import importlib.machinery
import importlib.util
import json
import os
import shlex
import subprocess
import zipfile
from pathlib import Path

import pytest

from omavpn_core import paths, store, updater
from omavpn_core.api import Api

REPO = Path(__file__).resolve().parents[1]
INSTALL = REPO / "install.sh"
BYPASS_STATUS = REPO / "bin" / "bypass-status"
OMAVPN = REPO / "bin" / "omavpn"

BIN_REL = Path(".local") / "share" / "omavpn" / "bin"

XRAY_NEW = b"#!/bin/sh\necho 'Xray 26.11.9 (new)'\n"
XRAY_OLD = b"#!/bin/sh\necho 'Xray 26.3.27 (old)'\n"


def _load(path: Path, name: str):
    """Загрузить скрипт без суффикса ``.py`` как модуль (main не запускается)."""
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def _zip_payload(tmp_path: Path, *, version: bytes = XRAY_NEW,
                 assets: tuple[str, ...] = ("geosite.dat", "geoip.dat")) -> bytes:
    archive = tmp_path / "payload.zip"
    with zipfile.ZipFile(archive, "w") as handle:
        handle.writestr("xray", version)
        for name in assets:
            handle.writestr(name, b"new-" + name.encode())
    return archive.read_bytes()


def _downloader(data: bytes):
    def download(url, dest):
        Path(dest).parent.mkdir(parents=True, exist_ok=True)
        Path(dest).write_bytes(data)
        return dest

    return download


def _seed_old_state(root: Path, *, sha256: str, installed: str = "26.3.27") -> None:
    """Кэш проверки и снимок версий, как их оставляет панель до установки."""
    state = paths.ensure_dir(paths.state_dir(root))
    store.save_json(state / "versions.json", {"xray-core": installed, "zapret": "1.0.0"})
    store.save_json(state / "updates.json", {
        "checked": 1_796_500_000.0,
        "outdated": ["xray-core"],
        "components": {
            "xray-core": {
                "installed": installed,
                "latest": "v26.11.9",
                "outdated": True,
                "update": True,
                "url": "https://example.invalid/xray.zip",
                "sha256": sha256,
            },
            "zapret": {
                "installed": "1.0.0",
                "latest": "v1.0.8",
                "outdated": True,
                "update": True,
                "url": "https://example.invalid/zapret2.tar.gz",
                "sha256": "b" * 64,
            },
        },
        "error": "",
    })
    cache = paths.ensure_dir(paths.cache_dir(root))
    store.save_json(cache / "updater.json", {
        "updates": {
            "xray": {"installed": installed, "pinned": "26.11.9",
                     "latest": "26.11.9", "update": True},
            "zapret": {"installed": "1.0.0", "latest": "1.0.8", "update": True},
        },
    })


def _file_state(path: Path) -> tuple[bytes, int, int]:
    stat = path.stat()
    return path.read_bytes(), stat.st_mode & 0o777, stat.st_mtime_ns


# --------------------------------------------------------------------------- #
# 1. Сквозной путь через API: установка из панели
# --------------------------------------------------------------------------- #


def test_api_update_xray_installs_user_runtime_and_keeps_root(
    tmp_path: Path, monkeypatch: pytest.MonkeyPatch,
) -> None:
    system = tmp_path / "sys"
    system.mkdir()
    root_xray = system / "xray"
    root_xray.write_bytes(b"ROOT-XRAY")
    monkeypatch.setenv("OMAVPN_SYSTEM_BIN", str(system))

    bin_dir = tmp_path / BIN_REL
    bin_dir.mkdir(parents=True)
    (bin_dir / "xray").write_bytes(XRAY_OLD)
    (bin_dir / "xray").chmod(0o755)
    (bin_dir / "geosite.dat").write_bytes(b"old-geosite")
    (bin_dir / "geoip.dat").write_bytes(b"old-geoip")

    data = _zip_payload(tmp_path)
    _seed_old_state(tmp_path, sha256=hashlib.sha256(data).hexdigest())

    api = Api(root=tmp_path, downloader=_downloader(data))
    result = api.call("updates.update_component", {"name": "xray-core"})

    assert result["ok"] is True, result
    assert result["updated"] == ["xray-core"] and not result.get("manual"), result
    assert (bin_dir / "xray").read_bytes() == XRAY_NEW
    assert (bin_dir / "xray").stat().st_mode & 0o777 == 0o755
    for asset in ("geosite.dat", "geoip.dat"):
        assert (bin_dir / asset).read_bytes() == b"new-" + asset.encode()
        assert (bin_dir / asset).stat().st_mode & 0o777 == 0o644
    assert root_xray.read_bytes() == b"ROOT-XRAY", "root-копию трогать нельзя"
    assert any("перезапуск" in text for text in result.get("messages") or []), result

    # Снимок и оба кэша показывают фактическую версию установленного файла.
    versions = json.loads((paths.state_dir(tmp_path) / "versions.json").read_text())
    assert versions["xray-core"] == "26.11.9"
    assert versions["zapret"] == "1.0.0"
    updates = json.loads((paths.state_dir(tmp_path) / "updates.json").read_text())
    assert updates["components"]["xray-core"]["installed"] == "26.11.9"
    assert updates["components"]["xray-core"]["outdated"] is False
    assert updates["components"]["xray-core"]["update"] is False
    assert "xray-core" not in updates["outdated"]
    assert updates["components"]["zapret"]["url"].endswith("zapret2.tar.gz")
    cli = json.loads((paths.cache_dir(tmp_path) / "updater.json").read_text())
    assert cli["updates"]["xray"]["installed"] == "26.11.9"
    assert cli["updates"]["xray"]["update"] is False

    # Контракт чтения панели: updates.get отдаёт новую версию и не считает старую.
    seen = api.call("updates.get")
    assert seen["components"]["xray-core"]["installed"] == "26.11.9"
    assert seen["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in seen["outdated"]


# --------------------------------------------------------------------------- #
# 2. Неполный архив: ошибка без единого изменённого байта
# --------------------------------------------------------------------------- #


@pytest.mark.parametrize("assets", [
    ("geosite.dat",),              # нет geoip.dat
    (),                            # нет обеих баз
])
def test_incomplete_archive_leaves_targets_untouched(tmp_path: Path, assets: tuple[str, ...]) -> None:
    bin_dir = tmp_path / BIN_REL
    bin_dir.mkdir(parents=True)
    (bin_dir / "xray").write_bytes(XRAY_OLD)
    (bin_dir / "xray").chmod(0o755)
    (bin_dir / "geosite.dat").write_bytes(b"old-geosite")
    (bin_dir / "geoip.dat").write_bytes(b"old-geoip")
    before = {name: _file_state(bin_dir / name)
              for name in ("xray", "geosite.dat", "geoip.dat")}

    data = _zip_payload(tmp_path, assets=assets)
    result = updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_downloader(data),
    )

    assert result["ok"] is False, result
    assert result["rolled_back"] == ["xray-core"], result
    assert "полного комплекта" in result["errors"]["xray-core"]
    for name, expected in before.items():
        assert _file_state(bin_dir / name) == expected, f"{name} изменён"


# --------------------------------------------------------------------------- #
# 3. Сбой записи метаданных: установка успешна, сообщение видно
# --------------------------------------------------------------------------- #


def test_metadata_write_failure_reports_but_keeps_install(tmp_path: Path) -> None:
    bin_dir = tmp_path / BIN_REL
    bin_dir.mkdir(parents=True)
    # state-каталог занят файлом: versions.json записать некуда, а ядро — можно.
    state_parent = tmp_path / ".local" / "state"
    state_parent.mkdir(parents=True)
    (state_parent / "omavpn").write_text("not a directory", encoding="utf-8")

    data = _zip_payload(tmp_path)
    result = updater.update_component(
        "xray-core", root=tmp_path, url="https://example.invalid/xray.zip",
        sha256=hashlib.sha256(data).hexdigest(), downloader=_downloader(data),
    )

    assert result["ok"] is True, result
    assert result["rolled_back"] == []
    assert (bin_dir / "xray").read_bytes() == XRAY_NEW
    assert any("версия xray не записана" in text
               for text in result.get("messages") or []), result
    assert any("перезапуск" in text for text in result.get("messages") or []), result


# --------------------------------------------------------------------------- #
# 4. install.sh: guard не понижает установленное ядро
# --------------------------------------------------------------------------- #


def _xray_block() -> str:
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find("# --- Xray ---")
    end = text.find("# --- sing-box ---", begin)
    assert begin != -1 and end != -1, "в install.sh нет блока Xray"
    return text[begin:end]


def _guard_script(tmp_path: Path, *, pinned: str, payload: Path | None) -> tuple[str, dict, Path]:
    """Тело блока Xray с заглушками curl/verify; payload=None — curl обязан упасть."""
    stubs = tmp_path / "stubs"
    stubs.mkdir()
    marker = tmp_path / "curl-called"
    if payload is None:
        curl = "#!/bin/sh\n: > \"$CURL_MARKER\"\nexit 1\n"
    else:
        curl = (
            "#!/bin/sh\n: > \"$CURL_MARKER\"\n"
            "out=\"\"\n"
            "while [ $# -gt 0 ]; do\n"
            "  case \"$1\" in\n"
            "    -o) out=\"$2\"; shift 2 ;;\n"
            "    *) shift ;;\n"
            "  esac\n"
            "done\n"
            "[ -n \"$out\" ] || exit 2\n"
            "cp \"$PAYLOAD_ZIP\" \"$out\"\n"
        )
    (stubs / "curl").write_text(curl, encoding="utf-8")
    (stubs / "curl").chmod(0o755)
    env = {
        "PATH": f"{stubs}:/usr/bin:/bin",
        "CURL_MARKER": str(marker),
        "PAYLOAD_ZIP": str(payload) if payload else "",
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
    }
    bin_dir = tmp_path / "bin"
    script = "\n".join([
        "set -euo pipefail",
        f"BIN_DIR={shlex.quote(str(bin_dir))}",
        f"XRAY_VER={shlex.quote(pinned)}",
        "XRAY_URL=https://example.invalid/xray.zip",
        "XRAY_SHA256=deadbeef",
        "FORCE=1",
        "say() { printf 'SAY: %s\\n' \"$*\"; }",
        "warn() { printf 'WARN: %s\\n' \"$*\" >&2; }",
        "verify_sha256() { return 0; }",
        _xray_block(),
        "echo GUARD_DONE",
    ])
    return script, env, marker


def _seed_guard_bin(tmp_path: Path, installed: bytes) -> Path:
    bin_dir = tmp_path / "bin"
    bin_dir.mkdir()
    (bin_dir / "xray").write_bytes(installed)
    (bin_dir / "xray").chmod(0o755)
    (bin_dir / "geosite.dat").write_bytes(b"old-geosite")
    (bin_dir / "geoip.dat").write_bytes(b"old-geoip")
    return bin_dir


def test_install_guard_keeps_newer_installed_xray(tmp_path: Path) -> None:
    bin_dir = _seed_guard_bin(tmp_path, XRAY_NEW)
    script, env, marker = _guard_script(tmp_path, pinned="26.3.27", payload=None)

    proc = subprocess.run(["sh", "-c", script], capture_output=True, text=True,
                          env=env, timeout=60)

    assert proc.returncode == 0, proc.stderr
    assert "новее закреплённого" in proc.stdout, proc.stdout
    assert bin_dir.joinpath("xray").read_bytes() == XRAY_NEW, "ядро понижено"
    assert not marker.exists(), "архив скачивался, хотя установлен новее"


def test_install_guard_updates_when_pinned_is_newer(tmp_path: Path) -> None:
    bin_dir = _seed_guard_bin(tmp_path, XRAY_OLD)
    payload = tmp_path / "payload.zip"
    payload.write_bytes(_zip_payload(tmp_path))
    script, env, marker = _guard_script(tmp_path, pinned="26.11.9", payload=payload)

    proc = subprocess.run(["sh", "-c", script], capture_output=True, text=True,
                          env=env, timeout=60)

    assert proc.returncode == 0, proc.stderr
    assert marker.exists(), "архив не скачивался при более новой закреплённой"
    assert bin_dir.joinpath("xray").read_bytes() == XRAY_NEW
    assert bin_dir.joinpath("xray").stat().st_mode & 0o777 == 0o755
    assert bin_dir.joinpath("geosite.dat").read_bytes() == b"new-geosite.dat"


# --------------------------------------------------------------------------- #
# 5. Root-хук install.sh: миграция legacy-копии и отказ без прав
# --------------------------------------------------------------------------- #


def _hook_script() -> str:
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find("HOOK_CMD=(sh -c '")
    end = text.find("' sh ", begin)
    assert begin != -1 and end != -1, "в install.sh нет HOOK_CMD"
    script = text[begin + len("HOOK_CMD=(sh -c '"):end]
    assert "'" not in script, "апостроф внутри sh -c рвёт команду"
    return script


def _helper_source() -> str:
    """Root-side python-хелпер копирования, зашитый в install.sh."""
    marker = "HELPER_CODE=\"$(cat <<'PY'\n"
    text = INSTALL.read_text(encoding="utf-8")
    begin = text.find(marker)
    assert begin != -1, "в install.sh нет ROOT_COPY_HELPER"
    begin += len(marker)
    end = text.find("\nPY\n", begin)
    assert end != -1, "heredoc хелпера не закрыт"
    return text[begin:end]


def _stubs(tmp_path: Path, *, fail_on: str = "") -> Path:
    """setcap/systemctl — no-op; с fail_on заданная команда падает."""
    directory = tmp_path / "stubs"
    directory.mkdir()
    for name in ("setcap", "systemctl"):
        body = "#!/bin/sh\nexit 1\n" if name == fail_on else "#!/bin/sh\nexit 0\n"
        path = directory / name
        path.write_text(body, encoding="utf-8")
        path.chmod(0o755)
    return directory


class _HookTree:
    def __init__(self, tmp_path: Path, *, fail_on: str = "") -> None:
        self.tmp = tmp_path
        self.fail_on = fail_on
        self.sys_bin = tmp_path / "sys"
        self.local_bin = tmp_path / "local"
        self.bin_dir = tmp_path / "bin"
        self.here = tmp_path / "here"
        self.local_bin.mkdir()
        self.bin_dir.mkdir()
        (self.here / "system").mkdir(parents=True)
        (self.here / "system" / "omavpn-net-sleep").write_bytes(b"sleep")
        (self.local_bin / "omavpn").write_bytes(b"CLI")
        (self.bin_dir / "sing-box").write_bytes(b"SING-BOX")
        (self.bin_dir / "xray").write_bytes(b"USER-XRAY")
        (self.bin_dir / "xray").chmod(0o755)
        for asset in ("geosite.dat", "geoip.dat"):
            (self.bin_dir / asset).write_bytes(asset.encode())
        self.sys_bin.mkdir()
        (self.sys_bin / "xray").write_bytes(b"ROOT-XRAY")
        self.hook_content = "# hook\n"
        self.sleep_content = "# sleep\n"
        self.polkit_content = "polkit {}\n"
        self.hook_nm = tmp_path / "etc" / "hook-nm"
        self.hook_sleep = tmp_path / "etc" / "hook-sleep"
        self.polkit_dest = tmp_path / "etc" / "polkit"
        self.stubs = _stubs(tmp_path, fail_on=fail_on)

    def run(self) -> subprocess.CompletedProcess:
        argv = [
            str(self.sys_bin), str(self.local_bin), str(self.bin_dir),
            self.hook_content, self.sleep_content, self.polkit_content,
            str(self.hook_nm), str(self.hook_sleep), str(self.polkit_dest),
            _helper_source(),
        ]
        env = {"PATH": f"{self.stubs}:/usr/bin:/bin", "LANG": "C.UTF-8",
               "LC_ALL": "C.UTF-8"}
        return subprocess.run(
            ["sh", "-c", _hook_script(), "sh", *argv],
            capture_output=True, text=True, env=env, timeout=30,
        )


def test_root_hook_failing_install_keeps_legacy_xray(tmp_path: Path) -> None:
    tree = _HookTree(tmp_path, fail_on="setcap")
    proc = tree.run()

    assert proc.returncode != 0, "хук должен честно упасть без прав"
    assert (tree.sys_bin / "xray").read_bytes() == b"ROOT-XRAY", "legacy удалён до записи"


def test_root_hook_removes_legacy_only_with_full_user_set(tmp_path: Path) -> None:
    tree = _HookTree(tmp_path)
    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert not (tree.sys_bin / "xray").exists()
    assert (tree.sys_bin / "omavpn").read_bytes() == b"CLI"
    assert (tree.sys_bin / "sing-box").read_bytes() == b"SING-BOX"
    for asset in ("geosite.dat", "geoip.dat"):
        assert (tree.sys_bin / asset).is_file()


def test_root_hook_removes_symlink_not_its_target(tmp_path: Path) -> None:
    tree = _HookTree(tmp_path)
    victim = tmp_path / "real-root-xray"
    victim.write_bytes(b"REAL-ROOT")
    (tree.sys_bin / "xray").unlink()
    (tree.sys_bin / "xray").symlink_to(victim)

    proc = tree.run()

    assert proc.returncode == 0, proc.stderr
    assert not (tree.sys_bin / "xray").exists()
    assert victim.read_bytes() == b"REAL-ROOT", "удалена цель симлинка"


# --------------------------------------------------------------------------- #
# 6. Гипотеза: неисполняемый user-xray назван рабочим ядром
# --------------------------------------------------------------------------- #


def _write_xray(path: Path, version: str, mode: int) -> Path:
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(f"#!/bin/sh\necho 'Xray {version}'\n", encoding="utf-8")
    path.chmod(mode)
    return path


def _status_setup(sandbox: Path, *, user_mode: int, system_mode: int,
                  cli_pair: bool = False):
    """user/system xray с заданными правами; при cli_pair — пара CLI для сверки."""
    user_xray = _write_xray(sandbox / BIN_REL / "xray", "1.0.0", user_mode)
    system_dir = Path(os.environ["OMAVPN_SYSTEM_BIN"])
    system_dir.mkdir(parents=True, exist_ok=True)
    system_xray = _write_xray(system_dir / "xray", "2.0.0", system_mode)
    if cli_pair:
        local_cli = sandbox / ".local" / "bin" / "omavpn"
        local_cli.parent.mkdir(parents=True, exist_ok=True)
        local_cli.write_text("#!/bin/sh\n", encoding="utf-8")
        local_cli.chmod(0o755)
        (system_dir / "omavpn").write_text("#!/bin/sh\n", encoding="utf-8")
    status = _load(BYPASS_STATUS, "bypass_status_audit_xray")
    return status, user_xray, system_xray


def test_versions_item_uses_root_copy_when_user_xray_not_executable(sandbox: Path) -> None:
    """user 0644 + system 0755: рабочим назван SYSTEM_BIN/xray, state ok."""
    status, user_xray, system_xray = _status_setup(
        sandbox, user_mode=0o644, system_mode=0o755,
    )
    cli = _load(OMAVPN, "omavpn_cli_audit_xray")
    # Ту же копию выбирает рантайм: статус обязан говорить о ней, а не о файле.
    assert cli.XRAY_BIN == system_xray

    item = status.versions_item()
    detail = item["detail"]
    assert item["state"] == "ok", item
    assert "ядро: " + str(system_xray) in detail, item
    assert "не исполняема — используется root-копия" in detail, item
    assert str(user_xray) in detail, item
    assert "сверять нечего" not in detail, item


def test_versions_item_prefers_executable_user_xray(sandbox: Path) -> None:
    """user 0755: рабочее ядро — пользовательское, legacy-копия «не используется»."""
    status, user_xray, system_xray = _status_setup(
        sandbox, user_mode=0o755, system_mode=0o755,
    )
    cli = _load(OMAVPN, "omavpn_cli_audit_xray")
    assert cli.XRAY_BIN == user_xray

    item = status.versions_item()
    detail = item["detail"]
    assert item["state"] == "ok", item
    assert "ядро: " + str(user_xray) in detail, item
    assert "root-копия " + str(system_xray) + " не используется" in detail, item
    assert "не исполняема" not in detail, item
    assert "сверять нечего" not in detail, item


def test_versions_item_reports_when_no_xray_copy_is_executable(sandbox: Path) -> None:
    """Ни одна копия не запускается: нейтральное сообщение, state не warn/bad.

    Проверенных пунктов здесь нет (нет CLI/плагина), поэтому «сверять нечего»
    остаётся честным: сравнивать действительно нечего. Ложным оно становится
    только при наличии проверенных пунктов — это отдельный тест ниже.
    """
    status, user_xray, system_xray = _status_setup(
        sandbox, user_mode=0o644, system_mode=0o644,
    )
    item = status.versions_item()
    detail = item["detail"]

    assert item["state"] == "idle", item
    assert "ни одна копия xray не исполняема" in detail, item
    assert str(user_xray) in detail and str(system_xray) in detail, item


def test_versions_item_no_false_nothing_to_compare_with_checked_items(sandbox: Path) -> None:
    """Есть проверенный CLI, ни одна копия xray не запускается — без «сверять нечего»."""
    status, _user_xray, _system_xray = _status_setup(
        sandbox, user_mode=0o644, system_mode=0o644, cli_pair=True,
    )
    item = status.versions_item()
    detail = item["detail"]

    assert item["state"] == "ok", item
    assert "ни одна копия xray не исполняема" in detail, item
    assert "сверять нечего" not in detail, item
