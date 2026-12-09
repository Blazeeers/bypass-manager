"""4.0.8: `--help` у zapret-скриптов не должен требовать root.

Раньше часть скриптов отвечала «Запусти через sudo» (код 1), часть печатала
справку только после проверки root, а `zapret-hostlist.sh --help`, запущенный
от root, вообще шёл в рабочую ветку и копировал конфиг. Здесь проверяется, что
`-h/--help` печатает справку и выходит с кодом 0 до любых проверок прав и до
любых изменений файлов.

Ничего настоящего не запускается: HOME/OMAVPN_ROOT — во временном каталоге,
PATH начинается со stub-каталога, где systemctl/nft/iptables/ip/curl/pacman/
sudo/pkexec — заглушки с кодом 0.
"""

from __future__ import annotations

import hashlib
import os
import shutil
import subprocess
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]
ZDIR = REPO / "zapret"
BASH = shutil.which("bash")
TIMEOUT = shutil.which("timeout")

pytestmark = pytest.mark.skipif(
    BASH is None or TIMEOUT is None, reason="нужны bash и timeout"
)

# Все исполняемые скрипты каталога zapret. Sourcing-библиотеки (zapret-env.sh,
# zapret2-state.sh, zapret2-wan.sh) сюда не входят: их не запускают как команды.
SCRIPTS = (
    "zapret-hostlist.sh",
    "zapret-autotune",
    "zapret-autotune-install.sh",
    "zapret-blockcheck.sh",
    "zapret-setup.sh",
    "zapret-strategy.sh",
    "zapret2-strategy-install.sh",
    "zapret-routefix.sh",
    "zapret2-migrate.sh",
    "zapret2-strategy.sh",
)

# Скрипты, у которых неизвестный аргумент обязан давать usage и код != 0.
# Маркер usage у каждого свой: у routefix это строка «Использование:», у
# мигратора и zapret2-strategy — шапка с командами (её и печатает ветка `*)`).
EXPLICIT_USAGE = {
    "zapret-routefix.sh": ("Использование:",),
    "zapret2-migrate.sh": ("--plan", "--migrate"),
    "zapret2-strategy.sh": ("run", "rescan", "show"),
}

STUBS = ("systemctl", "nft", "iptables", "ip", "curl", "pacman", "sudo", "pkexec")

FORBIDDEN = ("нужен root", "Запусти через sudo", "Permission denied")


def _stub_path(tmp_path: Path) -> tuple[Path, Path]:
    """Временный HOME и PATH со заглушками вместо системных утилит."""
    home = tmp_path / "home"
    bindir = tmp_path / "bin"
    home.mkdir()
    bindir.mkdir()
    for name in STUBS:
        target = bindir / name
        target.write_text(
            f'#!/bin/sh\necho "stub {name} $*" >&2\nexit 0\n', encoding="utf-8"
        )
        target.chmod(0o755)
    return home, bindir


def _env(home: Path, bindir: Path) -> dict[str, str]:
    env = dict(os.environ)
    env["HOME"] = str(home)
    env["OMAVPN_ROOT"] = str(home)
    env["XDG_CONFIG_HOME"] = str(home / ".config")
    env["XDG_STATE_HOME"] = str(home / ".local" / "state")
    env["XDG_CACHE_HOME"] = str(home / ".cache")
    # Заглушки первыми: настоящие systemctl/nft/ip/curl в тесте не зовём.
    env["PATH"] = f"{bindir}{os.pathsep}{env.get('PATH', '')}"
    return env


def _run(script: Path, *args: str, env: dict[str, str]):
    return subprocess.run(
        [TIMEOUT, "10", BASH, str(script), *args],
        capture_output=True,
        text=True,
        env=env,
        timeout=30,
    )


def _tree(root: Path) -> dict[str, tuple[str, int, int, str]]:
    """Снимок дерева: путь -> (тип, размер, mtime_ns, sha256/цель ссылки)."""
    snapshot: dict[str, tuple[str, int, int, str]] = {}
    for path in sorted(root.rglob("*")):
        rel = str(path.relative_to(root))
        info = path.lstat()
        if path.is_symlink():
            snapshot[rel] = ("link", 0, info.st_mtime_ns, os.readlink(path))
        elif path.is_dir():
            snapshot[rel] = ("dir", 0, info.st_mtime_ns, "")
        else:
            data = path.read_bytes()
            snapshot[rel] = (
                "file",
                len(data),
                info.st_mtime_ns,
                hashlib.sha256(data).hexdigest(),
            )
    return snapshot


@pytest.mark.parametrize("name", SCRIPTS)
def test_help_prints_usage_without_root(tmp_path: Path, name: str) -> None:
    script = ZDIR / name
    assert script.is_file(), script
    home, bindir = _stub_path(tmp_path)

    done = _run(script, "--help", env=_env(home, bindir))

    assert done.returncode == 0, (name, done.returncode, done.stdout, done.stderr)
    assert done.stdout.strip(), f"{name}: пустая справка"
    output = done.stdout + done.stderr
    for bad in FORBIDDEN:
        assert bad not in output, (name, bad, output)


@pytest.mark.parametrize("name", EXPLICIT_USAGE)
def test_unknown_argument_is_usage_with_error(tmp_path: Path, name: str) -> None:
    script = ZDIR / name
    home, bindir = _stub_path(tmp_path)

    done = _run(script, "--junk", env=_env(home, bindir))

    assert done.returncode != 0, (name, done.stdout)
    output = done.stdout + done.stderr
    for marker in EXPLICIT_USAGE[name]:
        assert marker in output, (name, marker, output)


def test_hostlist_help_changes_nothing(tmp_path: Path) -> None:
    script = ZDIR / "zapret-hostlist.sh"
    home, bindir = _stub_path(tmp_path)
    # Конфиг zapret — внутри temp HOME: если --help когда-нибудь провалится в
    # рабочую ветку, cp конфига и запись списка доменов станут видны в снимке.
    zapret_dir = home / ".zapret"
    (zapret_dir / "ipset").mkdir(parents=True)
    (zapret_dir / "config").write_text("NFQWS_OPT=\"\"\n", encoding="utf-8")
    # Мусор в temp HOME, по которому видно, что скрипт пошёл в рабочую ветку.
    (home / ".config" / "omavpn").mkdir(parents=True)
    (home / ".config" / "omavpn" / "direct_domains.txt").write_text(
        "youtube.com\n", encoding="utf-8"
    )
    env = _env(home, bindir)
    env["ZAPRET_DIR_OVERRIDE"] = str(zapret_dir)
    before = _tree(home)

    done = _run(script, "--help", env=env)

    assert done.returncode == 0, (done.stdout, done.stderr)
    assert _tree(home) == before, "zapret-hostlist.sh --help изменил файлы в HOME"
