"""Регрессии ревью 4.0.7: аргументы uninstall.sh и безопасный HOOK_CMD."""

from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

REPO = Path(__file__).resolve().parents[1]


def _uninstall_copy(tmp_path: Path) -> Path:
    """Копия uninstall.sh: справку и разбор аргументов проверяем без удаления."""
    target = tmp_path / "uninstall.sh"
    shutil.copyfile(REPO / "uninstall.sh", target)
    return target


def test_uninstall_help_and_unknown_arg(tmp_path):
    script = _uninstall_copy(tmp_path)

    help_run = subprocess.run(
        ["bash", str(script), "--help"], capture_output=True, text=True
    )
    assert help_run.returncode == 0
    assert "Удаление omavpn" in help_run.stdout

    bogus_run = subprocess.run(
        ["bash", str(script), "--bogus"], capture_output=True, text=True
    )
    assert bogus_run.returncode == 2
    assert "Неизвестный аргумент" in bogus_run.stderr


def test_install_hook_command_has_no_home_interpolation():
    """Код root-части не собирается строкой с подстановкой пути."""
    text = (REPO / "install.sh").read_text(encoding="utf-8")

    assert 'sh -c "' not in text
    assert "HOOK_CMD=(sh -c '" in text
    assert '"$SYS_BIN"' in text
    assert '"$LOCAL_BIN"' in text
