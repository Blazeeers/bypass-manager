"""manifest-read.py: пины установщиков из манифеста bypass-manager (шаг C).

Хелпер запускается подпроцессом против реального манифеста монорепо;
значения сверяются с самим манифестом (он — источник правды) плюс один
якорь на известный хеш xray amd64. Сеть не используется.
Запуск:
    python -m pytest tests/test_manifest_read.py -v
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

import pytest

REPO = Path(__file__).resolve().parents[1]          # apps/bypass-omarchy
MONOREPO = REPO.parents[1]                          # корень монорепо
HELPER = REPO / "bin" / "manifest-read.py"
INSTALL = REPO / "install.sh"
# Аудит d5d0ed4, Q03: манифест — часть пакета ядра (src-layout).
MANIFEST = (MONOREPO / "src" / "bypass_manager"
            / "manifest" / "components.json")
BASH = "/bin/bash"

pytestmark = pytest.mark.skipif(not HELPER.is_file(),
                                reason="нет bin/manifest-read.py")

#: Якорь регрессии: если манифест изменится — тест заставит пересверить.
XRAY_AMD64_SHA = "23cd9af937744d97776ee35ecad4972cf4b2109d1e0fe6be9930467608f7c8ae"


def _run(*args: str, manifest_env: str | None = None
         ) -> subprocess.CompletedProcess:
    env = {"PATH": "/usr/bin:/bin", "HOME": "/tmp", "LANG": "C.UTF-8"}
    if manifest_env is not None:
        env["BYPASS_MANAGER_MANIFEST"] = manifest_env
    return subprocess.run(
        [sys.executable, str(HELPER), *args],
        capture_output=True, text=True, env=env, timeout=30)


def _parse(out: str) -> dict[str, str]:
    values: dict[str, str] = {}
    for line in out.splitlines():
        key, sep, value = line.partition("=")
        if sep:
            values[key] = value.strip("'")
    return values


def _manifest() -> dict:
    return json.loads(MANIFEST.read_text(encoding="utf-8"))


class TestPinsFromRealManifest:
    @pytest.mark.parametrize("arch", ["amd64", "arm64", "armv7", "armv6"])
    def test_values_match_manifest(self, arch: str) -> None:
        proc = _run("--arch", arch)
        assert proc.returncode == 0, proc.stderr
        values = _parse(proc.stdout)
        components = _manifest()["components"]
        for name, prefix in (("xray", "MAN_XRAY"), ("sing-box", "MAN_SB")):
            asset = components[name]["assets"][f"linux/{arch}"]
            assert values[f"{prefix}_VER"] == components[name]["pinned"]
            assert values[f"{prefix}_SHA256"] == asset["sha256"]
            assert values[f"{prefix}_ASSET"] == asset["file"]

    def test_xray_amd64_anchor(self) -> None:
        proc = _run("--arch", "amd64")
        assert proc.returncode == 0, proc.stderr
        assert _parse(proc.stdout)["MAN_XRAY_SHA256"] == XRAY_AMD64_SHA

    def test_tgws_amd64(self) -> None:
        proc = _run("--arch", "amd64")
        assert proc.returncode == 0, proc.stderr
        values = _parse(proc.stdout)
        assert values["MAN_TGWS_VER"] == "1.10.4"
        assert values["MAN_TGWS_ASSET"] == "TgWsProxy_linux_amd64"
        assert len(values["MAN_TGWS_SHA256"]) == 64

    def test_tgws_arm64_no_asset_empty_pins(self) -> None:
        # У релиза tg-ws-proxy нет linux-arm64 ассета — пины пустые,
        # версия закреплена (установка из исходников, старое поведение).
        proc = _run("--arch", "arm64")
        assert proc.returncode == 0, proc.stderr
        values = _parse(proc.stdout)
        assert values["MAN_TGWS_ASSET"] == ""
        assert values["MAN_TGWS_SHA256"] == ""
        assert values["MAN_TGWS_VER"] == "1.10.4"


class TestRefusals:
    def test_unknown_arch_explicit_does_not_fall_back(self) -> None:
        proc = _run("--arch", "riscv64")
        assert proc.returncode == 2
        assert "неизвестная архитектура" in proc.stderr

    def test_todo_sha_is_refusal(self, tmp_path: Path) -> None:
        manifest = _manifest()
        manifest["components"]["xray"]["assets"]["linux/amd64"][
            "sha256"] = "TODO"
        path = tmp_path / "components.json"
        path.write_text(json.dumps(manifest), encoding="utf-8")
        proc = _run("--arch", "amd64", manifest_env=str(path))
        assert proc.returncode == 3
        assert "TODO" in proc.stderr or "не закреплена" in proc.stderr

    def test_missing_manifest(self) -> None:
        proc = _run("--manifest", "/nonexistent/components.json")
        assert proc.returncode == 1
        assert "манифест" in proc.stderr

    def test_env_override_is_used(self, tmp_path: Path) -> None:
        manifest = _manifest()
        manifest["components"]["xray"]["pinned"] = "99.99.99"
        path = tmp_path / "components.json"
        path.write_text(json.dumps(manifest), encoding="utf-8")
        proc = _run("--arch", "amd64", manifest_env=str(path))
        assert proc.returncode == 0, proc.stderr
        assert _parse(proc.stdout)["MAN_XRAY_VER"] == "99.99.99"


class TestFallbackDrift:
    """Хардкод-фолбэки install.sh не должны молча разъезжаться с манифестом."""

    @staticmethod
    def _branch_hashes(machine_pat: str) -> tuple[str, str]:
        import re
        text = INSTALL.read_text(encoding="utf-8")
        match = re.search(re.escape(machine_pat) + r"\)\n(.*?)\n\s+;;",
                          text, re.S)
        assert match, f"ветка {machine_pat} не найдена в install.sh"
        body = match.group(1)
        xray = re.search(
            r'_xray_sha="\$\{MAN_XRAY_SHA256:-([0-9a-f]{64})\}"', body)
        sb = re.search(
            r'_sb_sha="\$\{MAN_SB_SHA256:-([0-9a-f]{64})\}"', body)
        assert xray and sb, f"ветка {machine_pat}: нет фолбэк-хешей"
        return xray.group(1), sb.group(1)

    @pytest.mark.parametrize("machine,arch", [
        ("x86_64|amd64", "amd64"),
        ("aarch64|arm64", "arm64"),
        ("armv7l|armv7", "armv7"),
        ("armv6l|armv6", "armv6"),
    ])
    def test_fallbacks_match_manifest(self, machine: str,
                                      arch: str) -> None:
        xray_sha, sb_sha = self._branch_hashes(machine)
        components = _manifest()["components"]
        assert xray_sha == components["xray"]["assets"][
            f"linux/{arch}"]["sha256"]
        assert sb_sha == components["sing-box"]["assets"][
            f"linux/{arch}"]["sha256"]


class TestShellIntegration:
    def test_eval_under_set_u(self) -> None:
        # Вывод хелпера обязан переживать eval под set -euo pipefail —
        # так его потребляет install.sh.
        script = (
            "set -euo pipefail; "
            f"out=\"$({sys.executable} {HELPER} --arch amd64)\"; "
            "eval \"$out\"; "
            "printf '%s' \"$MAN_XRAY_VER|$MAN_SB_VER|$MAN_TGWS_VER\""
        )
        proc = subprocess.run([BASH, "-c", script], capture_output=True,
                              text=True, timeout=30,
                              env={"PATH": "/usr/bin:/bin",
                                   "HOME": os.environ.get("HOME", "/tmp")})
        assert proc.returncode == 0, proc.stderr
        assert proc.stdout == "26.3.27|1.14.1|1.10.4"