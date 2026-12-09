"""Регрессии issue #13 (аудит v4.0.11).

Каждый сценарий воспроизводит конкретный отказ из списка и проверяет
исправленное поведение. Всё — в песочнице ``OMAVPN_ROOT``: живые службы,
настоящий VPN и сеть не трогаются.
"""

from __future__ import annotations

import hashlib
import importlib.util
import json
import os
import re
import shutil
import subprocess
import time
from importlib.machinery import SourceFileLoader
from pathlib import Path

import pytest
from omavpn_core import panic, paths, updater

REPO = Path(__file__).resolve().parents[1]
STATUS = REPO / "bin" / "bypass-status"
NET_REBUILD = REPO / "bin" / "omavpn-net-rebuild"
TGWS_INSTALL = REPO / "tgwsproxy" / "install.sh"
MAIN_INSTALL = REPO / "install.sh"


def _load_status() -> object:
    loader = SourceFileLoader("bypass_status_issue13", str(STATUS))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture()
def status_module():
    return _load_status()


# --------------------------------------------------------------------------- #
# 1. Перепроверка возвращает всю снятую пачку при исключении
# --------------------------------------------------------------------------- #

def _seed_overrides(root: Path, domains: list[str]) -> None:
    path = root / ".config" / "omavpn" / "route_overrides.json"
    path.parent.mkdir(parents=True, exist_ok=True)
    old = time.time() - 3 * 24 * 3600
    path.write_text(
        json.dumps({
            dom: {"path": "proxy", "reason": "аудит: direct не отвечал", "ts": old}
            for dom in domains
        }),
        encoding="utf-8",
    )


def _patch_recheck(status_module, monkeypatch, calls):
    monkeypatch.setattr(status_module, "resolve_cli", lambda: ("omavpn", "/bin/omavpn"))
    monkeypatch.setattr(status_module, "_vpn_socks", lambda app: 10808)
    monkeypatch.setattr(status_module, "time", _FrozenTime())
    monkeypatch.setattr(
        status_module, "_restart_vpn", lambda cli: (calls.append(("restart",)) or (True, ""))
    )

    def fake_cli(cli, *args, timeout=150):
        calls.append(tuple(args))
        if args[:1] == ("route",):
            return {"ok": True}
        return {}

    monkeypatch.setattr(status_module, "cli_json_slow", fake_cli)


class _FrozenTime:
    """Подмена модуля time: sleep не тормозит тест, время идёт по-настоящему."""

    def __getattr__(self, name):
        return getattr(time, name)

    @staticmethod
    def sleep(_seconds):
        return None


def test_recheck_rolls_back_unfinished_batch_on_exception(status_module, sandbox,
                                                         monkeypatch):
    domains = ["example-one.test", "example-two.test"]
    _seed_overrides(sandbox, domains)
    calls: list[tuple] = []
    _patch_recheck(status_module, monkeypatch, calls)

    def exploding_probe(probe, socks=0):
        raise RuntimeError("сеть оборвалась")

    monkeypatch.setattr(status_module, "_probe_once", exploding_probe)

    result = status_module.run_route_recheck(force=True)

    assert result["verdict"] == "error", result
    restored = {
        args[2] for args in calls if args[:2] == ("route", "set")
    }
    assert restored == set(domains), calls
    assert result["count"] == len(domains)
    assert result["actions"], "изменения не попали в отчёт"
    assert all(action["to"] == "proxy" for action in result["actions"])
    assert "возвращены" in result["summary"], result["summary"]
    # Правило, снятое до исключения, снова лежит на диске.
    data = json.loads(
        (sandbox / ".config" / "omavpn" / "route_overrides.json").read_text("utf-8")
    )
    assert set(data) == set(domains)


def test_recheck_restores_each_domain_when_direct_still_dead(status_module, sandbox,
                                                             monkeypatch):
    domains = ["example-one.test", "example-two.test"]
    _seed_overrides(sandbox, domains)
    calls: list[tuple] = []
    _patch_recheck(status_module, monkeypatch, calls)
    monkeypatch.setattr(
        status_module, "_probe_once",
        lambda probe, socks=0: (False, {"code": 0, "secs": 1}, "таймаут"),
    )

    result = status_module.run_route_recheck(force=True)
    restored = {args[2] for args in calls if args[:2] == ("route", "set")}
    assert restored == set(domains), calls
    assert result["verdict"] == "bad", result


def test_recheck_has_no_undefined_domain_list():
    text = STATUS.read_text(encoding="utf-8")
    assert "in_list(dom, NEVER_PROXY_DOMAINS)" not in text, (
        "имя удалено из модуля — обращение к нему даёт NameError до отката"
    )


# --------------------------------------------------------------------------- #
# 16-17. Код выхода и порядок «состояние → лок»
# --------------------------------------------------------------------------- #

def test_audit_exit_code_marks_internal_error(status_module):
    assert status_module.audit_exit_code({"verdict": "error"}) == 1
    assert status_module.audit_exit_code({"verdict": "bad"}) == 0
    assert status_module.audit_exit_code({"ok": True, "skipped": "недавно"}) == 0
    assert status_module.audit_exit_code({"reason": "already_running"}) == 0


def test_recheck_saves_state_before_unlocking(status_module, monkeypatch):
    events: list[str] = []
    monkeypatch.setattr(status_module, "audit_lock", lambda path: (1, ""))
    monkeypatch.setattr(
        status_module, "audit_unlock", lambda fd: events.append("unlock")
    )
    monkeypatch.setattr(
        status_module, "save_route_state",
        lambda app, state: events.append("save"),
    )
    monkeypatch.setattr(status_module, "resolve_cli", lambda: (None, None))

    status_module.run_route_recheck(force=True)
    assert events == ["save", "unlock"]


# --------------------------------------------------------------------------- #
# 4. Пересборка сети не принимает обычный интернет за живой TUN
# --------------------------------------------------------------------------- #

def _stub(path: Path, name: str, body: str) -> None:
    target = path / name
    target.write_text("#!/bin/bash\n" + body, encoding="utf-8")
    target.chmod(0o755)


def _run_net_rebuild(tmp: Path, status: dict, *, tun_route: bool, tun_link: bool,
                     socks: str = "200", direct: str = "200") -> tuple[int, str, Path]:
    home = tmp / "home"
    root = tmp / "root"
    runtime = tmp / "run"
    bindir = tmp / "stub"
    for directory in (home, root, runtime, bindir, root / ".local" / "bin"):
        directory.mkdir(parents=True, exist_ok=True)
    restart_mark = tmp / "restarted"
    log = tmp / "log"
    binpath = root / ".local" / "bin" / "omavpn"
    binpath.write_text(
        "#!/bin/bash\n"
        'if [ "$1" = "--json" ] && [ "$2" = "status" ]; then\n'
        '  printf \'%s\\n\' "$FAKE_STATUS"; exit 0\n'
        "fi\n"
        'if [ "$1" = "restart" ]; then touch "$RESTART_MARK"; echo ok; exit 0; fi\n'
        'if [ "$1" = "status" ]; then echo "VPN: on"; exit 0; fi\n',
        encoding="utf-8",
    )
    binpath.chmod(0o755)
    _stub(bindir, "logger", f'echo "$*" >>"{log}"\n')
    # Разделяем SOCKS и прямой запрос по наличию --socks5-hostname.
    _stub(bindir, "curl", (
        'case "$*" in\n'
        f'  *--socks5-hostname*) echo {socks} ;;\n'
        f'  *) echo {direct} ;;\n'
        "esac\n"
    ))
    _stub(bindir, "ip", (
        'case "$*" in\n'
        '  "link show dev"*) exit ' + ("0" if tun_link else "1") + " ;;\n"
        '  "route show table all"*) ' + (
            'echo "default dev omavpn0 table 2022"; exit 0' if tun_route
            else 'exit 0'
        ) + " ;;\n"
        '  "route show default") echo "default via 192.0.2.1 dev eth0"; exit 0 ;;\n'
        "  *) exit 0 ;;\n"
        "esac\n"
    ))
    env = {
        "PATH": str(bindir) + ":" + os.environ.get("PATH", ""),
        "HOME": str(home),
        "OMAVPN_ROOT": str(root),
        "XDG_RUNTIME_DIR": str(runtime),
        "FAKE_STATUS": json.dumps(status),
        "RESTART_MARK": str(restart_mark),
        "TMPDIR": str(tmp),
        "LANG": "C.UTF-8",
    }
    done = subprocess.run(
        ["bash", str(NET_REBUILD)], capture_output=True, text=True, env=env, timeout=60
    )
    return done.returncode, log.read_text("utf-8") if log.exists() else "", restart_mark


def test_net_rebuild_restores_tun_when_singbox_is_dead(tmp_path):
    status = {"running": True, "mode": "tun", "sbox_alive": False,
              "tun_iface": "omavpn0"}
    rc, _, restarted = _run_net_rebuild(
        tmp_path, status, tun_route=False, tun_link=False
    )
    assert rc == 0
    assert restarted.is_file(), "мёртвый TUN принят за живой"


def test_net_rebuild_does_not_need_tun_in_proxy_mode(tmp_path):
    status = {"running": True, "mode": "proxy", "sbox_alive": False,
              "tun_iface": "omavpn0"}
    rc, _, restarted = _run_net_rebuild(
        tmp_path, status, tun_route=False, tun_link=False
    )
    assert rc == 0
    assert not restarted.exists(), "в режиме proxy TUN не требуется"


def test_net_rebuild_leaves_healthy_tun_alone(tmp_path):
    status = {"running": True, "mode": "tun", "sbox_alive": True,
              "tun_iface": "omavpn0"}
    rc, _, restarted = _run_net_rebuild(
        tmp_path, status, tun_route=True, tun_link=True
    )
    assert rc == 0
    assert not restarted.exists()


# --------------------------------------------------------------------------- #
# 5. «Отключить всё» гасит мост, запущенный вне systemd
# --------------------------------------------------------------------------- #

@pytest.mark.skipif(not Path("/proc/self/exe").exists(), reason="нет /proc")
def test_panic_stops_tgws_process_started_by_setsid(sandbox, monkeypatch):
    sourced = shutil.which("sleep")
    assert sourced
    binary = sandbox / ".local" / "bin" / "tg-ws-proxy"
    binary.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(sourced, binary)
    proc = subprocess.Popen([str(binary), "300"])
    try:
        assert _pid_alive(proc.pid)
        monkeypatch.setattr(
            panic, "_systemctl_user_stop",
            lambda unit: {"ok": False, "reason": "unit not found"},
        )
        monkeypatch.setattr(panic, "_TGWS_STOP_GRACE", 0.5)
        result = panic._stop_tgws(sandbox)
        assert result["ok"] is True, result
        _wait_exit(proc)
        assert not _pid_alive(proc.pid)
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)


def test_panic_finds_script_launched_tgws(sandbox, monkeypatch):
    """Мост как скрипт с shebang: exe — интерпретатор, путь — в cmdline."""
    binary = sandbox / ".local" / "bin" / "tg-ws-proxy"
    binary.parent.mkdir(parents=True, exist_ok=True)
    binary.write_text(
        "#!/usr/bin/python3\nimport time\ntime.sleep(300)\n", encoding="utf-8"
    )
    binary.chmod(0o755)
    proc = subprocess.Popen([str(binary)])
    try:
        assert proc.pid in panic._tgws_pids(str(binary))
        monkeypatch.setattr(
            panic, "_systemctl_user_stop",
            lambda unit: {"ok": False, "reason": "unit not found"},
        )
        monkeypatch.setattr(panic, "_TGWS_STOP_GRACE", 0.5)
        result = panic._stop_tgws(sandbox)
        assert result["ok"] is True, result
    finally:
        if proc.poll() is None:
            proc.kill()
            proc.wait(timeout=5)


def test_panic_does_not_kill_foreign_tgws(tmp_path, monkeypatch):
    foreign = tmp_path / "elsewhere" / "tg-ws-proxy"
    foreign.parent.mkdir(parents=True)
    shutil.copy2(shutil.which("sleep"), foreign)
    proc = subprocess.Popen([str(foreign), "300"])
    try:
        assert panic._tgws_pids(str(tmp_path / "our" / "tg-ws-proxy")) == []
        monkeypatch.setattr(
            panic, "_systemctl_user_stop",
            lambda unit: {"ok": False, "reason": "unit not found"},
        )
        result = panic._stop_tgws(tmp_path)
        assert result["ok"] is True, result
        assert _pid_alive(proc.pid), "чужой процесс остановлен"
    finally:
        proc.kill()
        proc.wait(timeout=5)


def _pid_alive(pid: int) -> bool:
    try:
        os.kill(pid, 0)
    except OSError:
        return False
    return True


def _wait_exit(proc: subprocess.Popen, timeout: float = 6.0) -> None:
    deadline = time.monotonic() + timeout
    while time.monotonic() < deadline and proc.poll() is None:
        time.sleep(0.05)


# --------------------------------------------------------------------------- #
# 3. Обновление zapret не стирает обвязку omavpn
# --------------------------------------------------------------------------- #

def _tar_bytes(name: str, payload: bytes) -> bytes:
    import io
    import tarfile

    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w") as archive:
        info = tarfile.TarInfo(name)
        info.size = len(payload)
        archive.addfile(info, io.BytesIO(payload))
    return buffer.getvalue()


def test_zapret_update_keeps_project_wrappers(sandbox, tmp_path):
    target = sandbox / ".local" / "share" / "omavpn" / "zapret"
    target.mkdir(parents=True)
    for name in ("zapret-env.sh", "zapret2-migrate.sh"):
        (target / name).write_text("#!/bin/bash\n", encoding="utf-8")

    data = _tar_bytes("component.txt", b"payload")
    archive = tmp_path / "zapret.tar.gz"
    archive.write_bytes(data)

    result = updater.update_component(
        "zapret", root=sandbox, url="https://example/zapret.tar.gz",
        sha256=hashlib.sha256(data).hexdigest(),
        downloader=lambda url, dest: (shutil.copyfile(archive, dest), dest)[1],
    )

    assert result["ok"] is True, result
    assert (target / "component.txt").is_file()
    assert (target / "zapret-env.sh").is_file(), "обвязка стёрта обновлением"
    assert (target / "zapret2-migrate.sh").is_file(), "мигратор стёрт обновлением"


def test_zapret_update_requires_env_wrapper_in_real_layout(sandbox, tmp_path):
    """Настоящая раскладка без zapret-env.sh — обновление честно откатывается."""
    share = sandbox / ".local" / "share" / "omavpn"
    (share / "bin").mkdir(parents=True)
    target = share / "zapret"
    target.mkdir()
    (target / "component.txt").write_text("old", encoding="utf-8")

    data = _tar_bytes("component.txt", b"payload")
    archive = tmp_path / "zapret.tar.gz"
    archive.write_bytes(data)

    result = updater.update_component(
        "zapret", root=sandbox, url="https://example/zapret.tar.gz",
        sha256=hashlib.sha256(data).hexdigest(),
        downloader=lambda url, dest: (shutil.copyfile(archive, dest), dest)[1],
    )
    assert result["ok"] is False, result
    assert (target / "component.txt").read_text("utf-8") == "old", "нет отката"


# --------------------------------------------------------------------------- #
# 7. Один источник релизов Telegram-моста
# --------------------------------------------------------------------------- #

def test_tgws_release_source_matches_installer_and_panel():
    assert updater.COMPONENTS["tgws"]["repo"] == "Flowseal/tg-ws-proxy"
    assert 'REPO="Flowseal/tg-ws-proxy"' in TGWS_INSTALL.read_text("utf-8")
    assert 'TGWS_REPO = "Flowseal/tg-ws-proxy"' in STATUS.read_text("utf-8")


# --------------------------------------------------------------------------- #
# 8. Частичный отказ не кэшируется на сутки
# --------------------------------------------------------------------------- #

def test_partial_failure_expires_from_cache_in_ten_minutes(sandbox):
    def failing_fetch(url: str):
        if "XTLS/Xray-core" in url:
            raise TimeoutError("GitHub молчит")
        return {"tag_name": "v9.9.9", "assets": []}

    installed = {name: "1.0.0" for name in updater.COMPONENTS}
    first = updater.check(
        now=1000.0, root=sandbox, settings={"update_check_hours": 24},
        fetch=failing_fetch, installed=installed, force=True,
    )
    assert first["partial"] is True
    assert first["error"] == "", "частичный сбой выдан за полный"
    assert first["components"]["xray-core"]["latest"] == ""
    assert first["components"]["xray-core"]["error"]

    def after_10_minutes(url: str):
        raise AssertionError("частичный ответ закэширован на сутки")

    cached = updater.check(
        now=1000.0 + updater.PARTIAL_TTL + 1, root=sandbox,
        settings={"update_check_hours": 24}, fetch=after_10_minutes,
        installed=installed,
    )
    assert cached["cached"] is False
    assert cached["components"]["xray-core"]["error"]


# --------------------------------------------------------------------------- #
# 9-10. Заголовок учитывает программу и берёт свежий снимок
# --------------------------------------------------------------------------- #

def test_updates_card_header_and_freshness():
    text = (REPO / "shell-plugin" / "bypass-status" / "components"
            / "UpdatesCard.qml").read_text(encoding="utf-8")
    # 9: program.outdated попадает в сводку, даже если его нет в outdated.
    assert "programOutdated" in text
    assert "updates.push(\"program\")" in text
    # 10: более свежий входной снимок важнее локального результата проверки.
    assert "incomingTs > localTs" in text
    # 8: частичный отказ показывается по компоненту.
    assert "не удалось проверить" in text


# --------------------------------------------------------------------------- #
# 11. Архитектура: x86_64 не путается с x86
# --------------------------------------------------------------------------- #

def test_asset_arch_handles_composite_names():
    assert updater._asset_arch("tool-linux-x86_64.zip") == "x86_64"
    assert updater._asset_arch("tool-linux-x86.zip") == "x86"
    assert updater._asset_arch("tool-linux-amd64.tar.gz") == "x86_64"


def test_pick_asset_prefers_matching_arch_regardless_of_order(monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: "x86_64")
    assets = [
        {"name": "tool-linux-x86.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/x86.zip"},
        {"name": "tool-linux-x86_64.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/x86_64.zip"},
    ]
    url, _ = updater._pick_asset(assets)
    assert url == "https://e/x86_64.zip"


def test_pick_asset_refuses_foreign_arch(monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: "x86_64")
    assets = [
        {"name": "tool-linux-arm64.zip", "content_type": "application/zip",
         "browser_download_url": "https://e/arm64.zip"},
    ]
    url, _ = updater._pick_asset(assets)
    assert url == ""


# --------------------------------------------------------------------------- #
# 12-13. Установщик моста: версия и порт
# --------------------------------------------------------------------------- #

def test_tgws_installer_does_not_overwrite_version_on_skip():
    text = TGWS_INSTALL.read_text("utf-8")
    assert "FRESH_INSTALL=1" in text
    assert 'if [ "$FRESH_INSTALL" = 1 ]; then' in text
    # Строка записи версии только в ветке свежей установки.
    before = text.split('if [ "$FRESH_INSTALL" = 1 ]; then', 1)[1]
    assert 'printf \'%s\\n\' "$VERSION"' in before.split("fi", 1)[0]


def test_tgws_installer_verifies_port_and_uses_configured_one():
    text = TGWS_INSTALL.read_text("utf-8")
    assert "port_ready" in text
    assert "Готово. tg-ws-proxy слушает ${HOST}:${PORT}" in text
    assert "127.0.0.1:1443." not in text, "порт всё ещё захардкожен"
    assert "systemctl --user start tg-ws-proxy.service" not in text
    # Запускается именно установленный бинарь, а не чужой /usr/bin.
    assert 'setsid -f "$BIN"' in text


# --------------------------------------------------------------------------- #
# 2-6. Установщик: свой drop-in, сброс ExecStart, чужие настройки целы
# --------------------------------------------------------------------------- #

def test_install_uses_named_dropin_with_empty_execstart_reset():
    text = MAIN_INSTALL.read_text("utf-8")
    assert "zz-omavpn-exec.conf" in text
    # Пишем именно zz-…, а 10-… от прежнего PR только удаляется: он
    # сортировался раньше пользовательского override.conf.
    assert 'TG_DROPIN="$TG_UNIT_DIR/zz-omavpn-exec.conf"' in text
    assert 'TG_STALE="$TG_UNIT_DIR/10-omavpn-exec.conf"' in text
    # systemd применяет drop-in лексикографически: наш обязан идти последним.
    assert "zz-omavpn-exec.conf" > "override.conf"
    assert "TG_OVERRIDE" not in text, "общий override.conf больше не трогаем"
    block = text.split("zz-omavpn-exec.conf", 1)[1]
    # Пустой ExecStart= обязан идти перед новой командой.
    first_reset = block.index("printf 'ExecStart=\\n'")
    first_command = block.index("printf 'ExecStart=%%h/.local/bin/tg-ws-proxy")
    assert first_reset < first_command
    assert "systemd-analyze --user verify tg-ws-proxy.service" in text


def _tgws_block() -> str:
    text = MAIN_INSTALL.read_text(encoding="utf-8")
    begin = text.index("# --- tg-ws-proxy:")
    end = text.index("# --- zapret2:", begin)
    return text[begin:end]


_BASE_EXEC = "ExecStart=/usr/bin/tg-ws-proxy --port 1443 --secret abc --no-secure"


def _run_tgws_block(home: Path, *, with_binary: bool,
                    override_text: str | None,
                    base_exec: str = _BASE_EXEC,
                    verify_rc: int = 0) -> str:
    import shlex

    unit = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service"
    unit.parent.mkdir(parents=True, exist_ok=True)
    unit.write_text(
        "[Service]\nType=simple\n" + base_exec + "\n",
        encoding="utf-8",
    )
    if override_text is not None:
        drop = unit.parent / "tg-ws-proxy.service.d"
        drop.mkdir(parents=True, exist_ok=True)
        (drop / "override.conf").write_text(override_text, encoding="utf-8")
    binary = home / ".local" / "bin" / "tg-ws-proxy"
    if with_binary:
        binary.parent.mkdir(parents=True, exist_ok=True)
        binary.write_text("#!/bin/bash\n", encoding="utf-8")
        binary.chmod(0o755)

    stub = home / "stub"
    stub.mkdir()
    _stub(stub, "systemctl", (
        'case "$*" in\n'
        '  *"cat tg-ws-proxy.service"*) cat "$BASE_UNIT"; exit 0 ;;\n'
        '  *"is-active"*) exit 0 ;;\n'
        "  *) exit 0 ;;\n"
        "esac\n"
    ))
    _stub(stub, "systemd-analyze", "exit %d\n" % verify_rc)
    _stub(stub, "pgrep", "exit 1\n")
    script = (
        "set -euo pipefail\n"
        f"HOME_DIR={shlex.quote(str(home))}\n"
        "say() { :; }\n"
        'warn() { echo "WARN: $*"; }\n'
        + _tgws_block()
    )
    env = {
        "PATH": str(stub) + ":" + os.environ.get("PATH", ""),
        "HOME": str(home),
        "BASE_UNIT": str(unit),
        "LANG": "C.UTF-8",
    }
    done = subprocess.run(
        ["bash", "-c", script], capture_output=True, text=True, env=env, timeout=60
    )
    assert done.returncode == 0, done.stdout + done.stderr
    return done.stdout


def test_install_dropin_keeps_foreign_override_and_args(tmp_path):
    home = tmp_path / "home"
    foreign = "[Service]\nEnvironment=USER_SETTING=1\n"
    _run_tgws_block(home, with_binary=True, override_text=foreign)
    drop = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service.d"
    assert (drop / "override.conf").read_text("utf-8") == foreign, (
        "чужая настройка удалена или изменена"
    )
    ours = (drop / "zz-omavpn-exec.conf").read_text("utf-8")
    assert ours == (
        "[Service]\n"
        "ExecStart=\n"
        "ExecStart=%h/.local/bin/tg-ws-proxy --port 1443 --secret abc --no-secure\n"
    ), ours


def test_install_dropin_takes_args_from_user_override(tmp_path):
    """ExecStart пользовательского override главнее базового юнита."""
    home = tmp_path / "home"
    override = "[Service]\nExecStart=/usr/bin/tg-ws-proxy --secret abc --no-secure\n"
    _run_tgws_block(home, with_binary=True, override_text=override,
                    base_exec="ExecStart=/usr/bin/tg-ws-proxy")
    drop = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service.d"
    assert (drop / "override.conf").read_text("utf-8") == override, (
        "чужая настройка изменена"
    )
    ours = (drop / "zz-omavpn-exec.conf").read_text("utf-8")
    assert ours == (
        "[Service]\n"
        "ExecStart=\n"
        "ExecStart=%h/.local/bin/tg-ws-proxy --secret abc --no-secure\n"
    ), ours


def test_install_dropin_removes_only_old_own_override(tmp_path):
    home = tmp_path / "home"
    legacy = "[Service]\nExecStart=%h/.local/bin/tg-ws-proxy\n"
    _run_tgws_block(home, with_binary=True, override_text=legacy)
    drop = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service.d"
    assert not (drop / "override.conf").exists()
    backups = sorted(drop.glob("override.conf.omavpn.bak-*"))
    assert len(backups) == 1, [path.name for path in drop.iterdir()]
    assert backups[0].read_text("utf-8") == legacy, "бэкап не совпадает с оригиналом"
    assert re.fullmatch(r"override\.conf\.omavpn\.bak-\d{8}-\d{6}", backups[0].name)
    assert (drop / "zz-omavpn-exec.conf").is_file()


def test_install_dropin_rolls_back_when_verify_rejects(tmp_path):
    home = tmp_path / "home"
    foreign = "[Service]\nEnvironment=KEEP=1\n"
    _run_tgws_block(home, with_binary=True, override_text=foreign, verify_rc=1)
    drop = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service.d"
    assert not (drop / "zz-omavpn-exec.conf").exists(), "отвергнутый drop-in оставлен"
    assert (drop / "override.conf").read_text("utf-8") == foreign


def test_install_without_binary_removes_only_own_dropin(tmp_path):
    home = tmp_path / "home"
    drop = home / ".config" / "systemd" / "user" / "tg-ws-proxy.service.d"
    drop.mkdir(parents=True)
    (drop / "zz-omavpn-exec.conf").write_text("[Service]\nExecStart=\n", "utf-8")
    foreign = "[Service]\nEnvironment=KEEP=1\n"
    (drop / "override.conf").write_text(foreign, encoding="utf-8")
    _run_tgws_block(home, with_binary=False, override_text=foreign)
    assert not (drop / "zz-omavpn-exec.conf").exists()
    assert (drop / "override.conf").read_text("utf-8") == foreign


# --------------------------------------------------------------------------- #
# 14. Установка Xray пересчитывает outdated тем же компаратором
# --------------------------------------------------------------------------- #

def _seed_updates_cache(root: Path, entry: dict) -> Path:
    cache = paths.ensure_dir(paths.state_dir(root)) / "updates.json"
    cache.write_text(json.dumps({
        "checked": 1.0,
        "outdated": ["xray-core"],
        "components": {"xray-core": entry},
        "error": "",
    }), encoding="utf-8")
    return cache


def test_xray_install_keeps_outdated_when_build_is_older(sandbox):
    cache = _seed_updates_cache(sandbox, {
        "installed": "", "latest": "v26.11.9", "outdated": True, "update": True,
    })
    updater._record_xray_version("26.3.27", sandbox)
    data = json.loads(cache.read_text("utf-8"))
    assert data["components"]["xray-core"]["installed"] == "26.3.27"
    assert data["components"]["xray-core"]["outdated"] is True
    assert "xray-core" in data["outdated"]


def test_xray_install_clears_outdated_when_equal(sandbox):
    cache = _seed_updates_cache(sandbox, {
        "installed": "", "latest": "v26.11.9", "outdated": True, "update": True,
    })
    updater._record_xray_version("26.11.9", sandbox)
    data = json.loads(cache.read_text("utf-8"))
    assert data["components"]["xray-core"]["outdated"] is False
    assert "xray-core" not in data["outdated"]


# --------------------------------------------------------------------------- #
# 19. История резервных копий ограничена
# --------------------------------------------------------------------------- #

def test_backup_history_is_pruned(sandbox):
    work = paths.ensure_dir(paths.cache_dir(sandbox) / "updates")
    made = []
    for index in range(6):
        path = work / f"backup-xray-core-{index}"
        path.mkdir()
        stamp = time.time() - index * 3600
        os.utime(path, (stamp, stamp))
        made.append(path)
    updater._prune_backups("xray-core", sandbox)
    left = sorted(p.name for p in work.glob("backup-xray-core-*"))
    assert left == [f"backup-xray-core-{index}" for index in range(3)]
    # Копии другого компонента не тронуты.
    other = work / "backup-zapret-1"
    other.mkdir()
    updater._prune_backups("xray-core", sandbox)
    assert other.is_dir()


# --------------------------------------------------------------------------- #
# 18. Установка Xray повторяема: все файлы готовятся до публикации
# --------------------------------------------------------------------------- #

def test_install_xray_stages_all_members_before_publish():
    text = MAIN_INSTALL.read_text("utf-8")
    assert "def stage(" in text
    # Публикация идёт после подготовки всего комплекта.
    assert text.index("staged.append") < text.index("os.replace(tmp, os.path.join(dest, base))")
    assert "os.replace(out, bak)" in text


def test_install_xray_publishes_without_missing_target_window():
    """Бэкап — hardlink, поэтому цель не исчезает до атомарной замены."""
    text = MAIN_INSTALL.read_text("utf-8")
    assert 'bak = out + ".omavpn-old"' not in text, "вернулся фиксированный бэкап"
    assert "os.link(out, bak)" in text, "бэкап не делается жёсткой ссылкой"
    assert ".omavpn-old-%s" in text, "у бэкапа нет уникального суффикса"
    assert "time.time_ns()" in text
    assert "os.path.samestat" in text, "откат не различает hardlink и перенос"
