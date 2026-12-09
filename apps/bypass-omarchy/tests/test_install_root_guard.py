"""install.sh: запуск от root запрещён, кроме OMAVPN_ALLOW_ROOT=1.

Установщик — пользовательский: под sudo HOME=/root, и CLI с панелью уехали бы
в /root. Проверяем отказ (id -u подменён заглушкой в PATH) и аварийный обход;
сам установщик запускается в песочнице --plugin-only, чтобы не трогать систему.
"""

from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]
INSTALL = REPO_ROOT / "install.sh"
PLUGIN_ID = "io.github.blazeeers.omavpn"
BASH = shutil.which("bash") or "/bin/bash"

ROOT_REFUSAL = "Не запускай установщик через sudo"

TOOLS = (
    "dirname", "cp", "mkdir", "cat", "rm", "install", "mktemp", "date",
    "sed", "awk", "grep", "head", "tail", "sleep", "seq", "timeout",
)

pytestmark = pytest.mark.skipif(not INSTALL.is_file(), reason="нет install.sh")


def _stub(path: Path, body: str) -> None:
    path.write_text(f"#!{BASH}\n{body}\n", encoding="utf-8")
    path.chmod(0o755)


def _bindir(tmp: Path, uid: str) -> Path:
    bindir = tmp / "bindir"
    bindir.mkdir()
    for name in TOOLS:
        found = shutil.which(name)
        if found:
            (bindir / name).symlink_to(found)
    # Подмена `id`: тест изображает запуск от root или от обычного пользователя.
    _stub(bindir / "id", f"echo {uid}")
    for name in ("sudo", "pkexec", "setcap", "systemctl", "curl"):
        _stub(bindir / name, 'echo "привилегированная команда не ожидалась" >&2\nexit 1')
    _stub(bindir / "omarchy-shell", "exit 0")
    _stub(bindir / "omarchy", "exit 0")
    return bindir


def _run(tmp: Path, *, uid: str,
         allow_root: bool = False) -> subprocess.CompletedProcess[str]:
    home = tmp / "home"
    home.mkdir(exist_ok=True)
    bindir = _bindir(tmp, uid)
    env = {"HOME": str(home), "PATH": str(bindir), "TMPDIR": str(tmp)}
    if allow_root:
        env["OMAVPN_ALLOW_ROOT"] = "1"
    return subprocess.run(
        [BASH, str(INSTALL), "--plugin-only"],
        capture_output=True, text=True, env=env, timeout=60,
    )


def test_root_is_refused_with_clear_message(tmp_path: Path):
    done = _run(tmp_path, uid="0")
    assert done.returncode == 1, done.stdout + done.stderr
    assert ROOT_REFUSAL in done.stderr
    assert "OMAVPN_ALLOW_ROOT" in done.stderr
    # Ничего не установлено: HOME пользователя пуст.
    assert not (tmp_path / "home" / ".local").exists()
    assert not (tmp_path / "home" / ".config").exists()


def test_normal_user_installs_plugin_only(tmp_path: Path):
    done = _run(tmp_path, uid="1000")
    assert done.returncode == 0, done.stdout + done.stderr
    assert ROOT_REFUSAL not in done.stderr
    assert (tmp_path / "home" / ".config" / "omarchy" / "plugins" / PLUGIN_ID
            / "PanelV4.qml").is_file()


def test_allow_root_env_bypasses_the_guard(tmp_path: Path):
    done = _run(tmp_path, uid="0", allow_root=True)
    assert done.returncode == 0, done.stdout + done.stderr
    assert ROOT_REFUSAL not in done.stderr
    assert (tmp_path / "home" / ".config" / "omarchy" / "plugins" / PLUGIN_ID
            / "PanelV4.qml").is_file()
