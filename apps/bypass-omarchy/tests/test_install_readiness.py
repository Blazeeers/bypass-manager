"""install.sh: готовность агента проверяется повтором status до дедлайна.

Функции извлекаются из install.sh текстом: запускать весь установщик в тесте
нельзя — он трогает систему. Проверяем именно логику повтора и дедлайн.
"""

from __future__ import annotations

import os
import subprocess
import time
from pathlib import Path

import pytest

REPO_ROOT = Path(__file__).resolve().parents[1]


def _functions() -> str:
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    start = text.find("agent_status() {")
    wait = text.find("wait_agent_ready() {")
    assert start != -1 and wait != -1, "в install.sh нет agent_status/wait_agent_ready"
    end = text.find("\n}\n", wait)
    assert end != -1, "не найден конец wait_agent_ready"
    return text[start:end + 3]


def _run(tmp_path: Path, body: str, timeout: float = 20) -> tuple[int, float, str]:
    counter = tmp_path / "calls"
    ctl = tmp_path / "omavpnctl"
    ctl.write_text(
        "#!/usr/bin/env bash\n"
        f'count=$(( $(cat "{counter}" 2>/dev/null || echo 0) + 1 ))\n'
        f'printf "%s" "$count" > "{counter}"\n'
        + body,
        encoding="utf-8",
    )
    ctl.chmod(0o755)
    script = (
        f'LOCAL_BIN="{tmp_path}"\n'
        + _functions()
        + "\nwait_agent_ready "
        + str(timeout)
        + "\n"
    )
    started = time.monotonic()
    proc = subprocess.run(
        ["bash", "-c", script], capture_output=True, text=True, timeout=timeout + 15
    )
    elapsed = time.monotonic() - started
    return proc.returncode, elapsed, counter.read_text() if counter.exists() else "0"


def test_wait_agent_ready_retries_until_status_answers(tmp_path):
    """Первые две попытки — отказ, третья отвечает: ждём, а не падаем сразу."""
    code, elapsed, calls = _run(tmp_path, 'if [ "$count" -lt 3 ]; then exit 1; fi\nexit 0\n')
    assert code == 0, "повтор status не дождался ответа"
    assert int(calls) == 3
    assert elapsed < 10, f"ожидание вышло за разумный предел: {elapsed:.1f} с"


def test_wait_agent_ready_honours_deadline(tmp_path):
    """Нет ответа — функция возвращает отказ после дедлайна, а не висит."""
    code, elapsed, calls = _run(tmp_path, "exit 1\n", timeout=2)
    assert code != 0, "без ответа status готовность не должна подтверждаться"
    assert elapsed >= 1.0, f"дедлайн 2 с завершился слишком рано: {elapsed:.1f} с"
    assert int(calls) >= 2, "должен быть повтор, а не одна попытка"


def _readiness_functions() -> str:
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    start = text.find("readiness() {")
    func = text.find("install_result_code() {")
    assert start != -1 and func != -1, "в install.sh нет readiness-функций"
    end = text.find("\n", func)
    assert end != -1
    return text[start:end + 1]


@pytest.mark.parametrize(
    ("agent_fail", "panel_fail", "rc"),
    [("агент", "", 1), ("", "панель", 1), ("", "", 0)],
)
def test_readiness_matrix(agent_fail, panel_fail, rc):
    """VPN-таймеры — всегда; autostart и rc — только при полной готовности."""
    script = (
        "RUNTIME_OK=1\n"
        + _readiness_functions()
        + '\nreadiness "$AGENT_FAIL" "$PANEL_FAIL"\n'
        + "vpn_timers_ready; echo timers:$?\n"
        + "autostart_ready; echo autostart:$?\n"
        + "install_result_code; echo rc:$?\n"
    )
    env = dict(os.environ, AGENT_FAIL=agent_fail, PANEL_FAIL=panel_fail)
    proc = subprocess.run(["bash", "-c", script], capture_output=True, text=True, env=env)
    lines = dict(line.split(":", 1) for line in proc.stdout.strip().splitlines())

    assert lines["timers"] == "0", "VPN-таймеры не зависят от панели/агента"
    assert lines["autostart"] == ("0" if rc == 0 else "1")
    assert lines["rc"] == str(rc)


def test_install_gates_timers_and_autostart():
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    assert text.count("if vpn_timers_ready; then") >= 4
    assert "if autostart_ready; then" in text
    assert "if ! install_result_code; then" in text


def _failure_block() -> str:
    """Итоговый блок install.sh: от `if ! install_result_code` до закрывающего `fi`."""
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    start = text.find("if ! install_result_code; then")
    success = text.find("\ncat <<EOF\n\nГотово.", start)
    assert start != -1 and success != -1, "не найден итоговый блок install.sh"
    end = text.rfind("fi", start, success)
    assert end != -1, "не найден конец итогового блока"
    return text[start:end + 2]


@pytest.mark.parametrize(
    ("root_fail", "rc", "autostart"),
    [("1", 1, 1), ("", 0, 0)],
)
def test_root_denied_blocks_autostart_and_success(tmp_path, root_fail, rc, autostart):
    """Отказ root — провал установки: rc≠0, без «Готово», autostart не включается.

    root не вызывается: берём готовые функции установщика и итоговый блок,
    подставляем состояние (как будто агент и панель готовы). Таймеры обязаны
    остаться доступными и при отказе root — они не требуют caps.
    """
    script = (
        "RUNTIME_OK=1\n"
        + _readiness_functions()
        + '\nreadiness "" ""\n'
        + f'ROOT_FAIL="{root_fail}"\n'
        + "TIMERS_OK=1\nAUTOSTART_ENABLED=0\n"
        + 'HERE="/repo"\n'
        + 'AGENT_UNIT_NAME="omavpn-agent.service"\n'
        + 'PLUGIN_ID="io.github.blazeeers.omavpn"\n'
        + "vpn_timers_ready; echo timers:$?\n"
        + "autostart_ready; echo autostart:$?\n"
        + "install_result_code; echo rc:$?\n"
        + _failure_block()
        + "\n"
    )
    proc = subprocess.run(["bash", "-c", script], capture_output=True, text=True)
    lines = dict(
        line.split(":", 1)
        for line in proc.stdout.strip().splitlines()
        if ":" in line
    )

    assert lines["timers"] == "0", "VPN-таймеры не должны зависеть от root"
    assert lines["autostart"] == str(autostart), "autostart без root включать нельзя"
    assert lines["rc"] == str(rc), "код установки должен отражать отказ root"
    assert proc.returncode == rc, "итоговый блок должен завершаться тем же кодом"

    if rc != 0:
        assert "Готово" not in proc.stdout + proc.stderr, "нельзя писать «Готово»"
        assert "root-owned" in proc.stderr and "caps" in proc.stderr
        assert "./install.sh" in proc.stderr, "нужна точная команда повтора"
        assert (
            "sudo ./install.sh" not in proc.stderr
        ), "запуск через sudo запрещён: пользовательская часть уедет в /root"
        assert "VPN работать не будет" in proc.stderr
    else:
        assert "Готово" not in proc.stdout + proc.stderr
        assert proc.stderr.strip() == ""


def test_install_sets_root_fail_on_root_denial():
    """Регрессия: отказ root-части должен выставлять ROOT_FAIL, а не только warn."""
    text = (REPO_ROOT / "install.sh").read_text(encoding="utf-8")
    assert 'ROOT_FAIL=""' in text, "ROOT_FAIL должен быть объявлен"
    assert "ROOT_FAIL=1" in text, "отказ root должен выставлять ROOT_FAIL"

