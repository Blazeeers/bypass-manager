"""Ревью 4.0.8: `nodes` должен отдавать серверы указанного профиля.

Панель (`VpnCard.qml`) передаёт `profile_index` в `vpn.nodes`, но CLI-команда
`nodes` всегда брала текущий профиль: при выборе неактивного региона список
серверов оставался от активного. Здесь фиксируем argv модуля и поведение CLI.
"""

from __future__ import annotations

import json
import os
import subprocess
import sys
from pathlib import Path

from omavpn_core import vpn

REPO_ROOT = Path(__file__).resolve().parents[1]
OMAVPN = REPO_ROOT / "bin" / "omavpn"


class FakeRun:
    """Подмена ``vpn.run_omavpn``: копит args, отдаёт заданный JSON."""

    def __init__(self, payload: str) -> None:
        self.payload = payload
        self.calls: list[list[str]] = []

    def __call__(self, args, timeout=vpn.DEFAULT_TIMEOUT, *, path=None):
        self.calls.append([str(item) for item in args])
        return 0, self.payload, ""


NODES_PAYLOAD = json.dumps({
    "ok": True,
    "nodes": [{"index": 0, "tag": "nl-1", "address": "203.0.113.5", "detail": "NL"}],
})


def test_nodes_passes_profile_index_to_cli(monkeypatch) -> None:
    fake = FakeRun(NODES_PAYLOAD)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.nodes(profile_index=2)

    assert fake.calls == [["--json", "nodes", "--profile-index", "2"]]
    assert result["ok"] is True
    assert result["profile_index"] == 2
    assert result["nodes"] == [{"index": 0, "name": "nl-1", "detail": "NL"}]


def test_nodes_without_index_keeps_current_profile(monkeypatch) -> None:
    fake = FakeRun(NODES_PAYLOAD)
    monkeypatch.setattr(vpn, "run_omavpn", fake)

    result = vpn.nodes()

    assert fake.calls == [["--json", "nodes"]]
    assert "profile_index" not in result


def _run_cli(*args: str) -> subprocess.CompletedProcess:
    env = os.environ.copy()
    return subprocess.run(
        [sys.executable, str(OMAVPN), *args],
        capture_output=True,
        text=True,
        env=env,
        timeout=60,
    )


def _write_subscription(root: Path) -> None:
    """Подписка из двух профилей: DE (1 сервер) и NL (2 сервера)."""
    cache = root / ".cache" / "omavpn" / "sub.json"
    cache.parent.mkdir(parents=True, exist_ok=True)
    configs = [
        {"remarks": "DE", "outbounds": [{
            "protocol": "vless", "tag": "de-1",
            "settings": {"vnext": [{"address": "198.51.100.1", "port": 443}]},
        }]},
        {"remarks": "NL", "outbounds": [
            {
                "protocol": "vless", "tag": "nl-1",
                "settings": {"vnext": [{"address": "203.0.113.1", "port": 443}]},
            },
            {
                "protocol": "vless", "tag": "nl-2",
                "settings": {"vnext": [{"address": "203.0.113.2", "port": 443}]},
            },
        ]},
    ]
    cache.write_text(json.dumps({"updated": 1, "configs": configs}), encoding="utf-8")


def test_cli_empty_subscription_accepts_profile_index(sandbox) -> None:
    """Флаг известен парсеру; без подписки — понятная ошибка, не argparse."""
    proc = _run_cli("--json", "nodes", "--profile-index", "99")

    assert "unrecognized arguments" not in (proc.stderr + proc.stdout)
    assert proc.returncode != 0
    data = json.loads(proc.stdout)
    assert data["ok"] is False
    # Фактическое поведение: check_profile → profiles() → get_configs()
    # падает на пустой подписке раньше проверки индекса.
    assert "подписки" in data["error"]


def test_cli_returns_nodes_of_requested_profile(sandbox) -> None:
    _write_subscription(Path(os.environ["OMAVPN_ROOT"]))

    proc = _run_cli("--json", "nodes", "--profile-index", "1")

    assert proc.returncode == 0, proc.stderr
    data = json.loads(proc.stdout)
    assert data["ok"] is True
    assert data["profile_index"] == 1
    assert [node["tag"] for node in data["nodes"]] == ["nl-1", "nl-2"]


def test_cli_out_of_range_profile_is_error(sandbox) -> None:
    _write_subscription(Path(os.environ["OMAVPN_ROOT"]))

    proc = _run_cli("--json", "nodes", "--profile-index", "99")

    assert proc.returncode != 0
    data = json.loads(proc.stdout)
    assert data["ok"] is False
    assert "профиль #99" in data["error"]


def test_cli_help_mentions_profile_index() -> None:
    proc = _run_cli("nodes", "--help")

    assert proc.returncode == 0
    assert "--profile-index" in proc.stdout
