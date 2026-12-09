"""Клиент ``omavpnctl``: status, watch, action, job; и запуск агента ``--once``."""

from __future__ import annotations

import json
import os
import subprocess
import sys
import time
from pathlib import Path

import pytest

from omavpn_core import state as state_mod
from omavpn_core.server import AgentServer

REPO_ROOT = Path(__file__).resolve().parents[1]
CTL = REPO_ROOT / "bin" / "omavpnctl"
AGENT = REPO_ROOT / "bin" / "omavpn-agent"


@pytest.fixture
def running_agent(sandbox):
    # В тестах не ходим в реальные bin/omavpn и bin/bypass-status: только
    # сокет и запись состояния в песочницу.
    server = AgentServer(
        refresh=0.5,
        status_enabled=False,
        health_enabled=False,
        traffic_enabled=False,
    )
    server.start()
    try:
        yield server
    finally:
        server.stop()


def run_ctl(server: AgentServer, *args: str, timeout: float = 15) -> subprocess.CompletedProcess:
    return subprocess.run(
        [sys.executable, str(CTL), "--socket", str(server.socket_path), *args],
        capture_output=True,
        text=True,
        timeout=timeout,
        env=os.environ.copy(),
    )


def test_ctl_status_prints_json(running_agent):
    result = run_ctl(running_agent, "status")
    assert result.returncode == 0, result.stderr
    snapshot = json.loads(result.stdout)
    assert snapshot["schema"] == 2
    assert snapshot["rev"] > 0
    assert "intent" in snapshot


def test_ctl_action_and_job_list(running_agent):
    # health.get — безопасное чтение состояния (Ф8); vpn.on дёргал бы живой VPN.
    read = run_ctl(running_agent, "action", "health.get")
    assert read.returncode == 0, read.stderr
    health = json.loads(read.stdout)
    assert health["ok"] is True
    assert "level" in health and "age" in health

    bad = run_ctl(running_agent, "action", "health.get", "не-json")
    assert bad.returncode == 2
    assert "не JSON" in bad.stderr

    listing = run_ctl(running_agent, "job", "list")
    assert listing.returncode == 0, listing.stderr
    assert json.loads(listing.stdout) == {"jobs": []}


def test_ctl_watch_prints_ndjson_and_exits(running_agent):
    process = subprocess.Popen(
        [
            sys.executable,
            str(CTL),
            "--socket",
            str(running_agent.socket_path),
            "watch",
            "--count",
            "2",
        ],
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
        env=os.environ.copy(),
    )
    deadline = time.monotonic() + 5
    try:
        while process.poll() is None and time.monotonic() < deadline:
            running_agent.bus.emit({"type": "traffic", "rx": 1024, "tx": 512})
            time.sleep(0.05)
        stdout, stderr = process.communicate(timeout=5)
    finally:
        if process.poll() is None:
            process.kill()
            process.communicate()
    assert process.returncode == 0, stderr
    lines = [line for line in stdout.splitlines() if line.strip()]
    assert len(lines) >= 2
    events = [json.loads(line) for line in lines]
    assert all("type" in event for event in events)
    assert events[0]["type"] == "state"


def test_ctl_without_agent_is_clear(sandbox):
    missing = Path(os.environ["OMAVPN_ROOT"]) / "nope.sock"
    result = subprocess.run(
        [sys.executable, str(CTL), "--socket", str(missing), "status"],
        capture_output=True,
        text=True,
        timeout=10,
        env=os.environ.copy(),
    )
    assert result.returncode == 2
    assert "агент не запущен" in result.stderr


def test_agent_once_writes_state(sandbox):
    # Без статуса/health/трафика: иначе агент зовёт реальные bin/omavpn и
    # bin/bypass-status, а CLI не знает OMAVPN_ROOT и трогает живой каталог
    # ~/.local/state/omavpn (omavpn refilter status создаёт временный .check-*).
    result = subprocess.run(
        [sys.executable, str(AGENT), "--once", "--no-status", "--no-health", "--no-traffic"],
        capture_output=True,
        text=True,
        timeout=20,
        env=os.environ.copy(),
    )
    assert result.returncode == 0, result.stderr
    assert "changed=" in result.stdout
    snapshot = state_mod.load_state()
    assert snapshot["schema"] == 2
    assert snapshot["rev"] > 0
    log_path = Path(os.environ["OMAVPN_ROOT"]) / ".local" / "state" / "omavpn" / "agent.log"
    assert log_path.is_file()
    assert "старт агента" in log_path.read_text(encoding="utf-8")
