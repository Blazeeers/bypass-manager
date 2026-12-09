"""install.sh: ассеты Xray и sing-box выбираются по ``uname -m``.

Блок между маркерами ``# >>> assets-by-arch`` и ``# <<< assets-by-arch``
извлекается и исполняется в bash с подменённой функцией ``uname``. Сети и
записи в файлы не нужно: проверяются имена ассетов, закреплённые хеши, штатные
URL и env-переопределение (единственный способ поставить пакет на архитектуру,
для которой готовой сборки нет).
"""

from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

import pytest

BASH = shutil.which("bash") or "/bin/bash"
REPO = Path(__file__).resolve().parents[1]
INSTALL = REPO / "install.sh"
BEGIN = "# >>> assets-by-arch"
END = "# <<< assets-by-arch"

XRAY_VER = "26.3.27"
SB_VER = "1.14.1"
XRAY_DL = f"https://github.com/XTLS/Xray-core/releases/download/v{XRAY_VER}"
SB_DL = f"https://github.com/SagerNet/sing-box/releases/download/v{SB_VER}"

pytestmark = pytest.mark.skipif(not INSTALL.is_file(), reason="нет install.sh")


def _arch_block() -> str:
    text = INSTALL.read_text(encoding="utf-8")
    start = text.find(BEGIN)
    end = text.find(END)
    assert start != -1 and end != -1, "в install.sh нет маркеров assets-by-arch"
    assert start < end, "маркеры assets-by-arch стоят не по порядку"
    return text[text.index("\n", start) + 1:end]


def _run(
    tmp_path: Path, machine: str, extra_env: dict[str, str] | None = None
) -> tuple[subprocess.CompletedProcess, dict[str, str]]:
    """Исполнить блок выбора ассетов; вернуть процесс и его переменные."""
    script = "\n".join([
        "set -euo pipefail",
        # Установщик спрашивает только `uname -m`: остального от него не нужно.
        f"uname() {{ printf '%s\\n' '{machine}'; }}",
        f"XRAY_VER={XRAY_VER}",
        f"SB_VER={SB_VER}",
        _arch_block(),
        'printf "%s\\n" \\',
        '  "XRAY_ASSET=$XRAY_ASSET" "SB_ASSET=$SB_ASSET" \\',
        '  "XRAY_SHA256=$XRAY_SHA256" "SB_SHA256=$SB_SHA256" \\',
        '  "XRAY_URL=$XRAY_URL" "SB_URL=$SB_URL"',
        "",
    ])
    env = {
        "PATH": "/usr/bin:/bin",
        "HOME": str(tmp_path),
        "LANG": "C.UTF-8",
        "LC_ALL": "C.UTF-8",
    }
    env.update(extra_env or {})
    proc = subprocess.run([BASH, "-c", script], capture_output=True,
                          text=True, env=env, timeout=30, cwd=str(tmp_path))
    values: dict[str, str] = {}
    for line in proc.stdout.splitlines():
        key, sep, value = line.partition("=")
        if sep:
            values[key] = value
    return proc, values


def test_x86_64_keeps_pinned_amd64_assets(tmp_path: Path) -> None:
    proc, values = _run(tmp_path, "x86_64")

    assert proc.returncode == 0, proc.stderr
    assert values["XRAY_ASSET"] == "Xray-linux-64.zip"
    assert values["SB_ASSET"] == f"sing-box-{SB_VER}-linux-amd64.tar.gz"
    assert values["XRAY_SHA256"] == (
        "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae"
    )
    assert values["SB_SHA256"] == (
        "12cb2816b52febb356f6a885b740cc8758c3f30b8ae0ca8edba80f0d2d35343f"
    )
    assert values["XRAY_URL"] == f"{XRAY_DL}/Xray-linux-64.zip"
    assert values["SB_URL"] == f"{SB_DL}/sing-box-{SB_VER}-linux-amd64.tar.gz"


@pytest.mark.parametrize(
    ("machine", "xray_asset", "sb_asset", "xray_sha", "sb_sha"),
    [
        (
            "aarch64",
            "Xray-linux-arm64-v8a.zip",
            f"sing-box-{SB_VER}-linux-arm64.tar.gz",
            "4d30283ae614e3057f730f67cd088a42be6fdf91f8639d82cb69e48cde80413c",
            "6060b42fa84c5dcaeae1799af7f61b0f1ae4855d9d5ddc9e02baba17154b3ae2",
        ),
        (
            "armv7l",
            "Xray-linux-arm32-v7a.zip",
            f"sing-box-{SB_VER}-linux-armv7.tar.gz",
            "c7265ae13c63ca0241a037df4ef960ad37938c8a67d984cc08834b2cfdf5654b",
            "f2c8af2e3576f40f8ab0d06e1d44840e4eb6bcf410ba8d42381781cb0d6fe41b",
        ),
        (
            "armv6l",
            "Xray-linux-arm32-v6.zip",
            f"sing-box-{SB_VER}-linux-armv6.tar.gz",
            "0c6e751e2bba3f3ff09a793dd6a6bc45fd6fd89f49b49dfc0cf6d922dc123bec",
            "62ab9ef6ae87deaf13f42c91f6a84f1c68fdd920f4e3e941b859da0a54a5c383",
        ),
    ],
)
def test_known_arches_pick_their_own_assets(
    tmp_path: Path,
    machine: str,
    xray_asset: str,
    sb_asset: str,
    xray_sha: str,
    sb_sha: str,
) -> None:
    proc, values = _run(tmp_path, machine)

    assert proc.returncode == 0, proc.stderr
    assert values["XRAY_ASSET"] == xray_asset
    assert values["SB_ASSET"] == sb_asset
    assert values["XRAY_SHA256"] == xray_sha
    assert values["SB_SHA256"] == sb_sha
    assert values["XRAY_URL"] == f"{XRAY_DL}/{xray_asset}"
    assert values["SB_URL"] == f"{SB_DL}/{sb_asset}"


def test_unknown_arch_without_env_fails(tmp_path: Path) -> None:
    """Без ручных значений — понятный отказ, а не установка чужих бинарей."""
    proc, values = _run(tmp_path, "riscv64")

    assert proc.returncode != 0, proc.stdout
    assert values == {}, "после отказа ничего не должно выполняться"
    assert "Неподдерживаемая архитектура" in proc.stderr
    assert "riscv64" in proc.stderr
    for name in ("XRAY_URL", "XRAY_SHA256", "SB_URL", "SB_SHA256"):
        assert name in proc.stderr


def test_unknown_arch_with_partial_env_fails(tmp_path: Path) -> None:
    """Половина значений — тот же отказ: без хеша установка не проверяема."""
    proc, _ = _run(tmp_path, "riscv64", {
        "XRAY_URL": "https://mirror.invalid/riscv/xray.zip",
        "SB_URL": "https://mirror.invalid/riscv/sing-box.tar.gz",
    })

    assert proc.returncode != 0, proc.stdout
    assert "XRAY_SHA256" in proc.stderr and "SB_SHA256" in proc.stderr


def test_unknown_arch_with_full_env_continues(tmp_path: Path) -> None:
    """Все четыре значения заданы — установка продолжается с URL из env."""
    env = {
        "XRAY_URL": "https://mirror.invalid/riscv/xray.zip",
        "XRAY_SHA256": "a" * 64,
        "SB_URL": "https://mirror.invalid/riscv/sing-box.tar.gz",
        "SB_SHA256": "b" * 64,
    }
    proc, values = _run(tmp_path, "riscv64", env)

    assert proc.returncode == 0, proc.stderr
    assert values["XRAY_URL"] == env["XRAY_URL"]
    assert values["SB_URL"] == env["SB_URL"]
    assert values["XRAY_SHA256"] == env["XRAY_SHA256"]
    assert values["SB_SHA256"] == env["SB_SHA256"]
    # Имена для сообщений verify_sha256 берутся из basename URL.
    assert values["XRAY_ASSET"] == "xray.zip"
    assert values["SB_ASSET"] == "sing-box.tar.gz"


def test_missing_uname_is_reported_as_its_own_reason(tmp_path: Path) -> None:
    """Нет uname — отдельный текст: «unknown» читался бы как архитектура."""
    script = "\n".join([
        "set -euo pipefail",
        f"XRAY_VER={XRAY_VER}",
        f"SB_VER={SB_VER}",
        _arch_block(),
        'printf "%s\\n" "XRAY_ASSET=$XRAY_ASSET"',
        "",
    ])
    proc = subprocess.run(
        [BASH, "-c", script], capture_output=True, text=True, timeout=30,
        cwd=str(tmp_path),
        env={"PATH": "", "HOME": str(tmp_path), "LANG": "C.UTF-8"},
    )

    assert proc.returncode != 0, proc.stdout
    assert "uname" in proc.stderr
    assert "Неподдерживаемая архитектура" not in proc.stderr


def test_env_overrides_url_on_known_arch(tmp_path: Path) -> None:
    """На известной архитектуре env тоже важнее: это и было сломано."""
    proc, values = _run(
        tmp_path, "x86_64",
        {"XRAY_URL": "https://example.invalid/my-xray.zip"},
    )

    assert proc.returncode == 0, proc.stderr
    assert values["XRAY_URL"] == "https://example.invalid/my-xray.zip"
    # Непереопределённое остаётся штатным.
    assert values["SB_URL"] == f"{SB_DL}/sing-box-{SB_VER}-linux-amd64.tar.gz"
    assert values["XRAY_SHA256"] == (
        "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae"
    )
