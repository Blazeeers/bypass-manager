"""install.sh --plugin-only: только QML-плагин, без root и VPN-части.

Установщик запускается как есть, но в песочнице: HOME — временный каталог,
PATH — только stub-каталог со ссылками на нужные coreutils и заглушками
omarchy/sudo/pkexec/systemctl/setcap/curl. Заглушки пишут вызовы в лог, поэтому
тест видит, что привилегированные команды не звались, а VPN-файлы не появились.
"""

from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parents[1]
INSTALL = REPO_ROOT / "install.sh"
PLUGIN_ID = "io.github.blazeeers.omavpn"
BASH = shutil.which("bash") or "/bin/bash"

# Команды, которых в режиме --plugin-only быть не должно.
FORBIDDEN = ("sudo", "pkexec", "setcap", "systemctl", "curl")

# Что реально нужно install.sh до раннего выхода (плюс запас на будущее).
TOOLS = (
    "dirname", "cp", "mkdir", "cat", "rm", "install", "mktemp", "date",
    "sed", "awk", "grep", "head", "tail", "sleep", "seq", "timeout",
)


def _stub(path: Path, body: str) -> None:
    path.write_text(f"#!{BASH}\n{body}", encoding="utf-8")
    path.chmod(0o755)


def _stubbin(tmp: Path) -> Path:
    bindir = tmp / "stubbin"
    bindir.mkdir()
    for name in TOOLS:
        found = shutil.which(name)
        if found:
            (bindir / name).symlink_to(found)
    return bindir


def _run(
    tmp: Path, *, omarchy: bool = True, enable_ok: bool = True
) -> tuple[subprocess.CompletedProcess[str], Path, str]:
    home = tmp / "home"
    home.mkdir()
    bindir = _stubbin(tmp)
    log = tmp / "calls.log"

    for name in FORBIDDEN:
        _stub(bindir / name, f'printf "{name} %s\\n" "$*" >>"$STUB_LOG"\nexit 1\n')

    if omarchy:
        _stub(
            bindir / "omarchy-shell",
            'printf "omarchy-shell %s\\n" "$*" >>"$STUB_LOG"\nexit 0\n',
        )
        if enable_ok:
            body = 'printf "omarchy %s\\n" "$*" >>"$STUB_LOG"\nexit 0\n'
        else:
            body = (
                'if [ "$1" = plugin ] && [ "$2" = enable ]; then\n'
                '  printf "omarchy %s\\n" "$*" >>"$STUB_LOG"\n'
                "  exit 1\n"
                "fi\n"
                'printf "omarchy %s\\n" "$*" >>"$STUB_LOG"\nexit 0\n'
            )
        _stub(bindir / "omarchy", body)

    env = {"HOME": str(home), "PATH": str(bindir), "STUB_LOG": str(log)}
    proc = subprocess.run(
        [BASH, str(INSTALL), "--plugin-only"],
        capture_output=True,
        text=True,
        env=env,
        timeout=60,
    )
    calls = log.read_text(encoding="utf-8") if log.exists() else ""
    return proc, home, calls


def _called(calls: str) -> set[str]:
    return {line.split()[0] for line in calls.splitlines() if line.strip()}


def _plugin_dir(home: Path) -> Path:
    return home / ".config" / "omarchy" / "plugins" / PLUGIN_ID


def test_plugin_only_success_installs_widget_without_root(tmp_path):
    proc, home, calls = _run(tmp_path)

    assert proc.returncode == 0, proc.stderr
    plugin = _plugin_dir(home)
    assert (plugin / "PanelV4.qml").is_file()
    assert (plugin / "manifest.json").is_file()
    assert (plugin / "components" / "StatusIcon.qml").is_file()
    assert (plugin / "pages" / "DashboardPage.qml").is_file()

    called = _called(calls)
    assert called.isdisjoint(FORBIDDEN), f"вызваны запрещённые команды: {called & set(FORBIDDEN)}"
    assert "omarchy-shell" in called
    assert "omarchy" in called
    assert "plugin enable" in calls
    assert "--section right" in calls

    # VPN-часть и службы не ставились.
    for sub in (".local/bin", ".local/lib", ".config/systemd"):
        path = home / sub
        assert not path.exists() or not any(path.iterdir()), f"появилось {sub}"


def test_plugin_only_without_omarchy_is_not_a_false_success(tmp_path):
    proc, home, calls = _run(tmp_path, omarchy=False)

    assert proc.returncode != 0, "без omarchy-команд плагин не включён — это не успех"
    assert (_plugin_dir(home) / "PanelV4.qml").is_file(), "файлы всё же должны лечь"
    assert "скопирован" in proc.stderr and "не включён" in proc.stderr
    assert _called(calls).isdisjoint(FORBIDDEN)
    assert not (home / ".local" / "bin").exists()
    assert not (home / ".local" / "lib").exists()


def test_plugin_only_enable_refusal_is_error_with_copied_files(tmp_path):
    proc, home, calls = _run(tmp_path, enable_ok=False)

    assert proc.returncode != 0
    assert (_plugin_dir(home) / "PanelV4.qml").is_file()
    assert "не включён" in proc.stderr
    assert "plugin enable" in calls, "попытка включения должна быть видна"
    assert _called(calls).isdisjoint(FORBIDDEN)


def test_help_exits_before_any_environment_checks(tmp_path):
    bindir = _stubbin(tmp_path)
    env = {"HOME": str(tmp_path / "home"), "PATH": str(bindir)}
    (tmp_path / "home").mkdir()
    proc = subprocess.run(
        [BASH, str(INSTALL), "--help"],
        capture_output=True,
        text=True,
        env=env,
        timeout=30,
    )
    assert proc.returncode == 0
    assert "--plugin-only" in proc.stdout
    assert not (tmp_path / "home" / ".config").exists()
    assert not (tmp_path / "home" / ".local").exists()
