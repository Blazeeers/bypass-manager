"""Регрессии обзора 4.0.8: разбор аргументов в shell-скриптах.

Что проверяется:

* ``bin/omavpn-guard`` — ``--help`` и опечатка не должны уходить в ``cmd_check``
  (иначе запускается проверка/лечение); рабочие режимы остаются прежними;
* ``uninstall.sh`` — ``--purge --help`` больше не удаляет программу;
* ``bin/bypass-status`` — ``--migrate`` без ``--zapret2-migrate`` это ошибка;
* ``bin/omavpn-zapret2-install`` — раннего выхода по совпадению одного
  ``zapret2-strategy.sh`` нет, установщик стратегии зовётся всегда;
* ``zapret/zapret2-strategy.sh`` — ``yt-dlp`` проверяется после ветки «нет WAN».

Всё запускается в temp HOME/OMAVPN_ROOT со stub-PATH: настоящие systemctl,
sudo, сеть и /opt не трогаются, root-скрипты не выполняются.
"""

from __future__ import annotations

import fcntl
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
GUARD = REPO_ROOT / "bin" / "omavpn-guard"
UNINSTALL = REPO_ROOT / "uninstall.sh"
STATUS = REPO_ROOT / "bin" / "bypass-status"
ZAPRET2_INSTALL = REPO_ROOT / "bin" / "omavpn-zapret2-install"
STRATEGY = REPO_ROOT / "zapret" / "zapret2-strategy.sh"
BASH = shutil.which("bash")

pytestmark = pytest.mark.skipif(BASH is None, reason="bash недоступен")


def _stub_path(tmp_path: Path, names: tuple[str, ...]) -> Path:
    """PATH только из перечисленных системных утилит: лишняя команда не найдётся."""
    bindir = tmp_path / "stub-bin"
    bindir.mkdir(parents=True, exist_ok=True)
    for name in names:
        found = shutil.which(name)
        if found:
            (bindir / name).symlink_to(found)
    return bindir


def _env(root: Path, path: Path, **extra: str) -> dict[str, str]:
    env = {
        "PATH": str(path),
        "HOME": str(root / "home"),
        "OMAVPN_ROOT": str(root / "root"),
        "TMPDIR": str(root / "tmp"),
        "LANG": "C.UTF-8",
    }
    (root / "home").mkdir(parents=True, exist_ok=True)
    (root / "tmp").mkdir(parents=True, exist_ok=True)
    env.update(extra)
    return env


def _run(script: Path, *args: str, env: dict[str, str], timeout: int = 30):
    return subprocess.run([BASH, str(script), *args], capture_output=True,
                          text=True, env=env, timeout=timeout)


# --- omavpn-guard -----------------------------------------------------------

def test_guard_help_does_not_check(tmp_path: Path):
    env = _env(tmp_path, _stub_path(tmp_path, ("cat", "mkdir", "chmod", "date")))
    done = _run(GUARD, "--help", env=env)
    assert done.returncode == 0, done.stderr
    assert "--autostart" in done.stdout
    assert "--status" in done.stdout
    # cmd_check писал бы guard.log — при справке его быть не должно.
    log = tmp_path / "root" / ".local" / "state" / "omavpn-guard" / "guard.log"
    assert not log.exists()


def test_guard_unknown_argument_is_rejected(tmp_path: Path):
    env = _env(tmp_path, _stub_path(tmp_path, ("cat", "mkdir", "chmod", "date")))
    done = _run(GUARD, "--bogus", env=env)
    assert done.returncode == 2, done.stdout + done.stderr
    assert "Неизвестный аргумент: --bogus" in done.stderr
    assert "omavpn-guard" in done.stderr
    log = tmp_path / "root" / ".local" / "state" / "omavpn-guard" / "guard.log"
    assert not log.exists()


def test_guard_without_args_still_runs_check(tmp_path: Path):
    """Без аргументов guard идёт в cmd_check. Держим лок, чтобы не гонять лечение."""
    env = _env(tmp_path, _stub_path(tmp_path, ("cat", "mkdir", "chmod", "date", "flock")))
    state = tmp_path / "root" / ".local" / "state" / "omavpn-guard"
    state.mkdir(parents=True)
    with open(state / "guard.lock", "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        done = _run(GUARD, env=env)
        fcntl.flock(lock, fcntl.LOCK_UN)
    assert done.returncode == 0, done.stdout + done.stderr
    assert "Неизвестный аргумент" not in done.stderr
    assert "пропуск: идёт другой прогон" in (state / "guard.log").read_text()


# --- uninstall.sh -----------------------------------------------------------

def _uninstall_env(tmp_path: Path) -> tuple[dict[str, str], Path]:
    """PATH со stub-systemctl: его вызов — признак того, что удаление началось."""
    bindir = _stub_path(tmp_path, ("cat", "dirname", "printf", "rm", "date"))
    marker = tmp_path / "systemctl-called"
    stub = bindir / "systemctl"
    stub.write_text(f"#!/bin/sh\n: > {marker}\nexit 1\n", encoding="utf-8")
    stub.chmod(0o755)
    return _env(tmp_path, bindir), marker


def test_uninstall_purge_help_keeps_files(tmp_path: Path):
    env, marker = _uninstall_env(tmp_path)
    canary = tmp_path / "home" / ".config" / "omavpn" / "settings.json"
    canary.parent.mkdir(parents=True)
    canary.write_text('{"vpn": {"enabled": true}}\n', encoding="utf-8")

    done = _run(UNINSTALL, "--purge", "--help", env=env)
    assert done.returncode == 2, done.stdout + done.stderr
    assert "Лишние аргументы" in done.stderr
    assert canary.is_file(), "канарейка настроек должна остаться на месте"
    assert not marker.exists(), "удаление не должно начинаться"


def test_uninstall_help_and_unknown(tmp_path: Path):
    env, marker = _uninstall_env(tmp_path)
    helped = _run(UNINSTALL, "--help", env=env)
    assert helped.returncode == 0, helped.stderr
    assert "uninstall.sh" in helped.stdout
    assert not marker.exists()

    bogus = _run(UNINSTALL, "--bogus", env=env)
    assert bogus.returncode == 2
    assert "Неизвестный аргумент: --bogus" in bogus.stderr
    assert not marker.exists()


# --- bypass-status ----------------------------------------------------------

def _status_run(tmp_path: Path, *args: str, path: Path | None = None):
    env = _env(tmp_path, path or _stub_path(tmp_path, ("bash",)))
    env.pop("OMAVPN_ROOT", None)
    env["OMAVPN_ROOT"] = str(tmp_path / "root")
    return subprocess.run([sys.executable, str(STATUS), *args],
                          capture_output=True, text=True, env=env, timeout=60)


def test_migrate_requires_zapret2_migrate(tmp_path: Path):
    done = _status_run(tmp_path, "--migrate")
    assert done.returncode == 2, done.stdout + done.stderr
    assert "--migrate работает только вместе с --zapret2-migrate" in done.stderr
    assert done.stdout == ""


def test_zapret2_migrate_alone_is_allowed(tmp_path: Path):
    """Обратное сочетание остаётся допустимым: режим «только план»."""
    bindir = tmp_path / "stub-bin"
    bindir.mkdir(parents=True, exist_ok=True)
    stub = bindir / "bash"
    stub.write_text("#!/bin/sh\nprintf '{\"ok\": true}'\n", encoding="utf-8")
    stub.chmod(0o755)

    done = _status_run(tmp_path, "--zapret2-migrate", path=bindir)
    assert done.returncode == 0, done.stdout + done.stderr
    assert "--migrate работает только вместе" not in done.stderr
    assert json.loads(done.stdout)["plan"] == {"ok": True}


# --- omavpn-zapret2-install -------------------------------------------------

def test_zapret2_install_syncs_strategy_after_match(tmp_path: Path):
    """Совпавший zapret2-strategy.sh не должен отменять дозапись aux-файлов."""
    z2 = pytest.importorskip("test_zapret2_install")
    world = z2._world(tmp_path, legacy=True, managed=True, repo=True, sudo_ok=True)
    # Штатная копия уже совпадает с источником — прежний код выходил здесь.
    world["system_strategy"].write_bytes(
        (REPO_ROOT / "zapret" / "zapret2-strategy.sh").read_bytes())
    aux = tmp_path / "aux"
    stub = world["env"]["Z2_STRATEGY_INSTALL"]
    Path(stub).write_text(
        "#!/bin/sh\n"
        'printf \'strategy %s\\n\' "$*" >> "$Z2_LOG"\n'
        '[ "${1:-}" = --update ] || exit 1\n'
        'mkdir -p "$Z2_AUX"\n'
        'for f in env wan unit hook; do : > "$Z2_AUX/$f"; done\n'
        "exit 0\n",
        encoding="utf-8")
    world["env"]["Z2_AUX"] = str(aux)

    done = z2._run(world)
    assert done.returncode == 0, done.stdout + done.stderr
    calls = z2._calls(world)
    assert "strategy --update" in calls, calls
    assert sorted(p.name for p in aux.iterdir()) == ["env", "hook", "unit", "wan"]
    assert "уже под управлением omavpn" in done.stdout


def test_zapret2_install_has_no_single_file_early_exit():
    text = ZAPRET2_INSTALL.read_text(encoding="utf-8")
    assert 'cmp -s "$ZAPRET_SRC/zapret2-strategy.sh"' not in text


# --- zapret2-strategy.sh ----------------------------------------------------

def test_strategy_checked_ytdlp_after_wan_branch():
    text = STRATEGY.read_text(encoding="utf-8")
    wan = text.index("  if ! zapret2_wan; then")
    ytdlp = text.index("command -v yt-dlp >/dev/null 2>&1 || die", wan)
    blockcheck = text.index('[ -x "$BLOCKCHECK" ] || die', wan)
    assert wan < ytdlp < blockcheck


def test_guard_rejects_extra_arguments(tmp_path: Path):
    """`--autostart --help` — ошибка, а не тихий автозапуск VPN."""
    env = _env(tmp_path, _stub_path(tmp_path, ("cat", "mkdir", "chmod", "date")))
    done = _run(GUARD, "--autostart", "--help", env=env)
    assert done.returncode == 2, done.stdout + done.stderr
    assert "Лишние аргументы" in done.stderr
    log = tmp_path / "root" / ".local" / "state" / "omavpn-guard" / "guard.log"
    assert not log.exists()
