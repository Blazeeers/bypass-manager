"""install.sh: активный агент останавливается на время установки и поднимается.

Раньше установщик отказывался работать при живом omavpn-agent.service, а панель
(кнопка «обновить») по определению работает при живом агенте — обновление из
панели всегда упиралось в отказ. Теперь установщик останавливает юнит сам и
возвращает его на выходе (trap EXIT, в том числе при сбое).

Весь установщик в тесте не запускается (он трогает систему и сеть): проверяем
блок гейта, извлечённый из install.sh текстом, как это уже делается для
agent_status/wait_agent_ready. Плюс отдельные проверки: --plugin-only агент не
трогает, и trap'ы на EXIT не затирают друг друга.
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

pytestmark = pytest.mark.skipif(not INSTALL.is_file(), reason="нет install.sh")

# Что нужно install.sh до раннего выхода в --plugin-only.
TOOLS = (
    "dirname", "cp", "mkdir", "cat", "rm", "install", "mktemp", "date",
    "sed", "awk", "grep", "head", "tail", "sleep", "seq", "timeout",
)

# Заглушка systemctl: статус юнита моделируется файлом active в STUB_STATE,
# все вызовы пишутся в STUB_LOG. Реальных действий нет.
SYSTEMCTL_STUB = """\
printf "systemctl %s\\n" "$*" >>"$STUB_LOG"
if [ "$1" = "--user" ]; then shift; fi
cmd="$1"
case "$cmd" in
  is-active)
    if [ -f "$STUB_STATE/active" ]; then exit 0; fi
    exit 1
    ;;
  stop)
    if [ -n "${STUB_STOP_FAIL:-}" ]; then exit 1; fi
    rm -f "$STUB_STATE/active"
    exit 0
    ;;
  start)
    touch "$STUB_STATE/active"
    exit 0
    ;;
esac
exit 0
"""


def _stub(path: Path, body: str) -> None:
    path.write_text(f"#!{BASH}\n{body}", encoding="utf-8")
    path.chmod(0o755)


def _bindir(tmp: Path) -> Path:
    bindir = tmp / "bindir"
    bindir.mkdir()
    for name in TOOLS:
        found = shutil.which(name)
        if found:
            (bindir / name).symlink_to(found)
    (tmp / "state").mkdir()
    _stub(bindir / "systemctl", SYSTEMCTL_STUB)
    return bindir


def _guard_block() -> str:
    """Блок «активный агент» из install.sh — от заголовка до проверки getcap."""
    text = INSTALL.read_text(encoding="utf-8")
    start = text.find("# --- Активный агент")
    end = text.find("# getcap — только чтобы показать")
    assert start != -1, "в install.sh нет блока остановки агента"
    assert end != -1 and start < end, "не найден конец блока остановки агента"
    return text[start:end]


def _run_guard(
    tmp_path: Path, *, active: bool, stop_fails: bool = False
) -> tuple[subprocess.CompletedProcess[str], str]:
    bindir = _bindir(tmp_path)
    home = tmp_path / "home"
    home.mkdir()
    log = tmp_path / "calls.log"
    state = tmp_path / "state"
    if active:
        (state / "active").touch()

    script = (
        "set -euo pipefail\n"
        "say() { printf '==> %s\\n' \"$*\"; }\n"
        "warn() { printf '[!] %s\\n' \"$*\" >&2; }\n"
        + _guard_block()
        + "\necho reached-end\n"
    )
    env = {
        "HOME": str(home),
        "PATH": str(bindir),
        "STUB_LOG": str(log),
        "STUB_STATE": str(state),
    }
    if stop_fails:
        env["STUB_STOP_FAIL"] = "1"
    proc = subprocess.run(
        [BASH, "-c", script], capture_output=True, text=True, env=env, timeout=60
    )
    calls = log.read_text(encoding="utf-8") if log.exists() else ""
    return proc, calls


def _lines(calls: str, fragment: str) -> list[int]:
    return [i for i, line in enumerate(calls.splitlines()) if fragment in line]


def test_active_agent_is_stopped_and_started_back(tmp_path: Path):
    """Агент активен: stop до установки, start на выходе, установка продолжается."""
    proc, calls = _run_guard(tmp_path, active=True)

    assert proc.returncode == 0, proc.stdout + proc.stderr
    assert "reached-end" in proc.stdout, "гейт не должен обрывать установку"
    assert "Останавливаю агент на время установки" in proc.stdout

    stops = _lines(calls, " --user stop omavpn-agent.service")
    starts = _lines(calls, " --user start omavpn-agent.service")
    assert stops, f"не было systemctl --user stop: {calls!r}"
    assert starts, f"агент не поднят обратно: {calls!r}"
    assert stops[0] < starts[0], "start должен идти после stop"


def test_inactive_agent_is_not_touched(tmp_path: Path):
    """Агент не активен: ни stop, ни start — установщик его не трогает."""
    proc, calls = _run_guard(tmp_path, active=False)

    assert proc.returncode == 0, proc.stdout + proc.stderr
    assert "reached-end" in proc.stdout
    assert "Останавливаю агент" not in proc.stdout
    assert not _lines(calls, " --user stop"), calls
    assert not _lines(calls, " --user start"), calls


def test_failed_stop_keeps_refusal_and_does_not_start(tmp_path: Path):
    """stop не удался: прежний отказ (rc=1) с понятным сообщением и без start."""
    proc, calls = _run_guard(tmp_path, active=True, stop_fails=True)

    assert proc.returncode == 1, proc.stdout + proc.stderr
    assert "reached-end" not in proc.stdout, "после неудачного stop установка не идёт"
    assert "Не удалось остановить omavpn-agent.service" in proc.stderr
    assert "systemctl --user stop omavpn-agent.service && ./install.sh" in proc.stderr
    assert not _lines(calls, " --user start"), "не останавливали — нечего поднимать"


def _run_plugin_only(case: Path, flag: str) -> tuple[subprocess.CompletedProcess[str], str]:
    """Настоящий install.sh --plugin-only при активном (по заглушке) агенте."""
    bindir = _bindir(case)
    home = case / "home"
    home.mkdir()
    log = case / "calls.log"
    (case / "state" / "active").touch()

    _stub(bindir / "omarchy-shell", "exit 0\n")
    _stub(bindir / "omarchy", "exit 0\n")

    env = {
        "HOME": str(home),
        "PATH": str(bindir),
        "STUB_LOG": str(log),
        "STUB_STATE": str(case / "state"),
    }
    proc = subprocess.run(
        [BASH, str(INSTALL), flag],
        capture_output=True, text=True, env=env, timeout=60,
    )
    calls = log.read_text(encoding="utf-8") if log.exists() else ""
    return proc, calls


def test_plugin_only_does_not_touch_the_agent(tmp_path: Path):
    """--plugin-only (и алиас --no-root) не останавливает и не запускает агент."""
    for flag in ("--plugin-only", "--no-root"):
        case = tmp_path / flag.strip("-")
        case.mkdir()
        proc, calls = _run_plugin_only(case, flag)

        assert proc.returncode == 0, proc.stdout + proc.stderr
        plugin = case / "home" / ".config" / "omarchy" / "plugins" / PLUGIN_ID
        assert (plugin / "PanelV4.qml").is_file()
        assert "systemctl" not in calls, f"{flag} зовёт systemctl: {calls!r}"
        assert "Останавливаю агент" not in proc.stdout


def test_exit_trap_chains_tx_cleanup():
    """Второй trap на EXIT затирает первый: оба действия должны быть в одном."""
    text = INSTALL.read_text(encoding="utf-8")

    assert "trap agent_restore EXIT" in text, "агент не возвращается на выходе"
    assert "trap 'tx_cleanup; agent_restore' EXIT" in text, (
        "trap tx_cleanup затёр бы agent_restore — нужен общий handler"
    )
    assert "trap tx_cleanup EXIT" not in text, "одиночный trap tx_cleanup затрёт агент"
    # Блок агента — до транзакции, иначе agent_restore не определён к моменту trap.
    assert text.find("agent_restore() {") < text.find("trap 'tx_cleanup; agent_restore' EXIT")
    # Плагинный режим выходит раньше: агент в нём не трогается по построению.
    assert text.find('if [ "$PLUGIN_ONLY" = 1 ]; then') < text.find("AGENT_WAS_ACTIVE=0")
