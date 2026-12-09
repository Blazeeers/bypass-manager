import subprocess
import sys
import time
from pathlib import Path
from types import SimpleNamespace

import pytest

from omavpn_core import actions, updater, vpn
from omavpn_core.api import Api


TAG = "v1.2.3"
DIGEST = "b" * 64
ARCHIVE = f"https://github.com/bol-van/zapret2/releases/download/{TAG}/zapret2-{TAG}.tar.gz"
CDN = "https://release-assets.githubusercontent.com/github-production-release-asset/test?signature=x"


def _http(code, redirect="", returncode=0):
    return SimpleNamespace(returncode=returncode, stdout=f"{code}\n{redirect}")


@pytest.mark.parametrize(("metadata", "redirect"), [
    (True, "https://api.github.com.evil.example/repos/x"),
    (True, CDN),
    (False, "http://release-assets.githubusercontent.com/x"),
    (False, "https://release-assets.githubusercontent.com@evil.example/x"),
    (False, "https://release-assets.githubusercontent.com:8443/x"),
    (False, "https://release-assets.githubusercontent.com.evil.example/x"),
    (False, "https://release-assets.githubusercontent.com\\@evil.example/x"),
])
def test_redirect_is_rejected_before_next_request(tmp_path, monkeypatch, metadata, redirect):
    seen = []

    def run(argv, **kwargs):
        seen.append(argv[argv.index("--url") + 1])
        return _http(302, redirect)

    monkeypatch.setattr(updater.subprocess, "run", run)
    origin = updater._ZAPRET2_LATEST if metadata else ARCHIVE
    with pytest.raises(updater.UpdateError):
        updater._zapret2_transfer(origin, tmp_path / "fetch", max_bytes=1024, timeout=1,
                                  metadata=metadata)
    assert seen == [origin]


def test_official_cdn_redirect_consumes_the_same_deadline(tmp_path, monkeypatch):
    clock = [0.0]
    seen = []

    def run(argv, *, timeout, **kwargs):
        seen.append((argv[argv.index("--url") + 1], timeout))
        assert argv[:2] == ["curl", "-q"] and "--location" not in argv
        if len(seen) == 1:
            clock[0] += 8
            return _http(302, CDN)
        raise subprocess.TimeoutExpired(argv, timeout)

    monkeypatch.setattr(updater.time, "monotonic", lambda: clock[0])
    monkeypatch.setattr(updater.subprocess, "run", run)
    with pytest.raises(updater.UpdateError, match="Истёк"):
        updater._zapret2_transfer(ARCHIVE, tmp_path / "fetch", max_bytes=1024, timeout=10)
    assert seen == [(ARCHIVE, 10), (CDN, 2)]


def test_json_limit_is_enforced_before_parse(monkeypatch):
    monkeypatch.setattr(updater, "_ZAPRET2_JSON_MAX_BYTES", 16)

    def run(argv, **kwargs):
        assert argv[argv.index("--max-filesize") + 1] == "16"
        Path(argv[argv.index("--output") + 1]).write_bytes(b" " * 17)
        return _http(200)

    monkeypatch.setattr(updater.subprocess, "run", run)
    monkeypatch.setattr(updater.json, "loads", lambda _: pytest.fail("oversized JSON parsed"))
    with pytest.raises(updater.UpdateError, match="лимит"):
        updater.zapret2_release()


def test_slow_stream_hits_hard_subprocess_deadline(tmp_path, monkeypatch):
    real_run = subprocess.run

    def run(argv, **kwargs):
        slow_stream = "import time\nfor _ in range(100):\n print('.', flush=True); time.sleep(.05)"
        return real_run([sys.executable, "-c", slow_stream], **kwargs)

    monkeypatch.setattr(updater.subprocess, "run", run)
    start = time.monotonic()
    with pytest.raises(updater.UpdateError, match="Истёк"):
        updater._zapret2_transfer(ARCHIVE, tmp_path / "fetch", max_bytes=1024, timeout=0.4)
    assert time.monotonic() - start < 3


def _unit(load="not-found", active="inactive", enabled="unknown", version=""):
    return dict(load=load, active=active, enabled=enabled, version=version, fragment="")


@pytest.fixture
def inventory(monkeypatch):
    units = {actions.ZAPRET_UNIT: _unit(), actions.ZAPRET2_UNIT: _unit()}
    monkeypatch.setattr(actions, "zapret_inventory", lambda: units.copy())
    monkeypatch.setattr("omavpn_core.api.os.path.lexists", lambda _: False)
    monkeypatch.setattr(updater, "prepare_zapret2_archive", lambda _: pytest.fail("downloaded"))
    return units


@pytest.mark.parametrize("change", ["legacy", "modern", "ambiguous"])
def test_state_changes_during_remote_query_block_download(inventory, monkeypatch, change):
    def release():
        if change == "legacy":
            inventory[actions.ZAPRET_UNIT] = _unit("loaded", "active", "disabled")
        elif change == "modern":
            inventory[actions.ZAPRET2_UNIT] = _unit("loaded", "active", "enabled", "1.2.3-1")
        else:
            inventory[actions.ZAPRET2_UNIT] = _unit("unknown")
        return {"tag": TAG, "sha256": DIGEST}

    monkeypatch.setattr(updater, "zapret2_release", release)
    result = Api().call("wizard.dpi_prepare", {"confirm": True, "tag": TAG, "sha256": DIGEST})
    assert not result["ok"]
    assert result["plan"]["status"] == {"legacy": "migration", "modern": "existing",
                                         "ambiguous": "blocked"}[change]


@pytest.mark.parametrize(("version", "online", "expected"), [
    ("1:1.2.3-2", True, "current"),
    ("1.2.4-1", True, "current"),
    ("1.2.2-1", True, "outdated"),
    ("1.2.3.r2.gabcdef-1", True, "unknown"),
    ("", True, "unknown"),
    ("1.2.3-1", False, "unknown"),
])
def test_existing_is_preserved_and_freshness_reported(inventory, monkeypatch, version, online, expected):
    inventory[actions.ZAPRET2_UNIT] = _unit("loaded", "active", "enabled", version)

    def release():
        if not online:
            raise updater.UpdateError("offline")
        return {"tag": TAG, "sha256": DIGEST}

    monkeypatch.setattr(updater, "zapret2_release", release)
    plan = Api().call("wizard.dpi_plan")
    assert plan["status"] == "existing" and plan["freshness"] == expected


@pytest.mark.parametrize("raises", [False, True])
def test_vpn_setup_subscription_failure_not_success(raises, monkeypatch):
    url = "https://example.test/fixture-token"

    def save(submitted, **kwargs):
        assert submitted == url
        if raises:
            raise OSError(url)
        return {"ok": False, "error": f"could not save {url}"}

    monkeypatch.setattr(vpn, "subscription_set", save)
    monkeypatch.setattr(vpn, "on", lambda: pytest.fail("started with stale subscription"))
    result = Api().call("wizard.vpn_setup", {"subscription": url})
    assert result["ok"] is False
    assert result["wizard"]["needed"] is True
    assert [step["id"] for step in result["steps"]] == ["subscription"]
    assert url not in str(result)
