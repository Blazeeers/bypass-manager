"""Health-строка zapret2 и выбор пакета обновлений в bin/bypass-status.

Скрипт не запускается целиком: грузим как модуль в песочнице ``OMAVPN_ROOT`` и
подменяем сетевые/процессные проверки. Настоящие systemctl/pacman/curl не
вызываются — только заглушки в PATH.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path
from types import SimpleNamespace

import pytest

REPO = Path(__file__).resolve().parents[1]
STATUS = REPO / "bin" / "bypass-status"


def _load(path: Path, name: str):
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(loader.name, loader)
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


def _write_state(directory: Path, phase: str, **values: str) -> None:
    directory.mkdir(parents=True, exist_ok=True)
    lines = [f"phase={phase}\n"] + [f"{key}={value}\n" for key, value in values.items()]
    (directory / "zapret2.install-state").write_text("".join(lines), encoding="utf-8")


def _health_stubs(mod, monkeypatch) -> None:
    """Всё, кроме zapret2, — заведомо здоровое и без сети."""
    monkeypatch.setattr(mod, "resolve_cli", lambda: ("", ""))
    monkeypatch.setattr(mod, "vpn_status", lambda cli: {"running": False})
    monkeypatch.setattr(mod, "zapret_status", lambda iface: {"mode": "off"})
    monkeypatch.setattr(mod, "youtube_status",
                        lambda check_video=True: {"ok": True, "page": 200, "video": {}})
    monkeypatch.setattr(mod, "tgwsproxy_status", lambda **kwargs: {
        "listening": True, "working": True, "port": 8080})
    monkeypatch.setattr(mod, "versions_item", lambda: {
        "id": "versions", "name": "Версии", "state": "idle", "detail": ""})
    monkeypatch.setattr(mod, "_http", lambda *args, **kwargs: (200, 0.0, ""))
    monkeypatch.setattr(mod, "_omavpn_settings", lambda: {})


@pytest.mark.parametrize("phase,reason,expected", [
    ("pending", "deferred-repo-password", "отложено"),
    ("foreign", "unmanaged-zapret2", "чужой"),
    ("failed", "setup failed", "провал"),
    ("migrated", "", "переведён"),
])
def test_health_item_never_warns_for_zapret2(tmp_path, monkeypatch, phase, reason,
                                             expected):
    directory = tmp_path / "etc-omavpn"
    _write_state(directory, phase, reason=reason, version="1:1.0.8-1")
    monkeypatch.setenv("ZAPRET2_STATE_DIR", str(directory))
    mod = _load(STATUS, f"bypass_status_z2_{phase}")
    _health_stubs(mod, monkeypatch)

    result = mod.run_health(heal_vpn=False)

    item = next(i for i in result["items"] if i["id"] == "zapret2")
    assert item["state"] in ("ok", "idle"), item
    assert expected in item["detail"], item
    assert result["verdict"] == "ok", result
    assert result["ok"] is True
    if phase == "failed":
        assert "install.sh" in item["detail"], "detail должен говорить, что делать"
    if phase == "migrated":
        assert "1.0.8" in item["detail"]


def test_health_for_unknown_phase_is_neutral(tmp_path, monkeypatch):
    directory = tmp_path / "etc-omavpn"
    _write_state(directory, "teleported")
    monkeypatch.setenv("ZAPRET2_STATE_DIR", str(directory))
    mod = _load(STATUS, "bypass_status_z2_unknown")
    _health_stubs(mod, monkeypatch)

    result = mod.run_health(heal_vpn=False)
    item = next(i for i in result["items"] if i["id"] == "zapret2")
    assert item["state"] == "idle", item
    assert result["verdict"] == "ok"


# --- мигратор: бандл, установленная раскладка, override ---------------------

def test_installed_copy_finds_migrator_in_share(sandbox):
    """Установленный bypass-status лежит в ~/.local/bin: ../zapret рядом нет."""
    installed = sandbox / ".local" / "bin" / "bypass-status"
    installed.parent.mkdir(parents=True)
    shutil.copy2(STATUS, installed)
    target = sandbox / ".local" / "share" / "omavpn" / "zapret" / "zapret2-migrate.sh"
    target.parent.mkdir(parents=True)
    target.write_text("#!/bin/sh\n", encoding="utf-8")

    mod = _load(installed, "bypass_status_installed")
    assert mod.zapret2_migrate_script() == str(target)


def test_bundle_copy_finds_migrator_next_to_repo(sandbox):
    mod = _load(STATUS, "bypass_status_bundle")
    assert mod.zapret2_migrate_script() == str(REPO / "zapret" / "zapret2-migrate.sh")


def test_migrate_override_wins(tmp_path, monkeypatch, sandbox):
    custom = tmp_path / "custom-migrate.sh"
    monkeypatch.setenv("OMAVPN_ZAPRET2_MIGRATE", str(custom))
    mod = _load(STATUS, "bypass_status_override")
    assert mod.zapret2_migrate_script() == str(custom)


# --- обновления: при /opt/zapret2 предлагается zapret2-bin ------------------

PACMAN_STUB = """#!/bin/sh
printf 'pacman %s\\n' "$2" >>"$LOG"
[ "$1" = "-Q" ] && [ "$2" = "zapret2-bin" ] && echo "zapret2-bin 1.0.8-1"
exit 0
"""

CURL_STUB = """#!/bin/sh
printf 'curl %s\\n' "$*" >>"$LOG"
case "$*" in
  *aur.archlinux.org*) echo '{"results":[{"Version":"1.0.8-1"}]}' ;;
  *api.github.com*) echo '{"tag_name":"v1.0.9"}' ;;
esac
exit 0
"""


def _stub(bindir: Path, name: str, text: str) -> None:
    path = bindir / name
    path.write_text(text, encoding="utf-8")
    path.chmod(0o755)


def test_check_updates_uses_zapret2_package(tmp_path, monkeypatch):
    bindir = tmp_path / "bin"
    bindir.mkdir()
    log = tmp_path / "calls.log"
    log.touch()
    _stub(bindir, "pacman", PACMAN_STUB)
    _stub(bindir, "curl", CURL_STUB)
    zapret2_dir = tmp_path / "opt-zapret2"
    zapret2_dir.mkdir()
    monkeypatch.setenv("ZAPRET2_DIR_OVERRIDE", str(zapret2_dir))
    monkeypatch.setenv("PATH", f"{bindir}:{os.environ.get('PATH', '')}")
    monkeypatch.setenv("LOG", str(log))

    mod = _load(STATUS, "bypass_status_updates_z2")
    result = mod.check_updates()

    calls = log.read_text().splitlines()
    assert any(line == "pacman zapret2-bin" for line in calls), calls
    assert all("zapret-git" not in line for line in calls), \
        "legacy-пакет при наличии /opt/zapret2 не предлагается"
    assert any("zapret2-bin" in line for line in calls if line.startswith("curl")), \
        "версия AUR спрашивается у zapret2-bin"
    assert result["zapret"]["installed"] == "1.0.8-1"
    assert result["zapret"]["latest"] == "1.0.9"
    assert result["zapret"]["update"] is True


# --- update_zapret: legacy не обновляем автоматически -----------------------

def test_update_zapret_legacy_is_manual_and_touches_nothing(sandbox, monkeypatch):
    """Без /opt/zapret2 обновление не запускается: только мастер с подтверждением."""
    monkeypatch.delenv("ZAPRET2_DIR_OVERRIDE", raising=False)
    calls: list[list[str]] = []
    mod = _load(STATUS, "bypass_status_update_legacy")
    monkeypatch.setattr(mod, "run", lambda cmd, **kw: calls.append(cmd) or "")
    monkeypatch.setattr(mod, "run_rc", lambda cmd, **kw: calls.append(cmd) or (1, ""))

    result = mod.update_zapret()

    assert result["ok"] is False and result["manual"] is True, result
    assert "мастер" in result["error"]
    assert calls == [], "pacman -S/pkexec для legacy zapret не вызываются"


# --- zapret2-git: пакет виден и обновляется по своему имени ------------------

PACMAN_Z2GIT_STUB = """#!/bin/sh
printf 'pacman %s\\n' "$*" >>"$LOG"
[ "$1" = "-Q" ] && [ "$2" = "zapret2-git" ] && { echo "zapret2-git 1.0.8.r1-1"; exit 0; }
exit 1
"""


def test_zapret2_git_is_detected_and_checked(tmp_path, monkeypatch):
    bindir = tmp_path / "bin"
    bindir.mkdir()
    log = tmp_path / "calls.log"
    log.touch()
    _stub(bindir, "pacman", PACMAN_Z2GIT_STUB)
    _stub(bindir, "curl", CURL_STUB)
    zapret2_dir = tmp_path / "opt-zapret2"
    zapret2_dir.mkdir()
    monkeypatch.setenv("ZAPRET2_DIR_OVERRIDE", str(zapret2_dir))
    monkeypatch.setenv("PATH", f"{bindir}:{os.environ.get('PATH', '')}")
    monkeypatch.setenv("LOG", str(log))

    mod = _load(STATUS, "bypass_status_updates_z2git")
    assert mod.installed_zapret_name() == "zapret2-git"

    result = mod.check_updates()
    calls = log.read_text().splitlines()
    assert any("arg%5B%5D=zapret2-git" in line for line in calls
               if line.startswith("curl")), calls
    assert all("zapret-git " not in line for line in calls), \
        "legacy zapret-git рядом с zapret2-git не предлагается"
    assert result["zapret"]["installed"] == "1.0.8.r1-1"
    assert result["zapret"]["latest"] == "1.0.9"
    assert result["zapret"]["update"] is True


STATUS_NOW = 1_800_000_000


@pytest.mark.parametrize("generation,reply,expected", [
    (1, "", ("inactive", "eth0", "net-legacy", "legacy")),
    (2, f"wlan0 wifi-Lab ok {STATUS_NOW}", ("active", "wlan0", "wifi-Lab", "ok")),
    (2, f"wlan0 wifi-Lab ok {STATUS_NOW - 3600}", ("active", "wlan0", "wifi-Lab", "ok")),
    (2, f"wlan0 wifi-Lab ok {STATUS_NOW - 3601}", ("active", "wlan0", "wifi-Lab", "")),
    (2, f"wlan0 wifi-Lab no-strategy {STATUS_NOW - 21600}", ("active", "wlan0", "wifi-Lab", "no-strategy")),
    (2, f"wlan0 wifi-Lab no-strategy {STATUS_NOW - 21601}", ("active", "wlan0", "wifi-Lab", "")),
    (2, f"wlan0 wifi-Lab ok {STATUS_NOW + 1}", ("active", "wlan0", "wifi-Lab", "")),
    (2, f"wlan0 wifi-Lab no-strategy {STATUS_NOW + 1}", ("active", "wlan0", "wifi-Lab", "")),
    (2, "wlan0 wifi-Lab", ("active", "wlan0", "wifi-Lab", "")),
    (2, "", ("active", "eth0", "", "")),
    (2, "wlan0 wifi-Lab PRIVATE_SENTINEL 123", ("active", "wlan0", "wifi-Lab", "")),
])
def test_zapret_status_uses_current_generation_only(monkeypatch, generation, reply, expected):
    mod = _load(STATUS, "bypass_status_strategy_summary")
    monkeypatch.setattr(mod, "time", SimpleNamespace(time=lambda: STATUS_NOW))
    monkeypatch.setattr(mod, "zapret2_present", lambda: generation == 2)
    monkeypatch.setattr(mod, "strategy_lock_held", lambda: False)

    def only_legacy(value):
        assert generation == 1, "zapret2 must not consult legacy cache or key"
        return value

    monkeypatch.setattr(mod, "net_key", lambda _: only_legacy("net-legacy"))
    monkeypatch.setattr(mod, "_read_text", lambda _: only_legacy("legacy"))
    monkeypatch.setattr(mod, "probe_state", lambda: only_legacy({}))

    def run(command, **_):
        if command == ["/usr/local/bin/zapret2-strategy", "status"]:
            assert generation == 2
            return reply
        prefix = "zapret2" if generation == 2 else "zapret"
        assert command[:2] == ["systemctl", "is-active"]
        allowed = {
            f"{prefix}.service": "active",
            ("zapret2-strategy" if generation == 2 else "zapret-autotune") + ".service": "inactive",
            ("zapret2-strategy" if generation == 2 else "zapret-autotune") + ".timer": expected[0],
        }
        return allowed[command[2]]

    monkeypatch.setattr(mod, "run", run)
    status = mod.zapret_status("eth0")
    assert tuple(status[key] for key in ("timer", "iface", "network", "mode")) == expected
    assert "PRIVATE_SENTINEL" not in json.dumps(status)


@pytest.mark.parametrize("record,expected", [
    ("ok 123\n", " ok 123"),
    ("no-strategy 123\n", " no-strategy 123"),
    (None, ""),
    ("ok 123 PRIVATE_SENTINEL\n", ""),
])
def test_strategy_status_reads_only_public_record_for_current_key_and_wan(tmp_path, record, expected):
    script = tmp_path / "zapret2-strategy"
    shutil.copyfile(REPO / "zapret" / "zapret2-strategy.sh", script)
    (tmp_path / "zapret2-strategy-env.sh").write_text(f"ZAPRET_DIR={tmp_path}\n")
    (tmp_path / "zapret2-strategy-wan.sh").write_text(
        'zapret2_wan() { WAN=wlan0; }\niwgetid() { printf "Lab"; }\n'
    )
    private = tmp_path / "cache"
    private.mkdir()
    (private / "wifi-Lab.conf").write_text("status=ok\nstrategy=PRIVATE_SENTINEL\n")
    public = tmp_path / "cache-status"
    public.mkdir()
    (public / "wifi-Lab.wlan1.status").write_text("ok 321\n")
    (public / "wifi-Other.wlan0.status").write_text("ok 456\n")
    if record is not None:
        (public / "wifi-Lab.wlan0.status").write_text(record)

    result = subprocess.run(
        ["bash", str(script), "status"], env={"PATH": os.defpath, "STATE_DIR": str(private)},
        capture_output=True, text=True, check=True, timeout=5,
    )
    assert result.stdout == f"wlan0 wifi-Lab{expected}\n"
    assert result.stderr == ""


def test_successful_cached_recheck_refreshes_only_public_timestamp(tmp_path, sandbox):
    script = tmp_path / "zapret2-strategy"
    shutil.copyfile(REPO / "zapret" / "zapret2-strategy.sh", script)
    (tmp_path / "zapret2-strategy-env.sh").write_text("""
        ZAPRET_DIR="$TEST_ROOT"
        id() { [ "$*" = "-u" ] && printf '0\\n'; }
        date() { printf '%s\\n' "$TEST_NOW"; }
        systemctl() { [ "$*" = 'is-active --quiet zapret2.service' ] || exit 87; }
        curl() {
            case "${@: -1}" in
                https://www.youtube.com/) echo 200 ;;
                https://redirector.googlevideo.com/generate_204) echo 204 ;;
                https://fixture.invalid/video) echo 200000 ;;
                *) return 1 ;;
            esac
        }
    """)
    (tmp_path / "zapret2-strategy-wan.sh").write_text("""
        zapret2_wan() { WAN=wlan0 WAN_FAMILY=4 WAN_ROUTE4=fixture WAN_ROUTE6=; }
        zapret2_managed() { return 0; }
        zapret2_adopted() { return 0; }
        zapret2_scope() { [ "$2" = check ]; }
        zapret2_hosts_write() { return 0; }
        iwgetid() { printf Lab; }
    """)
    _stub(tmp_path, "yt-dlp", "#!/bin/sh\necho https://fixture.invalid/video\n")
    _stub(tmp_path, "blockcheck2.sh", '#!/bin/sh\ntouch "$TEST_ROOT/unexpected-scan"\nexit 88\n')
    config = tmp_path / "config"
    config.write_text('NFQWS2_OPT="fixture-only"\n')
    private = tmp_path / "cache"
    private.mkdir()
    conf = private / "wifi-Lab.conf"
    conf.write_text("status=ok\nupdated=123\nwan=wlan0\nstrategy=PRIVATE_SENTINEL\n")
    opt = private / "wifi-Lab.opt"
    opt.write_text("fixture-only\n")
    before = {path: path.read_bytes() for path in (conf, opt, config)}
    public = tmp_path / "cache-status"
    public.mkdir(mode=0o711)
    public.chmod(0o711)
    record = public / "wifi-Lab.wlan0.status"
    record.write_text("ok 123\n")
    result = subprocess.run(
        ["bash", str(script), "run"],
        env=dict(PATH=f"{tmp_path}:{Path(sys.executable).parent}:{os.defpath}",
                 HOME=str(sandbox), TEST_ROOT=str(tmp_path), TEST_NOW=str(STATUS_NOW),
                 STATE_DIR=str(private), LOCK=str(tmp_path / "lock"),
                 LOG=str(tmp_path / "log"), ZAPRET_CONFIG=str(config)),
        capture_output=True, text=True, timeout=5,
    )
    assert result.returncode == 0, (result.stdout, result.stderr)
    assert not (tmp_path / "unexpected-scan").exists()
    assert record.read_text() == f"ok {STATUS_NOW}\n"
    assert {path: path.read_bytes() for path in before} == before
