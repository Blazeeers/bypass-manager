"""Регрессии issue #16 (ревью 4.1.0): точечные отказы, найденные в коде.

Каждый сценарий воспроизводит один пункт и проверяет исправленное поведение.
Всё — в песочнице ``OMAVPN_ROOT`` из conftest: живые бинари, порты и сеть не
трогаются.
"""

from __future__ import annotations

import importlib.machinery
import importlib.util
import socket
from pathlib import Path

import pytest

from omavpn_core import paths, updater
from omavpn_core.server import AgentServer

REPO = Path(__file__).resolve().parents[1]


def _load(path: Path, name: str):
    """Загрузить скрипт без суффикса ``.py`` как модуль (``main`` не запускается)."""
    loader = importlib.machinery.SourceFileLoader(name, str(path))
    spec = importlib.util.spec_from_loader(name, loader)
    assert spec and spec.loader
    module = importlib.util.module_from_spec(spec)
    loader.exec_module(module)
    return module


@pytest.fixture()
def cli(sandbox):
    """CLI omavpn как модуль; HOME/STATE уже указывают в песочницу."""
    return _load(REPO / "bin" / "omavpn", "omavpn_issue16")


@pytest.fixture()
def status(sandbox):
    return _load(REPO / "bin" / "bypass-status", "bypass_status_issue16")


# --------------------------------------------------------------------------- #
# 1. Отклонённый конфиг Xray не затирает рабочий
# --------------------------------------------------------------------------- #

def test_save_xray_config_keeps_old_file_on_rejection(cli, sandbox, monkeypatch):
    cfg_path = sandbox / "xray.json"
    monkeypatch.setattr(cli, "XRAY_CFG", cfg_path)
    cli.save_json(cfg_path, {"marker": "рабочий"})
    monkeypatch.setattr(cli, "validate", lambda *a, **k: "inbound[0]: bad")

    assert cli.save_xray_config({"marker": "новый"}) == "inbound[0]: bad"
    assert cli.load_json(cfg_path, {}) == {"marker": "рабочий"}
    check = cfg_path.with_name(cfg_path.name + ".check.json")
    assert not check.exists(), "временная копия должна удаляться в finally"


def test_save_xray_config_writes_on_success(cli, sandbox, monkeypatch):
    cfg_path = sandbox / "xray.json"
    monkeypatch.setattr(cli, "XRAY_CFG", cfg_path)
    cli.save_json(cfg_path, {"marker": "старый"})
    monkeypatch.setattr(cli, "validate", lambda *a, **k: "")

    assert cli.save_xray_config({"marker": "новый"}) == ""
    assert cli.load_json(cfg_path, {}) == {"marker": "новый"}


def test_save_xray_config_check_copy_ends_with_json(cli, sandbox, monkeypatch):
    """Xray 26.x выбирает формат по расширению файла: копия без .json
    отвергается с "Failed to get format", и рабочий конфиг не сохраняется."""
    cfg_path = sandbox / "xray.json"
    monkeypatch.setattr(cli, "XRAY_CFG", cfg_path)
    seen = {}

    def fake_validate(cmd, path, **kwargs):
        seen["path"] = Path(path)
        return ""

    monkeypatch.setattr(cli, "validate", fake_validate)
    assert cli.save_xray_config({"marker": "новый"}) == ""
    assert seen["path"].name == "xray.json.check.json"


# Интеграционный путь: сам `_cmd_on` берёт ошибку из save_xray_config.
from test_pr2_regressions import vpn as vpn_fixture  # noqa: E402,F401


def test_cmd_on_rejected_xray_raises_and_keeps_config(vpn_fixture, monkeypatch):
    vpn = vpn_fixture
    vpn.save_json(vpn.XRAY_CFG, {"marker": "рабочий"})
    monkeypatch.setattr(vpn, "validate", lambda *a, **k: "неверный outbound")

    with pytest.raises(RuntimeError, match="конфиг Xray отклонён"):
        vpn._cmd_on(0, -1, "tun")

    assert vpn.load_json(vpn.XRAY_CFG, {}) == {"marker": "рабочий"}
    check = vpn.XRAY_CFG.with_name(vpn.XRAY_CFG.name + ".check.json")
    assert not check.exists()


# --------------------------------------------------------------------------- #
# 2. Явный прокси не обходится через NO_PROXY
# --------------------------------------------------------------------------- #

@pytest.mark.parametrize("proxy", ["http://127.0.0.1:10810"])
def test_http_uses_proxy_with_empty_noproxy(status, monkeypatch, proxy):
    seen = {}

    def fake_run(cmd, timeout=8.0):
        seen["cmd"] = list(cmd)
        return "body\n200 0.1"

    monkeypatch.setattr(status, "run", fake_run)
    code, _secs, body = status._http("https://api.telegram.org/", proxy=proxy)

    assert code == 200 and body == "body"
    cmd = seen["cmd"]
    assert cmd[cmd.index("--noproxy") + 1] == "", "--noproxy именно пустой"
    assert cmd[cmd.index("--proxy") + 1] == proxy
    assert cmd[cmd.index("--noproxy") + 2] == "--proxy"


def test_http_without_proxy_has_no_noproxy(status, monkeypatch):
    seen = {}

    def fake_run(cmd, timeout=8.0):
        seen["cmd"] = list(cmd)
        return "body\n200 0.1"

    monkeypatch.setattr(status, "run", fake_run)
    status._http("https://example.invalid/")

    assert "--noproxy" not in seen["cmd"]


def test_proxy_ok_uses_socks_with_empty_noproxy(cli, monkeypatch):
    seen = {}

    def fake_out(cmd, timeout):
        seen["cmd"] = list(cmd)
        return "200"

    monkeypatch.setattr(cli, "_run_out", fake_out)
    assert cli._proxy_ok() is True

    cmd = seen["cmd"]
    assert cmd[cmd.index("--noproxy") + 1] == ""
    assert cmd[cmd.index("--socks5-hostname") + 1] == f"127.0.0.1:{cli.SOCKS_PORT}"


# --------------------------------------------------------------------------- #
# 3. Апдейтер не подставляет архив чужой ОС
# --------------------------------------------------------------------------- #

def _asset(name: str, content_type: str = "application/zip") -> dict:
    return {
        "name": name,
        "content_type": content_type,
        "browser_download_url": f"https://example.invalid/{name}",
    }


def test_pick_asset_foreign_os_only_returns_empty(monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: "x86_64")
    assets = [
        _asset("Xray-windows-64.zip"),
        _asset("Xray-macos-64.zip"),
    ]
    assert updater._pick_asset(assets) == ("", "")


def test_pick_asset_mixed_release_takes_linux(monkeypatch):
    monkeypatch.setattr(updater.platform, "machine", lambda: "x86_64")
    assets = [
        _asset("Xray-windows-64.zip"),
        _asset("Xray-linux-64.zip"),
        _asset("Xray-freebsd-64.zip"),
    ]
    url, _ = updater._pick_asset(assets)
    assert url == "https://example.invalid/Xray-linux-64.zip"


@pytest.mark.parametrize("machine", ["x86_64", "aarch64", "armv7l"])
def test_pick_asset_neutral_name_any_arch(machine, monkeypatch):
    """``zapret2-vX.tar.gz`` без OS/арх-токена выбирается на любой машине."""
    monkeypatch.setattr(updater.platform, "machine", lambda: machine)
    assets = [
        _asset("zapret2-v1.0.8-openwrt-embedded.tar.gz", "application/gzip"),
        _asset("zapret2-v1.0.8.tar.gz", "application/gzip"),
        _asset("sha256sum.txt", "text/plain"),
    ]
    url, _ = updater._pick_asset(assets)
    assert url == "https://example.invalid/zapret2-v1.0.8.tar.gz"


# --------------------------------------------------------------------------- #
# 4. Единственность экземпляра до первой записи state.json
# --------------------------------------------------------------------------- #

class _FakeSupervisor:
    def __init__(self) -> None:
        self.started = False
        self.stopped = False

    def start(self) -> None:
        self.started = True

    def stop(self) -> None:
        self.stopped = True


def test_agent_start_refuses_before_state_write(sandbox):
    server = AgentServer(sandbox)
    fake = _FakeSupervisor()
    server.supervisor = fake
    state_file = paths.state_path(sandbox)
    assert not state_file.exists(), "до старта снимка быть не должно"

    listener = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    paths.ensure_dir(server.socket_path.parent)
    try:
        listener.bind(str(server.socket_path))
        listener.listen(1)

        with pytest.raises(OSError):
            server.start()

        assert fake.started is False, "второй агент не должен запускать supervisor"
        assert not state_file.exists(), "state.json не должен появиться до отказа"
    finally:
        listener.close()
        server.rpc.stop()


# --------------------------------------------------------------------------- #
# 5. Таймаут DoH-бутстрапа — свой, а не телеграмный
# --------------------------------------------------------------------------- #

def test_bootstrap_probe_uses_bootstrap_timeout(cli, monkeypatch):
    cli.BOOTSTRAP_CACHE.unlink(missing_ok=True)
    timeouts: list[float] = []

    class _Conn:
        def __enter__(self):
            return self

        def __exit__(self, *exc):
            return False

    def fake_connect(address, timeout=None):
        timeouts.append(timeout)
        return _Conn()

    monkeypatch.setattr(cli.socket, "create_connection", fake_connect)
    assert cli.bootstrap_doh_ip() == cli.BOOTSTRAP_DOH_IPS[0]

    assert timeouts, "проба должна быть вызвана при пустом кеше"
    assert timeouts == [cli.BOOTSTRAP_PROBE_TIMEOUT]
    assert cli.BOOTSTRAP_PROBE_TIMEOUT == pytest.approx(0.7)
    assert cli.BOOTSTRAP_PROBE_TIMEOUT != cli.TELEGRAM_PROBE_TIMEOUT
