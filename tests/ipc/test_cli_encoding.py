"""CLI must preserve Cyrillic text when pipes default to Windows cp1252."""

import os
import subprocess
import sys
from pathlib import Path


def test_redirected_cli_output() -> None:
    root = Path(__file__).resolve().parents[2]
    env = dict(os.environ, PYTHONIOENCODING="cp1252", PYTHONPATH=str(root / "src"))
    for args, expected in (
        (["tools/gen_ipc_registry.py", "--check"], "актуален"),
        (["-m", "bypass_manager.daemon", "--help"], "Демон"),
    ):
        result = subprocess.run(
            [sys.executable, *args], cwd=root, env=env,
            capture_output=True, timeout=30, check=True,
        )
        assert expected in result.stdout.decode("utf-8")
